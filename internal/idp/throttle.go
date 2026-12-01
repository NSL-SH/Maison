package idp

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Login throttling. One account means a permanent lockout would hand an attacker
// the owner's door, so there is none: failures from one source earn an exponential
// delay (from the 5th, 1s doubling, capped at 15 minutes), and a burst across all
// sources slows every attempt down by a second.

const (
	freeFailures = 5
	maxDelay     = 15 * time.Minute
	globalWindow = time.Minute
	globalBurst  = 30
	forgetAfter  = time.Hour
)

type throttle struct {
	mu     sync.Mutex
	by     map[string]*tstate
	recent []time.Time
}

type tstate struct {
	fails int
	until time.Time
	last  time.Time
}

func newThrottle() *throttle { return &throttle{by: map[string]*tstate{}} }

// wait is how long key must still wait before it may try again; 0 when it may.
func (t *throttle) wait(key string) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	if st := t.by[key]; st != nil {
		if d := time.Until(st.until); d > 0 {
			return d
		}
	}
	return 0
}

// busy reports whether failures across every source are arriving in a burst.
func (t *throttle) busy() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.trim(time.Now())
	return len(t.recent) >= globalBurst
}

func (t *throttle) fail(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	t.trim(now)
	t.recent = append(t.recent, now)
	st := t.by[key]
	if st == nil {
		st = &tstate{}
		t.by[key] = st
	}
	st.fails++
	st.last = now
	if st.fails >= freeFailures {
		d := time.Second << min(st.fails-freeFailures, 20)
		if d > maxDelay {
			d = maxDelay
		}
		st.until = now.Add(d)
	}
}

func (t *throttle) succeed(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.by, key)
}

// trim drops what is too old to matter; t.mu held.
func (t *throttle) trim(now time.Time) {
	i := 0
	for i < len(t.recent) && now.Sub(t.recent[i]) > globalWindow {
		i++
	}
	t.recent = t.recent[i:]
	for k, st := range t.by {
		if now.Sub(st.last) > forgetAfter && now.After(st.until) {
			delete(t.by, k)
		}
	}
}

// sourceKey identifies where an attempt comes from: the right-most
// X-Forwarded-For entry (the one the proxy in front of Maison added, which the
// client cannot forge), else the peer address.
func sourceKey(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		if v := strings.TrimSpace(parts[len(parts)-1]); v != "" {
			return v
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
