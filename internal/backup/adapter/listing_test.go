package adapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yundera/maison/internal/apps"
	"github.com/yundera/maison/internal/config"
)

// fakeEngine stands in for the docker binary: it records the verb of every invocation
// and answers list-all from a file the test controls, so a test can change what the
// "repository" holds between reads.
type fakeEngine struct {
	t       *testing.T
	dir     string
	p       *Provider
	listing string // path of the list-all answer
	log     string // one verb per line
}

const fakeDocker = `#!/bin/sh
verb=""
stamp=""
for a in "$@"; do
  case "$a" in --stamp=*) stamp="${a#--stamp=}" ;; esac
  case "$a" in
    list-all|list|status|delete|commit|snapshot|entries|materialize) [ -z "$verb" ] && verb="$a" ;;
  esac
done
echo "$verb" >> "%LOG%"
[ -f "%DIR%/delay" ] && sleep "$(cat "%DIR%/delay")"
case "$verb" in
  list-all)
    [ -f "%DIR%/fail" ] && { echo "repository unreachable" >&2; exit 1; }
    printf '{"type":"result","result":%s}\n' "$(tr -d '\n' < "%LISTING%")" ;;
  commit) printf '{"type":"result","result":{"sourceId":"app:x","stamp":"%s"}}\n' "$stamp" ;;
  status) echo '{"type":"result","result":{"configured":true,"connected":true}}' ;;
  *) echo '{"type":"result","result":{}}' ;;
esac
`

func newFakeEngine(t *testing.T) *fakeEngine {
	t.Helper()
	dir := t.TempDir()
	f := &fakeEngine{t: t, dir: dir, listing: filepath.Join(dir, "listing.json"), log: filepath.Join(dir, "calls.log")}
	script := strings.NewReplacer("%LOG%", f.log, "%DIR%", dir, "%LISTING%", f.listing).Replace(fakeDocker)
	bin := filepath.Join(dir, "docker")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	f.hold(`{}`)
	cfg := config.Config{DataRoot: t.TempDir()}
	f.p = New(cfg, Descriptor{EngineID: "kopia", Image: "i:1", Hostname: "h"})
	f.p.runner.Docker = bin
	return f
}

// hold sets what the repository's list-all answers.
func (f *fakeEngine) hold(listing string) {
	f.t.Helper()
	if err := os.WriteFile(f.listing, []byte(listing), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeEngine) set(name, body string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(body), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// calls returns how many times each verb ran.
func (f *fakeEngine) calls() map[string]int {
	f.t.Helper()
	b, err := os.ReadFile(f.log)
	if err != nil && !os.IsNotExist(err) {
		f.t.Fatal(err)
	}
	out := map[string]int{}
	for _, l := range strings.Fields(string(b)) {
		out[l]++
	}
	return out
}

const twoSources = `{
  "app:jellyfin": [{"sourceId":"app:jellyfin","stamp":"2026-12-01_030000","size":10}],
  "userdata":     [{"sourceId":"userdata","stamp":"2026-12-01_040000","size":20}]
}`

// The Backups page asks for every app, the "your files" card for the user-data set and
// an app's tab for one app. All three are one repository open, not three.
func TestEveryReadSharesOneListing(t *testing.T) {
	f := newFakeEngine(t)
	f.hold(twoSources)
	ctx := context.Background()

	all, err := f.p.ListAll(ctx)
	if err != nil || len(all["jellyfin"]) != 1 {
		t.Fatalf("ListAll = %v, %v; want jellyfin's backup", all, err)
	}
	if _, ok := all["userdata"]; ok {
		t.Error("ListAll surfaced the user-data set as an app")
	}
	ud, err := f.p.ListUserData(ctx)
	if err != nil || len(ud) != 1 || ud[0].Size != 20 {
		t.Fatalf("ListUserData = %+v, %v; want the one user-data snapshot", ud, err)
	}
	one, err := f.p.List(ctx, "jellyfin")
	if err != nil || len(one) != 1 || one[0].Stamp != "2026-12-01_030000" {
		t.Fatalf("List(jellyfin) = %+v, %v", one, err)
	}
	none, err := f.p.List(ctx, "immich")
	if err != nil || none == nil || len(none) != 0 {
		t.Fatalf("List(immich) = %#v, %v; want an empty, non-nil list", none, err)
	}

	if c := f.calls(); c["list-all"] != 1 || c["list"] != 0 {
		t.Errorf("verbs run = %v, want one list-all and no per-source list", c)
	}
}

// A backup that has just finished has to be on the next read. Every write verb drops
// the listing, whatever it returned.
func TestAWriteDropsTheListing(t *testing.T) {
	f := newFakeEngine(t)
	ctx := context.Background()
	if got, _ := f.p.List(ctx, "jellyfin"); len(got) != 0 {
		t.Fatalf("first read = %v, want nothing", got)
	}

	// The repository gains a backup through a commit — the way a backup lands.
	f.hold(twoSources)
	if _, err := f.p.Commit(ctx, "jellyfin", "2026-12-01_030000", apps.SnapshotOpts{}, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.p.List(ctx, "jellyfin"); len(got) != 1 {
		t.Fatalf("read after the commit = %v, want the committed backup", got)
	}

	// And loses it through a delete.
	f.hold(`{}`)
	if err := f.p.Delete(ctx, "jellyfin", "2026-12-01_030000"); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.p.List(ctx, "jellyfin"); len(got) != 0 {
		t.Fatalf("read after the delete = %v, want nothing", got)
	}
	if c := f.calls(); c["list-all"] != 3 {
		t.Errorf("list-all ran %d times, want 3 (one per write in between)", c["list-all"])
	}
}

// Reads with no write in between are answered from the cache.
func TestReadsWithoutAWriteAreCached(t *testing.T) {
	f := newFakeEngine(t)
	f.hold(twoSources)
	for i := 0; i < 5; i++ {
		if _, err := f.p.ListAll(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	// A read-only verb does not drop it either.
	_ = f.p.call(context.Background(), metaTimeout, nil, nil, "entries", "--source-id=userdata", "--stamp=2026-12-01_040000")
	if _, err := f.p.ListAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c := f.calls(); c["list-all"] != 1 {
		t.Errorf("list-all ran %d times for six reads, want 1", c["list-all"])
	}
}

// The page fires its requests together. They share one list-all instead of each
// opening the repository.
func TestConcurrentReadersShareOneFetch(t *testing.T) {
	f := newFakeEngine(t)
	f.hold(twoSources)
	f.set("delay", "0.3")

	var wg sync.WaitGroup
	var failed atomic.Int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got, err := f.p.List(context.Background(), "jellyfin"); err != nil || len(got) != 1 {
				failed.Add(1)
			}
		}()
	}
	wg.Wait()
	if failed.Load() != 0 {
		t.Fatalf("%d readers got a wrong answer", failed.Load())
	}
	if c := f.calls(); c["list-all"] != 1 {
		t.Errorf("eight concurrent readers ran list-all %d times, want 1", c["list-all"])
	}
}

// A failed read is not remembered: the next reader asks the engine again, as every
// read did before there was a cache.
func TestAFailedListingIsNotCached(t *testing.T) {
	f := newFakeEngine(t)
	f.hold(twoSources)
	f.set("fail", "1")
	if _, err := f.p.ListAll(context.Background()); err == nil {
		t.Fatal("ListAll succeeded against a failing engine")
	}
	if err := os.Remove(filepath.Join(f.dir, "fail")); err != nil {
		t.Fatal(err)
	}
	if got, err := f.p.ListAll(context.Background()); err != nil || len(got["jellyfin"]) != 1 {
		t.Fatalf("ListAll after recovery = %v, %v", got, err)
	}
}

// An engine the owner disabled answers nothing — not even from a listing it cached
// while it was enabled.
func TestADisabledEngineDoesNotServeItsCache(t *testing.T) {
	f := newFakeEngine(t)
	f.hold(twoSources)
	approved := true
	f.p.approved = func() bool { return approved }
	if _, err := f.p.ListAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	approved = false
	if _, err := f.p.ListAll(context.Background()); !errors.Is(err, ErrNotApproved) {
		t.Fatalf("ListAll on a disabled engine = %v, want ErrNotApproved", err)
	}
}

// A listing fetched while a write ran may or may not contain it, so it is not kept.
func TestAListingFetchedAcrossAWriteIsNotKept(t *testing.T) {
	c := &listingCache{}
	var fetches atomic.Int32
	release := make(chan struct{})
	fetch := func(context.Context) (map[string][]wireBackup, error) {
		if fetches.Add(1) == 1 {
			<-release // the first fetch is still running when the write lands
		}
		return map[string][]wireBackup{}, nil
	}
	c.fetch = fetch

	done := make(chan struct{})
	go func() {
		_, _ = c.get(context.Background())
		close(done)
	}()
	waitFor(t, func() bool { return fetches.Load() == 1 })
	c.invalidate() // a write
	close(release)
	<-done

	if _, err := c.get(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := fetches.Load(); n != 2 {
		t.Errorf("fetches = %d, want 2 — the listing read across the write was served", n)
	}
}

// A caller that gives up stops waiting, and does not fail the fetch for the others.
func TestAGivingUpReaderDoesNotCancelTheSharedFetch(t *testing.T) {
	c := &listingCache{}
	release := make(chan struct{})
	fetch := func(ctx context.Context) (map[string][]wireBackup, error) {
		<-release
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return map[string][]wireBackup{"app:x": nil}, nil
	}
	c.fetch = fetch
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { _, err := c.get(ctx); errc <- err }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("the reader that gave up got %v, want context.Canceled", err)
	}
	close(release)
	got, err := c.get(context.Background())
	if err != nil || got == nil {
		t.Fatalf("the shared fetch failed with its first reader: %v, %v", got, err)
	}
}

// The settings page asks for the status and the archive list together; both used to
// probe the repository. One probe answers both.
func TestConcurrentStatusCallsShareOneProbe(t *testing.T) {
	f := newFakeEngine(t)
	f.set("delay", "0.3")
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if st := f.p.Status(context.Background()); !st.Connected {
				t.Errorf("Status = %+v, want connected", st)
			}
		}()
	}
	wg.Wait()
	if c := f.calls(); c["status"] != 1 {
		t.Errorf("four concurrent Status calls probed %d times, want 1", c["status"])
	}
}

// age makes the cached listing look fetched d ago.
func (c *listingCache) age(d time.Duration) {
	c.mu.Lock()
	c.at = time.Now().Add(-d)
	c.mu.Unlock()
}

// A listing past its TTL that no write has dropped is served at once, and a new one is
// fetched behind it for the next reader.
func TestAnOldListingIsServedWhileItIsReplaced(t *testing.T) {
	f := newFakeEngine(t)
	f.hold(twoSources)
	ctx := context.Background()
	if _, err := f.p.ListAll(ctx); err != nil {
		t.Fatal(err)
	}
	// Changed behind Maison's back (a kopia UI on the same repository), and an hour on.
	f.hold(`{}`)
	f.p.listing.age(time.Hour)
	f.set("delay", "0.3")

	start := time.Now()
	got, err := f.p.ListAll(ctx)
	if err != nil || len(got["jellyfin"]) != 1 {
		t.Fatalf("ListAll = %v, %v; want the listing it had", got, err)
	}
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Errorf("an old listing took %v to serve; it should not wait for the engine", d)
	}
	waitFor(t, func() bool {
		got, _ := f.p.ListAll(ctx)
		return len(got["jellyfin"]) == 0
	})
	if c := f.calls(); c["list-all"] != 2 {
		t.Errorf("list-all ran %d times, want 2 (the first read and one behind the old listing)", c["list-all"])
	}
}

// Past listingStaleMax the reader waits for a fresh listing, as before the cache.
func TestATooOldListingIsNotServed(t *testing.T) {
	f := newFakeEngine(t)
	f.hold(twoSources)
	ctx := context.Background()
	if _, err := f.p.ListAll(ctx); err != nil {
		t.Fatal(err)
	}
	f.hold(`{}`)
	f.p.listing.age(listingStaleMax + time.Minute)
	if got, _ := f.p.ListAll(ctx); len(got["jellyfin"]) != 0 {
		t.Fatalf("ListAll = %v; a listing older than listingStaleMax was served", got)
	}
}

// Once writes stop, the listing and the status are fetched again without anyone
// asking — so the page opened after the nightly run is already warm — and a burst of
// writes costs one refresh, not one each.
func TestWritesSettleIntoOneRefresh(t *testing.T) {
	old := settleDelay
	settleDelay = 100 * time.Millisecond
	t.Cleanup(func() { settleDelay = old })

	f := newFakeEngine(t)
	f.hold(twoSources)
	ctx := context.Background()
	for _, app := range []string{"a", "b", "c"} {
		if _, err := f.p.Commit(ctx, app, "2026-12-01_030000", apps.SnapshotOpts{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if c := f.calls(); c["list-all"] != 0 {
		t.Fatalf("list-all ran %d times during the writes, want 0", c["list-all"])
	}
	waitFor(t, func() bool { c := f.calls(); return c["list-all"] == 1 && c["status"] == 1 })
	time.Sleep(300 * time.Millisecond)
	if c := f.calls(); c["list-all"] != 1 || c["status"] != 1 {
		t.Errorf("after three writes: %v, want one list-all and one status", c)
	}
	// And it is what the next read is served.
	if _, err := f.p.ListAll(ctx); err != nil {
		t.Fatal(err)
	}
	if c := f.calls(); c["list-all"] != 1 {
		t.Errorf("the read after the refresh ran list-all again (%d)", c["list-all"])
	}
}

// The page's status read answers from the last probe at once and probes behind it;
// Status, which the detectors call, never answers older than statusTTL.
func TestShownStatusServesTheLastProbe(t *testing.T) {
	f := newFakeEngine(t)
	ctx := context.Background()
	if st := f.p.Status(ctx); !st.Connected {
		t.Fatalf("Status = %+v", st)
	}
	f.p.mu.Lock()
	f.p.statusAt = time.Now().Add(-time.Hour)
	f.p.mu.Unlock()
	f.set("delay", "0.3")

	start := time.Now()
	if st := f.p.ShownStatus(ctx); !st.Connected {
		t.Fatalf("ShownStatus = %+v, want the last probe", st)
	}
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Errorf("ShownStatus took %v; it should not wait for a probe", d)
	}
	waitFor(t, func() bool { return f.calls()["status"] == 2 })

	f.p.mu.Lock()
	f.p.statusAt = time.Now().Add(-time.Hour)
	f.p.mu.Unlock()
	start = time.Now()
	f.p.Status(ctx)
	if d := time.Since(start); d < 250*time.Millisecond {
		t.Errorf("Status answered in %v from an hour-old probe; it must probe", d)
	}
}

// After Invalidate — a recovery, an approval — the page waits for a real probe.
func TestShownStatusDoesNotServeAnInvalidatedProbe(t *testing.T) {
	f := newFakeEngine(t)
	ctx := context.Background()
	f.p.Status(ctx)
	f.p.Invalidate()
	f.p.ShownStatus(ctx)
	if c := f.calls(); c["status"] != 2 {
		t.Errorf("status probed %d times, want 2 — the invalidated answer was served", c["status"])
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition never became true")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
