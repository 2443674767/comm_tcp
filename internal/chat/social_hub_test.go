package chat

import "testing"

func TestSocialChangesReachOnlyParticipatingAccounts(t *testing.T) {
	app := &Server{hub: newHub()}
	add := func(account, session, channel string) *client {
		c := &client{user: Session{ID: session, AccountID: account}, channel: channel, send: make(chan []byte, 4)}
		app.hub.clients[c] = true
		return c
	}
	phone := add("a", "first", "public")
	laptop := add("a", "second", "other")
	friend := add("b", "third", "public")
	stranger := add("c", "fourth", "public")
	guest := add("", "a", "public")
	app.socialChanged("a", "b")
	for _, c := range []*client{phone, laptop, friend} {
		select {
		case event := <-c.send:
			if string(event) != `{"type":"social_changed"}` {
				t.Errorf("unexpected private event %q", event)
			}
		default:
			t.Error("account connection missed update")
		}
	}
	if len(guest.send) != 0 || len(stranger.send) != 0 {
		t.Fatal("friend event reached an unrelated connection")
	}
}
