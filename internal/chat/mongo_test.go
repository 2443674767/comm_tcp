package chat

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMongoMigrationAndFileHistory(t *testing.T) {
	uri := os.Getenv("TEST_MONGODB_URI")
	if uri == "" {
		t.Skip("set TEST_MONGODB_URI to use a temporary MongoDB database")
	}
	ctx := context.Background()
	target, err := OpenMongoStore(ctx, uri, "comm_tcp_test_"+randomID()[:12])
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	defer target.metadata.(*mongoStore).database.Drop(ctx)
	path := filepath.Join(t.TempDir(), "chat.db")
	legacy, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	u, err := legacy.CreateSession("同事")
	if err != nil {
		t.Fatal(err)
	}
	m, err := legacy.SaveMessage(Message{ClientID: "retained", SessionID: u.ID, Kind: "text", Text: "旧消息"})
	if err != nil {
		t.Fatal(err)
	}
	size := int64(0)
	f, _, err := legacy.createFile(fileInput{Mode: "channel", ChannelID: PublicChannel, ClientID: "old", Name: "old.bin", Size: &size}, 1, "owner", u)
	if err != nil {
		t.Fatal(err)
	}
	_, oldFileMessage, err := legacy.completeFile(f)
	if err != nil {
		t.Fatal(err)
	}
	legacy.Close()
	for i := 0; i < 2; i++ {
		counts, err := target.MigrateSQLite(ctx, path)
		if err != nil || counts.Messages != 2 || counts.Files != 1 || counts.Sessions != 1 {
			t.Fatalf("migration %+v %v", counts, err)
		}
	}
	session, err := target.Session(u.Token)
	if err != nil || session.ID != u.ID {
		t.Fatalf("session %+v %v", session, err)
	}
	now, inserted, err := target.saveMessage(m)
	if err != nil || inserted || now.ID != m.ID {
		t.Fatalf("repeat %+v %v", now, err)
	}
	n, _, err := target.createFile(fileInput{Mode: "channel", ChannelID: PublicChannel, ClientID: "new", Name: "new.bin", Size: &size}, 1, "owner", u)
	if err != nil {
		t.Fatal(err)
	}
	n, newFileMessage, err := target.completeFile(n)
	if err != nil || newFileMessage == nil || newFileMessage.ID <= oldFileMessage.ID {
		t.Fatalf("file message %+v %v", newFileMessage, err)
	}
	page, err := target.Messages(0, 0, 2)
	if err != nil || len(page) != 2 || page[0].ID != oldFileMessage.ID || page[1].File.ID != n.ID {
		t.Fatalf("history %+v %v", page, err)
	}
	if err := target.markFileStatus(n.ID, "ready", "deleted"); err != nil {
		t.Fatal(err)
	}
	candidates, err := target.cleanupCandidates()
	if err != nil || len(candidates) != 1 || candidates[0] != n.ID {
		t.Fatalf("cleanup %+v %v", candidates, err)
	}
	if err := target.markFilePurged(n.ID); err != nil {
		t.Fatal(err)
	}
	page, err = target.MessagesAfter(oldFileMessage.ID, 50)
	if err != nil || len(page) != 1 || page[0].File.Status != "deleted" {
		t.Fatalf("tombstone %+v %v", page, err)
	}
	if err := target.DeleteSession(u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := target.MigrateSQLite(ctx, path); err != nil {
		t.Fatal(err)
	}
	if _, err := target.Session(u.Token); err == nil {
		t.Fatal("re-import revived a revoked session")
	}
	if n.expires < time.Now().Add(23*time.Hour).Unix() {
		t.Fatal("expiry lost")
	}
}
