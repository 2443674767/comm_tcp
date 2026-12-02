package migration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lanchat/internal/chat"
)

// The same legacy URL and browser cookies must keep working across the two
// stores. Repeating migration after a deletion must not restore the bytes.
func TestLegacyPrivateShare(t *testing.T) {
	if os.Getenv("COMM_TCP_TEST_STORAGE") != "1" {
		t.Skip("requires disposable storage from scripts/with-test-storage.py")
	}
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "chat.db")
	legacy, err := chat.OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	session, err := legacy.CreateSession("legacy")
	if err != nil {
		t.Fatal(err)
	}
	if err = legacy.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("migrated content")
	ownerCookie := strings.Repeat("a", 48)
	owner := fmt.Sprintf("%x", sha256.Sum256([]byte(ownerCookie)))
	now := time.Now().Unix()
	_, err = db.Exec(`INSERT INTO files(id,name,owner,client_id,session_id,nickname,size,mode,channel_id,retention_days,status,offset,created_at,updated_at,expires_at,share_token)
 VALUES ('legacy-file','私有.txt',?,'upload',?,'legacy',?,'private','',3,'ready',?,?,?,?, 'old-token')`, owner, session.ID, len(payload), len(payload), now, now, now+72*3600)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	if err = os.Mkdir(filepath.Join(dir, "files"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "files", "legacy-file"), payload, 0600); err != nil {
		t.Fatal(err)
	}
	suffix := fmt.Sprintf("%x", time.Now().UnixNano())
	store, err := chat.OpenMongoStore(ctx, os.Getenv("MONGO_URI"), "comm_tcp_migration_"+suffix)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	objects, err := chat.OpenMinIO(ctx, chat.MinIOConfig{Endpoint: os.Getenv("MINIO_ENDPOINT"), Bucket: "comm-tcp-migration-" + suffix, AccessKey: os.Getenv("MINIO_ACCESS_KEY"), SecretKey: os.Getenv("MINIO_SECRET_KEY")})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		report, err := Run(ctx, dir, objects, store)
		if err != nil || report.FileObjects != 1 || report.VerifiedBytes != int64(len(payload)) {
			t.Fatalf("import %d: %+v %v", i, report, err)
		}
	}
	app := chat.NewObjectServer(store, objects, nil)
	call := func(method, path string, loggedIn bool) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		if loggedIn {
			r.AddCookie(&http.Cookie{Name: "lan_chat_session", Value: session.Token})
			r.AddCookie(&http.Cookie{Name: "lan_chat_file_owner", Value: ownerCookie})
		}
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		return w
	}
	defer app.Close()
	w := call("GET", "/api/shares/old-token/content", false)
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), payload) {
		t.Fatal("old anonymous share failed", w.Code)
	}
	if w := call("DELETE", "/api/files/legacy-file", true); w.Code != 200 {
		t.Fatal("old owner could not delete", w.Code, w.Body.String())
	}
	if w := call("GET", "/api/shares/old-token/content", false); w.Code != 410 {
		t.Fatal("deleted share accessible", w.Code)
	}
	report, err := Run(ctx, dir, objects, store)
	if err != nil || report.FileObjects != 0 {
		t.Fatalf("recreated revoked bytes: %+v %v", report, err)
	}
}
