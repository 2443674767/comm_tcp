package chat

import (
	"net"
	"net/http"
	"sync"
	"time"
)

type attemptKey struct {
	peer     string
	username string
}
type attemptWindow struct {
	start time.Time
	count int
}

// Each bcrypt comparison or hash occupies one slot. Attempts for one target
// from one peer share a window. Registrations share a separate per-peer quota.
type accountGate struct {
	mu        sync.Mutex
	slots     chan struct{}
	windows   map[attemptKey]attemptWindow
	lastSweep time.Time
}

func newAccountGate() *accountGate {
	return &accountGate{slots: make(chan struct{}, 4), windows: make(map[attemptKey]attemptWindow)}
}

func (g *accountGate) allow(now time.Time, peer, key string, register bool) bool {
	limit := 8
	if register {
		key = ""
		limit = 16
	}
	k := attemptKey{peer: peer, username: key}
	g.mu.Lock()
	defer g.mu.Unlock()
	if now.Sub(g.lastSweep) >= time.Minute {
		for id, w := range g.windows {
			if now.Sub(w.start) >= time.Minute {
				delete(g.windows, id)
			}
		}
		g.lastSweep = now
	}
	window, ok := g.windows[k]
	if !ok && len(g.windows) >= 4096 {
		return false
	}
	if !ok || now.Sub(window.start) >= time.Minute {
		window = attemptWindow{start: now}
	}
	if window.count >= limit {
		return false
	}
	window.count++
	g.windows[k] = window
	return true
}

func (g *accountGate) acquire(r *http.Request, key string, register bool) bool {
	select {
	case g.slots <- struct{}{}:
	default:
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	// The local frontend overwrites this header with the actual source address.
	if ip.IsLoopback() {
		if real := net.ParseIP(r.Header.Get("X-Real-IP")); real != nil {
			host = real.String()
		}
	}
	if !g.allow(time.Now(), host, key, register) {
		g.release()
		return false
	}
	return true
}
func (g *accountGate) release() { <-g.slots }
