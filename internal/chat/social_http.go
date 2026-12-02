package chat

import (
	"database/sql"
	"encoding/hex"
	"errors"
	"hash/fnv"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

type socialAPI struct {
	server *Server
	store  *mongoStore
	locks  [64]sync.Mutex
}

// Serialize a pair's commands locally, including reads during revocation. Mongo conditional writes enforce membership at message publication.
func (api *socialAPI) lockPair(a, b string) func() {
	h := fnv.New32a()
	_, _ = h.Write([]byte(friendPair(a, b)))
	lock := &api.locks[h.Sum32()%uint32(len(api.locks))]
	lock.Lock()
	return lock.Unlock
}
func (s *Server) registerSocial() {
	db, _ := s.store.metadata.(*mongoStore)
	api := &socialAPI{server: s, store: db}
	add := func(pattern string, h func(http.ResponseWriter, *http.Request, Session)) {
		s.mux.HandleFunc(pattern, s.auth(func(w http.ResponseWriter, r *http.Request, u Session) {
			if u.AccountID == "" {
				fail(w, 403, "请注册或登录账号后使用好友和私聊")
				return
			}
			if db == nil {
				fail(w, 503, "好友服务不可用")
				return
			}
			h(w, r, u)
		}))
	}
	add("GET /api/friends", api.list)
	add("POST /api/friends/requests", api.request)
	add("POST /api/friends/{id}/accept", api.accept)
	add("DELETE /api/friends/{id}", api.remove)
	add("GET /api/friends/{id}/messages", api.history)
	add("POST /api/friends/{id}/messages", api.send)
}
func (api *socialAPI) failed(w http.ResponseWriter, err error) bool {
	if err == nil {
		return false
	}
	var problem *socialProblem
	if errors.As(err, &problem) {
		fail(w, problem.code, problem.text)
	} else {
		api.server.internalError(w, err)
	}
	return true
}
func (api *socialAPI) list(w http.ResponseWriter, r *http.Request, u Session) {
	list, err := api.store.listFriends(r.Context(), u.AccountID)
	if !api.failed(w, err) {
		writeJSON(w, 200, list)
	}
}
func (api *socialAPI) request(w http.ResponseWriter, r *http.Request, u Session) {
	var input struct {
		Username string `json:"username"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	peer, err := api.store.lookupAccount(r.Context(), input.Username)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 404, "没有找到该账号")
		return
	}
	if api.failed(w, err) {
		return
	}
	unlock := api.lockPair(u.AccountID, peer.ID)
	defer unlock()
	err = api.store.requestFriend(r.Context(), AccountIdentity{ID: u.AccountID, Username: u.Username}, peer)
	api.mutated(w, u.AccountID, peer.ID, err)
}
func (api *socialAPI) mutated(w http.ResponseWriter, account, peer string, err error) {
	if api.failed(w, err) {
		return
	}
	api.server.socialChanged(account, peer)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func friendTarget(w http.ResponseWriter, r *http.Request, u Session) (peer, generation string, ok bool) {
	peer = r.PathValue("id")
	if !socialPeerID(peer) || peer == u.AccountID {
		fail(w, 400, "好友账号无效")
		return
	}
	value := strings.TrimSpace(r.Header.Get("If-Match"))
	if value == "" {
		if r.Method == http.MethodGet {
			return peer, "", true
		}
		fail(w, 428, "请先刷新好友列表，再使用当前的好友关系")
		return
	}
	// Accept the ordinary quoted ETag syntax as well as the raw generation
	// token included in an authenticated participant's friend list.
	if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
		value = value[1 : len(value)-1]
	}
	if _, err := hex.DecodeString(value); len(value) != 48 || err != nil {
		fail(w, 400, "好友关系版本无效")
		return
	}
	return peer, value, true
}
func (api *socialAPI) accept(w http.ResponseWriter, r *http.Request, u Session) {
	peer, gen, ok := friendTarget(w, r, u)
	if !ok {
		return
	}
	unlock := api.lockPair(u.AccountID, peer)
	defer unlock()
	err := api.store.acceptFriend(r.Context(), u.AccountID, peer, gen)
	api.mutated(w, u.AccountID, peer, err)
}
func (api *socialAPI) remove(w http.ResponseWriter, r *http.Request, u Session) {
	peer, gen, ok := friendTarget(w, r, u)
	if !ok {
		return
	}
	unlock := api.lockPair(u.AccountID, peer)
	defer unlock()
	err := api.store.removeFriend(r.Context(), u.AccountID, peer, gen)
	api.mutated(w, u.AccountID, peer, err)
}
func (api *socialAPI) history(w http.ResponseWriter, r *http.Request, u Session) {
	peer, gen, ok := friendTarget(w, r, u)
	if !ok {
		return
	}
	var before int64
	if raw := r.URL.Query().Get("before"); raw != "" {
		var err error
		before, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || before <= 0 {
			fail(w, 400, "消息游标无效")
			return
		}
	}
	unlock := api.lockPair(u.AccountID, peer)
	defer unlock()
	page, err := api.store.messagePage(r.Context(), u.AccountID, peer, gen, before)
	if !api.failed(w, err) {
		writeJSON(w, 200, page)
	}
}
func (api *socialAPI) send(w http.ResponseWriter, r *http.Request, u Session) {
	peer, gen, ok := friendTarget(w, r, u)
	if !ok {
		return
	}
	var input struct {
		ClientID string `json:"client_id"`
		Text     string `json:"text"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	text := strings.TrimSpace(input.Text)
	if !validClientID(input.ClientID) || !utf8.ValidString(text) || text == "" || utf8.RuneCountInString(text) > 4000 {
		fail(w, 400, "私聊消息需为 1–4000 个字符，并带有效消息 ID")
		return
	}
	unlock := api.lockPair(u.AccountID, peer)
	defer unlock()
	msg, err := api.store.sendDirect(r.Context(), u.AccountID, peer, gen, input.ClientID, text)
	if api.failed(w, err) {
		return
	}
	api.server.socialChanged(u.AccountID, peer)
	writeJSON(w, 200, msg)
}
