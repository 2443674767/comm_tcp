package chat

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
)

type fileBrowser struct {
	t    *testing.T
	base string
	http *http.Client
}

func newFileBrowser(t *testing.T, ts *httptest.Server) fileBrowser {
	jar, _ := cookiejar.New(nil)
	return fileBrowser{t, ts.URL, &http.Client{Jar: jar, Timeout: 10 * time.Second, Transport: ts.Client().Transport}}
}
func (b fileBrowser) call(method, path, body string, headers map[string]string, codes ...int) ([]byte, http.Header) {
	b.t.Helper()
	req, err := http.NewRequest(method, b.base+path, strings.NewReader(body))
	if err != nil {
		b.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := b.http.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	for _, code := range codes {
		if code == resp.StatusCode {
			return data, resp.Header
		}
	}
	b.t.Fatalf("%s %s got %d want %v (%s)", method, path, resp.StatusCode, codes, data)
	return nil, nil
}
func (b fileBrowser) login(name string) {
	b.call("POST", "/api/login", fmt.Sprintf(`{"nickname":%q}`, name), nil, 200)
}

type fileView struct {
	ID       string `json:"id"`
	Offset   int64  `json:"offset"`
	Share    string `json:"share_url"`
	Download string `json:"download_url"`
	Status   string `json:"status"`
	Days     int    `json:"retention_days"`
}

func fileCreateJSON(clientID, mode, channel string, size int64) string {
	return fmt.Sprintf(`{"client_id":%q,"name":"资料.bin","mode":%q,"channel_id":%q,"size":%d}`, clientID, mode, channel, size)
}
func (b fileBrowser) create(cid, mode, ch string, size int64) fileView {
	b.t.Helper()
	data, _ := b.call("POST", "/api/files", fileCreateJSON(cid, mode, ch, size), nil, 200, 201)
	var f fileView
	if err := json.Unmarshal(data, &f); err != nil || f.ID == "" || f.Days != 30 {
		b.t.Fatalf("create %s: %v", data, err)
	}
	return f
}
func (b fileBrowser) chunk(base string, offset int64, body, digest string, codes ...int) []byte {
	b.t.Helper()
	data, _ := b.call("PUT", fmt.Sprintf("%s/chunks?offset=%d", base, offset), body, map[string]string{"X-Chunk-SHA256": digest}, codes...)
	return data
}
func digest(chunk string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(chunk))) }
func TestFilePublicResumeAndHistory(t *testing.T) {
	ts, store := testServer(t)
	a, b := newFileBrowser(t, ts), newFileBrowser(t, ts)
	a.call("GET", "/api/files", "", nil, 401)
	a.login("上传者")
	ch, err := store.CreateChannel("文件频道")
	if err != nil {
		t.Fatal(err)
	}
	f := a.create("req1", "channel", ch.ID, 6)
	base := "/api/files/" + f.ID
	if g := a.create("req1", "channel", ch.ID, 6); g.ID != f.ID {
		t.Fatal("duplicate creation")
	}
	a.call("GET", base+"/content", "", nil, 404, 409)
	a.chunk(base, 0, "abc", digest("def"), 400, 422)
	a.chunk(base, 1, "abc", digest("abc"), 409)
	a.chunk(base, 0, "abc", digest("abc"), 200)
	a.chunk(base, 0, "abc", digest("abc"), 200)
	a.chunk(base, 0, "xyz", digest("xyz"), 409)
	d, _ := a.call("GET", base+"/upload", "", nil, 200)
	if !bytes.Contains(d, []byte(`"offset":3`)) {
		t.Fatalf("offset %s", d)
	}
	a.call("POST", base+"/complete", "", nil, 409)
	a.call("POST", "/api/logout", "", nil, 200)
	a.call("GET", base+"/upload", "", nil, 401)
	a.login("重新登录")
	a.chunk(base, 3, "def", digest("def"), 200)
	done, _ := a.call("POST", base+"/complete", "", nil, 200, 201)
	again, _ := a.call("POST", base+"/complete", "", nil, 200)
	if !bytes.Equal(done, again) {
		t.Fatalf("completion differs %s %s", done, again)
	}
	b.call("GET", base+"/content", "", nil, 401)
	b.login("上传者")
	b.call("DELETE", base, "", nil, 403, 404)
	content, h := b.call("GET", base+"/content", "", nil, 200)
	if string(content) != "abcdef" || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") || h.Get("Content-Type") != "application/octet-stream" || h.Get("ETag") == "" {
		t.Fatalf("content %q %#v", content, h)
	}
	_, head := b.call("HEAD", base+"/content", "", nil, 200)
	if head.Get("Content-Length") != "6" || head.Get("ETag") != h.Get("ETag") {
		t.Fatal(head)
	}
	part, rh := b.call("GET", base+"/content", "", map[string]string{"Range": "bytes=3-", "If-Range": h.Get("ETag")}, 206)
	if string(part) != "def" || rh.Get("Content-Range") != "bytes 3-5/6" {
		t.Fatalf("%s %s", part, rh.Get("Content-Range"))
	}
	b.call("GET", base+"/content", "", map[string]string{"Range": "bytes=1-", "If-Range": `"stale"`}, 200)
	history, _ := b.call("GET", "/api/messages?channel_id="+ch.ID, "", nil, 200)
	if bytes.Count(history, []byte(`"kind":"file"`)) != 1 || !bytes.Contains(history, []byte(`"nickname":"上传者"`)) || !bytes.Contains(history, []byte(`"file":{`)) || bytes.Contains(history, []byte("share_url")) {
		t.Fatalf("channel history %s", history)
	}
	a.call("DELETE", base, "", nil, 200)
	b.call("GET", base+"/content", "", nil, 404, 410)
	history, _ = b.call("GET", "/api/messages?channel_id="+ch.ID, "", nil, 200)
	if !bytes.Contains(history, []byte(`"status":"deleted"`)) {
		t.Fatal(string(history))
	}
}
func TestFilePrivateLinkAndValidation(t *testing.T) {
	ts, _ := testServer(t)
	a, other, anon := newFileBrowser(t, ts), newFileBrowser(t, ts), newFileBrowser(t, ts)
	a.login("同名")
	_, h := a.call("GET", "/api/files", "", nil, 200)
	cookies := (&http.Response{Header: h}).Cookies()
	if len(cookies) == 0 || !cookies[0].HttpOnly || cookies[0].SameSite == http.SameSiteDefaultMode || cookies[0].MaxAge < 365*86400 {
		t.Fatal("missing persistent owner cookie", cookies)
	}
	for _, in := range []string{fileCreateJSON("x", "channel", "missing", 1), fileCreateJSON("x", "private", "", 4294967297), fileCreateJSON("x", "private", "", -1), `{"name":"x","mode":"private","client_id":"x","size":0,"retention_days":0}`, `{"name":"x","mode":"private","client_id":"x","size":0,"retention_days":366}`} {
		a.call("POST", "/api/files", in, nil, 400, 404, 413)
	}
	f := a.create("secret", "private", "", 0)
	base := "/api/files/" + f.ID
	done, _ := a.call("POST", base+"/complete", "", nil, 200, 201)
	var out struct {
		File    fileView
		Message json.RawMessage
	}
	if err := json.Unmarshal(done, &out); err != nil || len(out.Message) != 0 || !strings.HasPrefix(out.File.Share, "/files/") {
		t.Fatal(string(done), err)
	}
	shareAPI := "/api/shares/" + strings.TrimPrefix(out.File.Share, "/files/")
	other.login("同名")
	list, _ := other.call("GET", "/api/files", "", nil, 200)
	if bytes.Contains(list, []byte(f.ID)) {
		t.Fatal("leaked private list")
	}
	for _, p := range []string{"/content", "/upload"} {
		other.call("GET", base+p, "", nil, 403, 404)
	}
	other.call("POST", base+"/complete", "", nil, 403, 404)
	hist, _ := other.call("GET", "/api/messages", "", nil, 200)
	if strings.TrimSpace(string(hist)) != "[]" {
		t.Fatalf("private message leak %s", hist)
	}
	meta, _ := anon.call("GET", shareAPI, "", nil, 200)
	var pub fileView
	if json.Unmarshal(meta, &pub) != nil || pub.Download != shareAPI+"/content" || pub.Share != "" {
		t.Fatal(string(meta))
	}
	anon.call("GET", pub.Download, "", nil, 200)
	a.call("DELETE", base, "", nil, 200)
	anon.call("GET", pub.Download, "", nil, 404, 410)
	anon.call("GET", shareAPI, "", nil, 404, 410)
}
func TestFileSparseBoundaryAndRestartCleanup(t *testing.T) {
	dir := t.TempDir()
	start := func() (*httptest.Server, *Store, func()) {
		store, err := OpenStore(filepath.Join(dir, "chat.db"))
		if err != nil {
			t.Fatal(err)
		}
		app := NewServer(store, filepath.Join(dir, "audio"), nil, fstest.MapFS{})
		ts := httptest.NewServer(app)
		return ts, store, func() { ts.Close(); app.Close(); store.Close() }
	}
	ts, db, stop := start()
	defer func() { stop() }()
	a := newFileBrowser(t, ts)
	a.login("大文件")
	f := a.create("large", "channel", "public", 4294967296)
	base := "/api/files/" + f.ID
	a.chunk(base, 0, "x", digest("x"), 200)
	entity := filepath.Join(dir, "files", f.ID)
	if err := os.Truncate(entity, 4294967295); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.Exec("UPDATE files SET offset=4294967295 WHERE id=?", f.ID); err != nil {
		t.Fatal(err)
	}
	a.chunk(base, 4294967295, "xy", digest("xy"), 400, 409, 413)
	a.chunk(base, 4294967295, "z", digest("z"), 200)
	a.call("POST", base+"/complete", "", nil, 200, 201)
	stop()
	ts, db, stop = start()
	a.base = ts.URL
	part, h := a.call("GET", base+"/content", "", map[string]string{"Range": "bytes=4294967294-"}, 206)
	if !bytes.Equal(part, []byte{0, 'z'}) || h.Get("Content-Range") != "bytes 4294967294-4294967295/4294967296" {
		t.Fatalf("%x %s", part, h.Get("Content-Range"))
	}
	abandoned := a.create("stale", "private", "", 2)
	a.chunk("/api/files/"+abandoned.ID, 0, "x", digest("x"), 200)
	if _, err := db.db.Exec("UPDATE files SET expires_at=1 WHERE id=?", f.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.Exec("UPDATE files SET updated_at=1 WHERE id=?", abandoned.ID); err != nil {
		t.Fatal(err)
	}
	a.call("GET", base+"/content", "", nil, 404, 410)
	a.call("PUT", "/api/files/"+abandoned.ID+"/chunks?offset=1", "x", map[string]string{"X-Chunk-SHA256": digest("x")}, 404, 409, 410)
	hist, _ := a.call("GET", "/api/messages", "", nil, 200)
	if !bytes.Contains(hist, []byte(`"status":"expired"`)) {
		t.Fatal(string(hist))
	}
	stop()
	ts, _, stop = start()
	for _, id := range []string{f.ID, abandoned.ID} {
		if _, err := os.Stat(filepath.Join(dir, "files", id)); !os.IsNotExist(err) {
			t.Fatalf("not cleaned %s: %v", id, err)
		}
	}
}

func TestFileOwnerCookieBeforeParallelFirstRequests(t *testing.T) {
	ts, _ := testServer(t)
	a := newFileBrowser(t, ts)
	a.login("浏览器")
	// Both requests leave the browser before the first Set-Cookie response.
	u, _ := http.NewRequest("GET", ts.URL, nil)
	b := newFileBrowser(t, ts)
	b.http.Jar.SetCookies(u.URL, a.http.Jar.Cookies(u.URL))
	f := a.create("first", "private", "", 1)
	list, _ := b.call("GET", "/api/files", "", nil, 200)
	if !bytes.Contains(list, []byte(f.ID)) {
		t.Fatalf("initial concurrent management calls chose different owners: %s", list)
	}
}
func TestFileBoundedChunksAndFailedTransactions(t *testing.T) {
	ts, store := testServer(t)
	a := newFileBrowser(t, ts)
	a.login("失败重试")
	f := a.create("disk", "channel", "public", 3)
	base := "/api/files/" + f.ID
	a.chunk(base, 0, strings.Repeat("x", (4<<20)+1), digest("x"), 413)
	run := func(sql string) {
		t.Helper()
		if _, err := store.db.Exec(sql); err != nil {
			t.Fatal(err)
		}
	}
	run(`CREATE TRIGGER fail_progress BEFORE UPDATE OF offset ON files BEGIN SELECT RAISE(ABORT,'test progress failure'); END`)
	a.chunk(base, 0, "bad", digest("bad"), 500)
	status, _ := a.call("GET", base+"/upload", "", nil, 200)
	if !bytes.Contains(status, []byte(`"offset":0`)) {
		t.Fatal(string(status))
	}
	run("DROP TRIGGER fail_progress")
	a.chunk(base, 0, "g", digest("g"), 200)
	a.chunk(base, 1, "oo", digest("oo"), 200)
	run(`CREATE TRIGGER fail_complete BEFORE UPDATE OF status ON files BEGIN SELECT RAISE(ABORT,'test completion failure'); END`)
	a.call("POST", base+"/complete", "", nil, 500)
	history, _ := a.call("GET", "/api/messages", "", nil, 200)
	if strings.TrimSpace(string(history)) != "[]" {
		t.Fatalf("message published before commit %s", history)
	}
	run("DROP TRIGGER fail_complete")
	a.call("POST", base+"/complete", "", nil, 200)
	body, _ := a.call("GET", base+"/content", "", nil, 200)
	if string(body) != "goo" {
		t.Fatalf("uncommitted tail in completed file %q", body)
	}
}

type signalRead struct {
	io.ReadCloser
	once    sync.Once
	started chan struct{}
}

func (r *signalRead) Read(p []byte) (int, error) {
	r.once.Do(func() { close(r.started) })
	return r.ReadCloser.Read(p)
}
func TestFileSlowUploadRevocationAndDeadlines(t *testing.T) {
	for _, scenario := range []string{"delete", "expiry", "slow"} {
		t.Run(scenario, func(t *testing.T) {
			store, err := OpenStore(filepath.Join(t.TempDir(), "chat.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			app := NewServer(store, filepath.Join(t.TempDir(), "audio"), nil, fstest.MapFS{})
			defer app.Close()
			started := make(chan struct{})
			ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "PUT" {
					r.Body = &signalRead{ReadCloser: r.Body, started: started}
				}
				app.ServeHTTP(w, r)
			}))
			ts.Config.ReadTimeout = 150 * time.Millisecond
			ts.Config.WriteTimeout = 150 * time.Millisecond
			ts.Start()
			defer ts.Close()
			a := newFileBrowser(t, ts)
			a.login("竞态")
			f := a.create("pending", "private", "", 4)
			base := "/api/files/" + f.ID
			reader, writer := io.Pipe()
			defer writer.Close()
			req, _ := http.NewRequest("PUT", ts.URL+base+"/chunks?offset=0", reader)
			req.Header.Set("X-Chunk-SHA256", digest("abcd"))
			type result struct {
				resp *http.Response
				err  error
			}
			done := make(chan result, 1)
			go func() { resp, err := a.http.Do(req); done <- result{resp, err} }()
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("body was never read")
			}
			expected := 410
			switch scenario {
			case "delete":
				a.call("DELETE", base, "", nil, 200)
			case "expiry":
				if _, err := store.db.Exec("UPDATE files SET updated_at=1 WHERE id=?", f.ID); err != nil {
					t.Fatal(err)
				}
				app.cleanupFiles()
			case "slow":
				time.Sleep(350 * time.Millisecond)
				expected = 200
			}
			if _, err := writer.Write([]byte("abcd")); err != nil {
				t.Fatal(err)
			}
			writer.Close()
			res := <-done
			if res.err != nil {
				t.Fatal(res.err)
			}
			defer res.resp.Body.Close()
			if res.resp.StatusCode != expected {
				t.Fatalf("late upload returned %d, want %d", res.resp.StatusCode, expected)
			}
			if expected == 410 {
				a.call("POST", base+"/complete", "", nil, 410)
				if _, err := os.Stat(filepath.Join(app.files.dir, f.ID)); !os.IsNotExist(err) {
					t.Fatalf("late upload recreated file: %v", err)
				}
			}
		})
	}
}

type gatedFileResponse struct {
	http.ResponseWriter
	once    sync.Once
	started chan struct{}
	release <-chan struct{}
}

func (w *gatedFileResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *gatedFileResponse) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started); <-w.release })
	return w.ResponseWriter.Write(p)
}
func TestFileSlowDownloadAllowsRevocation(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "chat.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	app := NewServer(store, filepath.Join(t.TempDir(), "audio"), nil, fstest.MapFS{})
	defer app.Close()
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Delay") == "yes" {
			w = &gatedFileResponse{ResponseWriter: w, started: started, release: release}
		}
		app.ServeHTTP(w, r)
	}))
	ts.Config.WriteTimeout = 150 * time.Millisecond
	ts.Start()
	defer ts.Close()
	defer unblock()
	a := newFileBrowser(t, ts)
	a.login("下载")
	body := strings.Repeat("ab", 32768)
	f := a.create("busy", "channel", "public", int64(len(body)))
	base := "/api/files/" + f.ID
	a.chunk(base, 0, body, digest(body), 200)
	a.call("POST", base+"/complete", "", nil, 200)
	req, _ := http.NewRequest("GET", ts.URL+base+"/content", nil)
	req.Header.Set("X-Test-Delay", "yes")
	type download struct {
		body []byte
		err  error
	}
	done := make(chan download, 1)
	go func() {
		resp, err := a.http.Do(req)
		if err != nil {
			done <- download{err: err}
			return
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		done <- download{body: data, err: err}
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("download did not start")
	}
	a.call("DELETE", base, "", nil, 200)
	a.call("GET", base+"/content", "", map[string]string{"Range": "bytes=2-"}, 410)
	time.Sleep(350 * time.Millisecond)
	unblock()
	res := <-done
	if res.err != nil || string(res.body) != body {
		t.Fatalf("in-progress download failed, received %d bytes: %v", len(res.body), res.err)
	}
}
func TestFileFailedDiskWriteAndCleanupRetry(t *testing.T) {
	ts, _ := testServer(t)
	app := ts.Config.Handler.(*Server)
	a := newFileBrowser(t, ts)
	a.login("磁盘")
	f := a.create("blocked", "private", "", 1)
	base := "/api/files/" + f.ID
	path := filepath.Join(app.files.dir, f.ID)
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	a.chunk(base, 0, "a", digest("a"), 500)
	data, _ := a.call("GET", base+"/upload", "", nil, 200)
	if !bytes.Contains(data, []byte(`"offset":0`)) {
		t.Fatal(string(data))
	}
	block := filepath.Join(path, "block")
	if err := os.WriteFile(block, nil, 0600); err != nil {
		t.Fatal(err)
	}
	a.call("DELETE", base, "", nil, 200)
	a.call("GET", base+"/upload", "", nil, 410)
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	app.cleanupFiles()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("cleanup did not retry: %v", err)
	}
}

func TestFileOnlyChannelPublicationsReachHub(t *testing.T) {
	ts, db := testServer(t)
	app := ts.Config.Handler.(*Server)
	a := newFileBrowser(t, ts)
	a.login("事件")
	other, err := db.CreateChannel("另一个频道")
	if err != nil {
		t.Fatal(err)
	}
	public := &client{channel: PublicChannel, send: make(chan []byte, 12)}
	observer := &client{channel: other.ID, send: make(chan []byte, 12)}
	app.hub.mu.Lock()
	app.hub.clients[public] = true
	app.hub.clients[observer] = true
	app.hub.mu.Unlock()
	defer func() {
		app.hub.mu.Lock()
		defer app.hub.mu.Unlock()
		delete(app.hub.clients, public)
		delete(app.hub.clients, observer)
	}()
	private := a.create("hidden", "private", "", 0)
	a.call("POST", "/api/files/"+private.ID+"/complete", "", nil, 200)
	a.call("DELETE", "/api/files/"+private.ID, "", nil, 200)
	if len(public.send)+len(observer.send) != 0 {
		t.Fatal("private activity reached hub")
	}
	f := a.create("visible", "channel", "public", 0)
	base := "/api/files/" + f.ID
	a.call("POST", base+"/complete", "", nil, 200)
	a.call("POST", base+"/complete", "", nil, 200)
	if len(public.send) != 1 {
		t.Fatal("expected exactly one publication")
	}
	event := <-public.send
	if !bytes.Contains(event, []byte(f.ID)) || bytes.Contains(event, []byte("share_url")) || !bytes.Contains(event, []byte(`"type":"message"`)) {
		t.Fatal(string(event))
	}
	if _, err := db.db.Exec("UPDATE files SET expires_at=1 WHERE id=?", f.ID); err != nil {
		t.Fatal(err)
	}
	app.cleanupFiles()
	app.cleanupFiles()
	if len(public.send) != 1 || len(observer.send) != 0 {
		t.Fatal("incorrect change event delivery")
	}
	var change struct {
		Type    string
		File    fileView
		Channel string `json:"channel_id"`
	}
	if err := json.Unmarshal(<-public.send, &change); err != nil || change.Type != "file_changed" || change.File.Status != "expired" || change.File.ID != f.ID || change.Channel != "public" {
		t.Fatalf("invalid public change %#v %v", change, err)
	}
}

func TestFileIndependentServerBlobDirectories(t *testing.T) {
	a, _ := testServer(t)
	b, _ := testServer(t)
	mgr := newFileBrowser(t, a)
	mgr.login("隔离")
	f := mgr.create("one", "private", "", 1)
	mgr.chunk("/api/files/"+f.ID, 0, "a", digest("a"), 200)
	otherRoot := b.Config.Handler.(*Server).files.dir
	if _, err := os.Stat(filepath.Join(otherRoot, f.ID)); !os.IsNotExist(err) {
		t.Fatalf("independent media directories shared a file entity, stat error %v", err)
	}
}

func TestFileConcurrentCookielessSessionBootstrap(t *testing.T) {
	ts, store := testServer(t)
	u, err := store.CreateSession("已登录旧会话")
	if err != nil {
		t.Fatal(err)
	}
	// These requests leave separate tabs before any management response
	// arrives. Replay their Set-Cookie headers after the file is completed.
	session := &http.Cookie{Name: cookieName, Value: u.Token}
	type reply struct {
		cookie *http.Cookie
		file   string
		err    error
	}
	paths := []string{"/api/me", "/api/me", "/api/files", "/api/files"}
	results := make(chan reply, len(paths))
	for i, path := range paths {
		method, body := "GET", ""
		if i == 3 {
			method = "POST"
			body = fileCreateJSON("bootstrap", "private", "", 0)
		}
		go func() {
			req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
			if err != nil {
				results <- reply{err: err}
				return
			}
			req.AddCookie(session)
			req.Header.Set("Content-Type", "application/json")
			resp, err := ts.Client().Do(req)
			if err != nil {
				results <- reply{err: err}
				return
			}
			defer resp.Body.Close()
			var result reply
			for _, c := range resp.Cookies() {
				if c.Name == ownerCookie {
					result.cookie = c
				}
			}
			if method == "POST" {
				var f fileView
				result.err = json.NewDecoder(resp.Body).Decode(&f)
				result.file = f.ID
			}
			results <- result
		}()
	}
	owner := newFileBrowser(t, ts)
	req, _ := http.NewRequest("GET", ts.URL, nil)
	var fileID string
	var delayed []*http.Cookie
	for range paths {
		res := <-results
		if res.err != nil || res.cookie == nil {
			t.Fatalf("bootstrap failed: %v", res.err)
		}
		if res.file != "" {
			fileID = res.file
			owner.http.Jar.SetCookies(req.URL, []*http.Cookie{session, res.cookie})
		} else {
			delayed = append(delayed, res.cookie)
		}
	}
	if fileID == "" {
		t.Fatal("missing file after concurrent create")
	}
	base := "/api/files/" + fileID
	owner.call("POST", base+"/complete", "", nil, 200)
	for _, c := range delayed {
		owner.http.Jar.SetCookies(req.URL, []*http.Cookie{c})
		data, _ := owner.call("GET", "/api/files", "", nil, 200)
		if !bytes.Contains(data, []byte(fileID)) {
			t.Fatal("delayed session bootstrap hid an already completed file")
		}
		owner.call("GET", base+"/upload", "", nil, 200)
	}
	owner.call("DELETE", base, "", nil, 200)
}
