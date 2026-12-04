package adapter

import (
	"context"
	"sync"
	"time"
)

// --- the listing cache --------------------------------------------------------
//
// Every read of what an engine holds — the Backups page, an app's Backups tab, the
// "your files" card, the store's install picker — is answered from one `list-all`,
// cached here, rather than a verb per question.
//
// Why: each verb is a `docker exec` plus a kopia process that opens the repository
// from scratch, and that open is a round trip to the storage. Measured on holyhorse
// (2026-12-04) it is 1.0–1.5 s of kopia and 0.3–0.4 s of exec per call, whatever is
// asked — so the Backups page, which asked `status`, `list-all` and `list userdata`
// in a row, took five seconds to show a 7 KB answer, and an app's tab took one and a
// half to list one app. A cold `list-all` alone is 2.5–3.2 s there.
//
// Why Maison's own writes are never missing from it: **the repository changes only
// through this provider.** Every verb that can change what it holds — a snapshot, a
// commit (kopia expires by policy on it), an abort, a delete, retention, a recovery, a
// restore — goes through callRaw, and callRaw drops the listing before and after any
// verb that is not on the read-only list (readOnlyVerbs). A verb nobody has classified
// counts as a write, so a new verb costs a re-read, never a stale page. A backup that
// has just finished therefore appears on the next read exactly as it did when every
// read was live.
//
// Why the page does not wait for kopia even when the listing is old: a listing that
// no write has dropped can only be out of date through a change Maison did not make —
// someone pointing a second client at the same repository (a kopia UI, a second box).
// Past listingTTL such a listing is still served, at once, and a fresh one is fetched
// behind it, so the change shows on the next load instead of costing every load the
// repository open. listingStaleMax bounds how old a listing can be and still be
// served that way; past it the reader waits, as every read did before this cache.
//
// Why it is usually warm: the server fetches it once when Maison starts (warmBackups),
// and the provider fetches it again shortly after a burst of writes — the nightly
// run, a backup by hand — settles (Provider.wrote). An owner opening the page the
// next morning finds the listing the 03:00 run left behind.
//
// Readers that arrive while a read is in flight wait for it instead of starting their
// own: the page fires its requests together, and N identical subprocesses answering
// the same question is the cost this exists to remove.

// listingTTL is how long a listing is served without fetching a new one behind it.
const listingTTL = 5 * time.Minute

// listingStaleMax is how old a listing no write has dropped can be and still be served
// while its replacement is fetched. A day: long enough to span from one nightly run to
// the next, so a page opened during the day never waits on the repository.
const listingStaleMax = 24 * time.Hour

// readOnlyVerbs are the verbs that cannot change what the repository holds. Anything
// else drops the cached listing. materialize and entries read a snapshot; they write
// only to the data disk.
var readOnlyVerbs = map[string]bool{
	"capabilities": true,
	"status":       true,
	"probe":        true,
	"list":         true,
	"list-all":     true,
	"entries":      true,
	"materialize":  true,
}

// listingCache is one engine's whole `list-all`, by source id.
//
// gen is bumped by every write. A listing is served only if it was fetched entirely
// after the last bump: one fetched across a write may or may not contain it, and
// "may not" is a backup that just finished missing from the page.
type listingCache struct {
	// fetch reads the listing from the engine. Set once, when the provider is built.
	fetch func(context.Context) (map[string][]wireBackup, error)

	mu       sync.Mutex
	gen      uint64
	at       time.Time
	atGen    uint64
	all      map[string][]wireBackup
	inflight *listingFetch
}

// listingFetch is one `list-all` in flight, shared by everyone who asked while it ran.
type listingFetch struct {
	gen  uint64
	done chan struct{}
	all  map[string][]wireBackup
	err  error
}

// invalidate drops the listing. Called around every write verb.
func (c *listingCache) invalidate() {
	c.mu.Lock()
	c.gen++
	c.mu.Unlock()
}

// get returns the cached listing, or fetches it — once, for everyone asking at the
// same time.
//
// The shared fetch does not run on the caller's context: one request giving up must
// not fail the others waiting on the same answer. It is bounded by its own timeout
// (metaTimeout, applied in call). A caller that gives up stops waiting and gets its
// own context's error.
//
// A failed fetch is not cached. The next reader asks again, which is what every read
// did before this cache existed. A listing that was being served stale stays served:
// a failed refresh does not make what it would have replaced wrong.
func (c *listingCache) get(ctx context.Context) (map[string][]wireBackup, error) {
	c.mu.Lock()
	if c.all != nil && c.atGen == c.gen {
		all, age := c.all, time.Since(c.at)
		if age >= listingTTL && age < listingStaleMax {
			c.startLocked() // served now, replaced behind it
		}
		if age < listingStaleMax {
			c.mu.Unlock()
			return all, nil
		}
	}
	f := c.startLocked()
	c.mu.Unlock()

	select {
	case <-f.done:
		return f.all, f.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// refresh fetches the listing in the background unless a fetch is already running.
// Nobody waits on it; the next reader is served its result.
func (c *listingCache) refresh() {
	c.mu.Lock()
	c.startLocked()
	c.mu.Unlock()
}

// startLocked returns the fetch that answers for the current gen, starting one if
// there is none. c.mu must be held.
func (c *listingCache) startLocked() *listingFetch {
	f := c.inflight
	if f == nil || f.gen != c.gen {
		// No fetch in flight, or one that started before a write and so cannot answer
		// for after it. Its own waiters still get it; new readers get a fresh one.
		f = &listingFetch{gen: c.gen, done: make(chan struct{})}
		c.inflight = f
		go c.run(f)
	}
	return f
}

func (c *listingCache) run(f *listingFetch) {
	f.all, f.err = c.fetch(context.Background())

	c.mu.Lock()
	if c.inflight == f {
		c.inflight = nil
	}
	// Stored only if no write happened while it ran — see listingCache.
	if f.err == nil && f.gen == c.gen {
		c.all, c.at, c.atGen = f.all, time.Now(), f.gen
	}
	c.mu.Unlock()
	close(f.done)
}
