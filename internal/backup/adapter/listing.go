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
// half to list one app.
//
// Why caching cannot show a stale list: **the repository changes only through this
// provider.** Every verb that can change what it holds — a snapshot, a commit (kopia
// expires by policy on it), an abort, a delete, retention, a recovery, a restore —
// goes through callRaw, and callRaw drops the listing before and after any verb that
// is not on the read-only list (readOnlyVerbs). A verb nobody has classified counts as
// a write, so a new verb costs a re-read, never a stale page. A backup that has just
// finished therefore appears on the next read exactly as it did when every read was
// live.
//
// The one change Maison does not make is someone pointing a second client at the same
// repository (a kopia UI, a second box) and changing it there. listingTTL bounds how
// long that can go unseen; it is a backstop, not the mechanism.
//
// Readers that arrive while a read is in flight wait for it instead of starting their
// own: the page fires its requests together, and N identical subprocesses answering
// the same question is the cost this exists to remove.

// listingTTL is the backstop for changes made to the repository by something other
// than this Maison. See above.
const listingTTL = 5 * time.Minute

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

// get returns the cached listing, or fetches it through fetch — once, for everyone
// asking at the same time.
//
// The shared fetch does not run on the caller's context: one request giving up must
// not fail the others waiting on the same answer. It is bounded by its own timeout
// (metaTimeout, applied in call). A caller that gives up stops waiting and gets its
// own context's error.
//
// A failed fetch is not cached. The next reader asks again, which is what every read
// did before this cache existed.
func (c *listingCache) get(ctx context.Context, fetch func(context.Context) (map[string][]wireBackup, error)) (map[string][]wireBackup, error) {
	c.mu.Lock()
	if c.all != nil && c.atGen == c.gen && time.Since(c.at) < listingTTL {
		all := c.all
		c.mu.Unlock()
		return all, nil
	}
	f := c.inflight
	if f == nil || f.gen != c.gen {
		// No fetch in flight, or one that started before a write and so cannot answer
		// for after it. Its own waiters still get it; new readers get a fresh one.
		f = &listingFetch{gen: c.gen, done: make(chan struct{})}
		c.inflight = f
		go c.run(context.WithoutCancel(ctx), f, fetch)
	}
	c.mu.Unlock()

	select {
	case <-f.done:
		return f.all, f.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *listingCache) run(ctx context.Context, f *listingFetch, fetch func(context.Context) (map[string][]wireBackup, error)) {
	f.all, f.err = fetch(ctx)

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
