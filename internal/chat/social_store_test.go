package chat

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
)

func TestFriendshipLifecycleAndHistory(t *testing.T) {
	if os.Getenv("COMM_TCP_TEST_STORAGE") != "1" {
		t.Skip("requires disposable MongoDB")
	}
	ctx := context.Background()
	store, err := OpenMongoStore(ctx, os.Getenv("MONGO_URI"), "comm_tcp_friends_"+randomID()[:12])
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	m := store.metadata.(*mongoStore)
	defer m.database.Drop(ctx)
	a := AccountIdentity{ID: randomID(), Username: "甲方"}
	b := AccountIdentity{ID: randomID(), Username: "乙方"}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	generation := func() string {
		t.Helper()
		r, err := m.relation(ctx, a.ID, b.ID, "")
		must(err)
		return r.Generation
	}
	must(m.requestFriend(ctx, a, b))
	pending := generation()
	if err := m.acceptFriend(ctx, a.ID, b.ID, pending); err == nil {
		t.Fatal("requester accepted own invitation")
	}
	if _, err := m.sendDirect(ctx, a.ID, b.ID, pending, "early", "hello"); err == nil {
		t.Fatal("pending contact could send")
	}
	must(m.acceptFriend(ctx, b.ID, a.ID, pending))
	accepted := generation()
	if err := m.removeFriend(ctx, a.ID, b.ID, pending); !errors.Is(err, friendStale) {
		t.Fatalf("stale cancellation after acceptance: %v", err)
	}
	for i := 1; i <= 53; i++ {
		text := fmt.Sprintf("消息-%d", i)
		msg, err := m.sendDirect(ctx, a.ID, b.ID, accepted, fmt.Sprint(i), text)
		must(err)
		if msg.ID != int64(i) {
			t.Fatalf("unexpected ID %d", msg.ID)
		}
	}
	msg, err := m.sendDirect(ctx, a.ID, b.ID, accepted, "1", "消息-1")
	must(err)
	if msg.ID != 1 {
		t.Fatal("lost ack duplicated an archived message")
	}
	page, err := m.messagePage(ctx, b.ID, a.ID, accepted, 0)
	must(err)
	if len(page) != 50 || page[0].ID != 4 || page[49].ID != 53 {
		t.Fatalf("latest page: %v", page)
	}
	older, err := m.messagePage(ctx, b.ID, a.ID, accepted, page[0].ID)
	must(err)
	if len(older) != 3 || older[0].ID != 1 {
		t.Fatalf("earlier page: %v", older)
	}
	if _, err := m.messagePage(ctx, randomID(), a.ID, accepted, 0); err == nil {
		t.Fatal("nonparticipant read conversation")
	}
	must(m.removeFriend(ctx, a.ID, b.ID, accepted))
	if _, err := m.messagePage(ctx, b.ID, a.ID, accepted, 0); err == nil {
		t.Fatal("read while removed")
	}
	must(m.requestFriend(ctx, b, a))
	must(m.acceptFriend(ctx, a.ID, b.ID, generation()))
	if _, err := m.sendDirect(ctx, a.ID, b.ID, accepted, "late", "stale"); !errors.Is(err, friendStale) {
		t.Fatalf("stale send: %v", err)
	}
	page, err = m.messagePage(ctx, b.ID, a.ID, generation(), 0)
	must(err)
	if len(page) != 50 || page[49].ID != 53 {
		t.Fatal("re-adding a friend lost conversation history")
	}
}
