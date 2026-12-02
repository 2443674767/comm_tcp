package chat

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"hash/fnv"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxFileSize     int64 = 4 << 30
	fileChunkSize         = 4 << 20
	defaultFileDays       = 30
	maxFileDays           = 365
	ownerCookie           = "lan_chat_file_owner"
	fileIdleTimeout       = 90 * time.Second
)

type fileService struct {
	dir        string
	initErr    error
	locks      [64]sync.Mutex
	stop, done chan struct{}
	once       sync.Once
}

// Fixed stripes bound lock memory. No request holds a stripe while it reads
// a network upload body or streams a download to a client.
func (f *fileService) lock(id string) func() {
	h := fnv.New32a()
	_, _ = io.WriteString(h, id)
	m := &f.locks[h.Sum32()%uint32(len(f.locks))]
	m.Lock()
	return m.Unlock
}
func (f *fileService) close() {
	f.once.Do(func() { close(f.stop); <-f.done })
}
func (s *Server) registerFiles(web fs.FS) {
	f := s.files
	f.stop, f.done = make(chan struct{}), make(chan struct{})
	if f.initErr != nil {
		log.Printf("file directory unavailable: %v", f.initErr)
	} else {
		s.cleanupFiles()
	}
	go func() {
		defer close(f.done)
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				if f.initErr == nil {
					s.cleanupFiles()
				}
			case <-f.stop:
				return
			}
		}
	}()
	managed := func(pattern string, h func(http.ResponseWriter, *http.Request, Session)) {
		s.mux.HandleFunc(pattern, s.auth(func(w http.ResponseWriter, r *http.Request, u Session) {
			if f.initErr != nil {
				s.fileError(w, f.initErr)
				return
			}
			h(w, r, u)
		}))
	}
	managed("GET /api/files", s.listFiles)
	managed("POST /api/files", s.createFile)
	managed("GET /api/files/{id}/upload", s.uploadStatus)
	managed("PUT /api/files/{id}/chunks", s.putChunk)
	managed("POST /api/files/{id}/complete", s.finishFile)
	managed("DELETE /api/files/{id}", s.deleteFile)
	managed("GET /api/files/{id}/content", s.downloadFile)
	s.mux.HandleFunc("GET /api/shares/{token}", s.shareFile)
	s.mux.HandleFunc("GET /api/shares/{token}/content", s.shareFile)
	if web != nil {
		s.mux.HandleFunc("GET /files/{token}", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Referrer-Policy", "no-referrer")
			http.ServeFileFS(w, r, web, "file-share.html")
		})
	}
}

func fileOwner(w http.ResponseWriter, r *http.Request, sessionToken string) string {
	var token string
	if c, err := r.Cookie(ownerCookie); err == nil && len(c.Value) == 48 {
		if _, err := hex.DecodeString(c.Value); err == nil {
			token = c.Value
		}
	}
	if token == "" {
		if sessionToken == "" {
			return ""
		}
		// All tabs restoring the same authenticated session must receive the
		// same initial cookie even when their first responses arrive late.
		mac := hmac.New(sha256.New, []byte(sessionToken))
		mac.Write([]byte("lan-chat:file-owner-bootstrap:v1"))
		token = hex.EncodeToString(mac.Sum(nil)[:24])
	}
	if sessionToken != "" {
		http.SetCookie(w, &http.Cookie{Name: ownerCookie, Value: token, Path: "/", HttpOnly: true, Secure: requestHTTPS(r), SameSite: http.SameSiteStrictMode, MaxAge: 400 * 86400})
	}
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
func (s *Server) listFiles(w http.ResponseWriter, r *http.Request, u Session) {
	list, err := s.store.ownedFiles(fileOwner(w, r, u.Token))
	if err != nil {
		s.fileError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"files": list, "max_size": maxFileSize, "chunk_size": fileChunkSize, "default_retention_days": defaultFileDays, "max_retention_days": maxFileDays})
}
func (s *Server) createFile(w http.ResponseWriter, r *http.Request, u Session) {
	var in fileInput
	if !decodeJSON(w, r, &in) {
		return
	}
	if !validClientID(in.ClientID) || strings.TrimSpace(in.Name) == "" || !utf8.ValidString(in.Name) || len(in.Name) > 1024 || strings.IndexFunc(in.Name, unicode.IsControl) >= 0 || strings.ContainsAny(in.Name, `/\`) {
		fail(w, 400, "文件名或请求 ID 无效")
		return
	}
	if in.Size == nil || *in.Size < 0 {
		fail(w, 400, "文件大小无效")
		return
	}
	if *in.Size > maxFileSize {
		fail(w, 413, "单个文件最多 4 GiB")
		return
	}
	days := defaultFileDays
	if in.RetentionDays != nil {
		days = *in.RetentionDays
	}
	if days < 1 || days > maxFileDays {
		fail(w, 400, "保留期限需为 1–365 天")
		return
	}
	switch in.Mode {
	case "channel":
		if !s.store.HasChannel(in.ChannelID) {
			fail(w, 404, "频道不存在")
			return
		}
	case "private":
		in.ChannelID = ""
	default:
		fail(w, 400, "分享方式无效")
		return
	}
	f, created, err := s.store.createFile(in, days, fileOwner(w, r, u.Token), u)
	if err != nil {
		s.fileError(w, err)
		return
	}
	if !created && (f.Name != in.Name || f.Size != *in.Size || f.Mode != in.Mode || f.ChannelID != in.ChannelID || f.RetentionDays != days) {
		fail(w, 409, "请求 ID 已用于其他文件")
		return
	}
	code := 200
	if created {
		code = 201
	}
	writeJSON(w, code, f.info(true))
}
func (s *Server) ownedFile(w http.ResponseWriter, r *http.Request) (fileRecord, bool) {
	f, err := s.store.fileByID(r.PathValue("id"))
	if err != nil {
		s.fileError(w, err)
		return f, false
	}
	if f.owner != fileOwner(w, r, "") {
		fail(w, 404, "文件不存在")
		return f, false
	}
	return f, true
}
func fileAccessible(w http.ResponseWriter, f fileRecord) bool {
	switch f.statusAt(time.Now().Unix()) {
	case "deleted":
		writeJSON(w, 410, map[string]string{"status": "deleted", "error": "文件已删除"})
		return false
	case "expired":
		writeJSON(w, 410, map[string]string{"status": "expired", "error": "文件已过期"})
		return false
	}
	return true
}
func (s *Server) uploadStatus(w http.ResponseWriter, r *http.Request, _ Session) {
	f, ok := s.ownedFile(w, r)
	if ok && fileAccessible(w, f) {
		writeJSON(w, 200, f.info(true))
	}
}
func fileConflict(w http.ResponseWriter, f fileRecord) {
	writeJSON(w, 409, map[string]any{"error": "上传偏移或状态不匹配", "offset": f.Offset})
}

type idleReader struct {
	body io.Reader
	ctrl *http.ResponseController
}

func (r idleReader) Read(p []byte) (int, error) {
	_ = r.ctrl.SetReadDeadline(time.Now().Add(fileIdleTimeout))
	return r.body.Read(p)
}
func (s *Server) putChunk(w http.ResponseWriter, r *http.Request, _ Session) {
	f, ok := s.ownedFile(w, r)
	if !ok || !fileAccessible(w, f) {
		return
	}
	if f.Status != "uploading" {
		fileConflict(w, f)
		return
	}
	start, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil || start < 0 {
		fail(w, 400, "偏移无效")
		return
	}
	if start > f.Offset {
		fileConflict(w, f)
		return
	}
	expected, err := hex.DecodeString(r.Header.Get("X-Chunk-SHA256"))
	if err != nil || len(expected) != sha256.Size {
		fail(w, 400, "缺少有效的分片校验值")
		return
	}
	if r.ContentLength > fileChunkSize {
		fail(w, 413, "分片过大")
		return
	}
	ctrl := http.NewResponseController(w)
	_ = ctrl.SetWriteDeadline(time.Time{})
	// Bound the bytes retained while checking the digest. No unverified data
	// reaches the permanent file and no slow client holds a filesystem lock.
	body, err := readFileChunk(idleReader{r.Body, ctrl}, r.ContentLength)
	_ = ctrl.SetWriteDeadline(time.Now().Add(fileIdleTimeout))
	if err != nil {
		fail(w, 400, "读取分片失败")
		return
	}
	if len(body) == 0 || len(body) > fileChunkSize {
		fail(w, 400, "分片大小无效")
		return
	}
	hash := sha256.Sum256(body)
	if subtle.ConstantTimeCompare(hash[:], expected) != 1 {
		fail(w, 422, "分片校验失败")
		return
	}
	unlock := s.files.lock(f.ID)
	defer unlock()
	f, ok = s.ownedFile(w, r)
	if !ok || !fileAccessible(w, f) {
		return
	}
	end := start + int64(len(body))
	if f.Status != "uploading" || start > f.Offset || end > f.Size || (start < f.Offset && end > f.Offset) {
		fileConflict(w, f)
		return
	}
	oldOffset := f.Offset
	if start < f.Offset {
		// An acknowledgement may be lost. Only acknowledge identical bytes.
		match, err := s.objects.matchesChunk(r.Context(), f, start, len(body), hash)
		if err != nil {
			s.fileError(w, err)
			return
		}
		if !match {
			fileConflict(w, f)
			return
		}
	} else {
		if err := s.objects.appendChunk(r.Context(), f, body); err != nil {
			s.fileError(w, err)
			return
		}
		f.Offset = end
	}
	if err = s.store.advanceFile(f.ID, oldOffset, f.Offset); err != nil {
		s.fileError(w, err)
		return
	}
	writeJSON(w, 200, map[string]int64{"offset": f.Offset})
}
func readFileChunk(r io.Reader, length int64) ([]byte, error) {
	if length < 0 {
		return io.ReadAll(io.LimitReader(r, fileChunkSize+1))
	}
	body := make([]byte, length)
	_, err := io.ReadFull(r, body)
	return body, err
}
func (s *Server) finishFile(w http.ResponseWriter, r *http.Request, _ Session) {
	unlock := s.files.lock(r.PathValue("id"))
	defer unlock()
	f, ok := s.ownedFile(w, r)
	if !ok || !fileAccessible(w, f) {
		return
	}
	var msg *Message
	var err error
	if f.Status == "ready" {
		msg, err = s.store.fileMessage(f)
	} else {
		if f.Offset != f.Size {
			fileConflict(w, f)
			return
		}
		// Assembly can outlast the default JSON response timeout for a 4 GiB file.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
		if err := s.objects.finalize(r.Context(), f); err != nil {
			s.fileError(w, err)
			return
		}
		s.publishMu.Lock()
		finished, m, commitErr := s.store.completeFile(f)
		if commitErr == nil && m != nil {
			s.broadcastMessage(*m)
		}
		s.publishMu.Unlock()
		if commitErr != nil {
			s.fileError(w, commitErr)
			return
		}
		f, msg = finished, m
	}
	if err != nil {
		s.fileError(w, err)
		return
	}
	writeJSON(w, 200, struct {
		File    FileInfo `json:"file"`
		Message *Message `json:"message,omitempty"`
	}{f.info(true), msg})
}

func (s *Server) downloadFile(w http.ResponseWriter, r *http.Request, _ Session) {
	s.serveFile(w, r, r.PathValue("id"), "")
}
func (s *Server) shareFile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	token := r.PathValue("token")
	f, err := s.store.fileByToken(token)
	if err != nil {
		s.fileError(w, err)
		return
	}
	if r.Pattern == "GET /api/shares/{token}/content" {
		s.serveFile(w, r, f.ID, token)
		return
	}
	if !readyForDownload(w, f) {
		return
	}
	info := f.info(false)
	info.DownloadURL = "/api/shares/" + token + "/content"
	writeJSON(w, 200, info)
}
func readyForDownload(w http.ResponseWriter, f fileRecord) bool {
	if !fileAccessible(w, f) {
		return false
	}
	if f.Status != "ready" {
		fail(w, 409, "文件尚未上传完成")
		return false
	}
	return true
}

type fileWriter struct {
	http.ResponseWriter
	ctrl *http.ResponseController
}

func (w fileWriter) Write(p []byte) (int, error) {
	_ = w.ctrl.SetWriteDeadline(time.Now().Add(fileIdleTimeout))
	return w.ResponseWriter.Write(p)
}
func (s *Server) serveFile(w http.ResponseWriter, r *http.Request, id, token string) {
	unlock := s.files.lock(id)
	f, err := s.store.fileByID(id)
	if err != nil {
		unlock()
		s.fileError(w, err)
		return
	}
	if f.Mode == "private" && ((token != "" && token != f.token) || (token == "" && f.owner != fileOwner(w, r, ""))) {
		unlock()
		fail(w, 404, "文件不存在")
		return
	}
	if !readyForDownload(w, f) {
		unlock()
		return
	}
	fd, err := s.objects.openFile(r.Context(), f)
	unlock()
	if err != nil {
		s.fileError(w, err)
		return
	}
	defer fd.Close()
	// Each active transfer gets a fresh idle deadline as it advances. Keep
	// the global server timeouts for unrelated handlers.
	ctrl := http.NewResponseController(w)
	_ = ctrl.SetReadDeadline(time.Time{})
	_ = ctrl.SetWriteDeadline(time.Now().Add(fileIdleTimeout))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.Name}))
	w.Header().Set("ETag", `"`+f.ID+`"`)
	http.ServeContent(fileWriter{w, ctrl}, r, f.Name, time.Unix(f.updated, 0), fd)
}
func (s *Server) deleteFile(w http.ResponseWriter, r *http.Request, _ Session) {
	unlock := s.files.lock(r.PathValue("id"))
	defer unlock()
	f, ok := s.ownedFile(w, r)
	if !ok {
		return
	}
	status := "deleted"
	if f.statusAt(time.Now().Unix()) == "expired" {
		status = "expired"
	}
	if err := s.retireFile(f, status); err != nil {
		s.fileError(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// Metadata invalidation precedes unlinking. A failed unlink leaves purged=0
// so startup and periodic cleanup can retry, including after a process crash.
func (s *Server) retireFile(f fileRecord, status string) error {
	if f.Status != status {
		if err := s.store.markFileStatus(f.ID, f.Status, status); err != nil {
			return err
		}
		if f.Mode == "channel" && f.messageID != 0 {
			s.hub.broadcastChannel(f.ChannelID, map[string]any{"type": "file_changed", "channel_id": f.ChannelID, "file": map[string]string{"id": f.ID, "status": status}})
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := s.objects.removeFile(ctx, f); err != nil {
		log.Printf("file cleanup %s: %v", f.ID, err)
		return nil
	}
	return s.store.markFilePurged(f.ID)
}
func (s *Server) cleanupFiles() {
	if storage, ok := s.objects.(*MinIOObjects); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		err := storage.cleanupPendingMedia(ctx, s.store, time.Now().Add(-24*time.Hour))
		cancel()
		if err != nil {
			log.Printf("pending media cleanup: %v", err)
		}
	}

	ids, err := s.store.cleanupCandidates()
	if err != nil {
		log.Printf("file cleanup: %v", err)
		return
	}
	for _, id := range ids {
		unlock := s.files.lock(id)
		f, err := s.store.fileByID(id)
		if err == nil {
			status := f.statusAt(time.Now().Unix())
			if status == "expired" || status == "deleted" {
				err = s.retireFile(f, status)
			}
		}
		unlock()
		if err != nil {
			log.Printf("file cleanup %s: %v", id, err)
		}
	}
}
