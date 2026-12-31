// Package backup holds the set of backup engines a deployment knows about and the
// two rules that have to hold across them.
//
// The engine is a user-facing choice, which means a box can change it — and the
// moment it can, "which engine is selected" stops being a safe way to find a
// backup. Both rules below exist for that one reason. See docs/backup.md.
package backup

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/yundera/maison/internal/apps"
)

// Set is the engines this deployment knows about, plus which one currently
// receives writes.
//
// Engines are never removed once registered. An engine can stop being *offered* —
// dropped from the picker, superseded, deprecated — but it must stay registered
// read-only, because backups it wrote in the past are still on the box or still in
// a repository, and they have to remain listable, restorable and deletable.
type Set struct {
	mu    sync.RWMutex
	byID  map[string]apps.Provider
	order []string // registration order, so listing is stable across restarts

	// writers is which engines receive backups, by engine ID: every enabled engine.
	//
	// A slice rather than one `written string`: engines are independent destinations
	// and a backup lands in every enabled one at once. The single writer was the last
	// thing that made them mutually exclusive for writing, while List and Locate had
	// always treated them as independent for reading.
	writers []string

	// missing is the engines the configuration enables that are not registered on this
	// box. SetWriters cannot hold them — it refuses an unknown ID — and without them
	// "nothing is enabled" would mean both "the user switched backups off" and "the
	// only destination the user picked has disappeared", which an uninstall has to
	// answer in opposite ways. See Missing.
	missing []string

	// listings caches each engine's whole listing for the store's install picker.
	// See ListForInstall.
	listings map[string]*engineListing
}

// listingTTL is how long the install picker reuses an engine's listing.
//
// It matches the TTL adapter.Provider.Status already keeps for the same reason and
// on the same click path, so the two reads the picker makes — what an engine holds,
// and what to call it on screen — go stale together rather than one of them
// re-entering the repository on its own.
const listingTTL = 30 * time.Second

// engineListing is one engine's entire backup listing, app by app, with the time
// it was taken.
//
// Its mutex is held across the read, not just around the fields: two apps' pickers
// opened in quick succession should cost one query, and the second caller waiting
// for the first is exactly the wait it would have had anyway.
type engineListing struct {
	mu    sync.Mutex
	at    time.Time
	byApp map[string][]apps.Backup
}

// New builds a Set from the engines a deployment has. The first one registered
// receives backups, which makes the local engine — always present, needing no
// configuration — the natural default until the settings say otherwise.
func New(providers ...apps.Provider) *Set {
	s := &Set{byID: map[string]apps.Provider{}}
	for _, p := range providers {
		s.Register(p)
	}
	return s
}

// Register adds an engine. Re-registering an ID replaces the instance but keeps its
// position, so a reconfigured engine does not jump around in the UI.
func (s *Set) Register(p apps.Provider) {
	if p == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id := p.ID()
	if _, seen := s.byID[id]; !seen {
		s.order = append(s.order, id)
	}
	s.byID[id] = p
	// The first engine registered receives everything, so a Set built without any
	// configuration behaves exactly as Maison always has.
	if len(s.writers) == 0 {
		s.writers = []string{id}
	}
}

// IDs returns every registered engine ID in registration order.
func (s *Set) IDs() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string(nil), s.order...)
}

// Get returns one engine by ID.
func (s *Set) Get(id string) (apps.Provider, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.byID[id]
	return p, ok
}

// Writers is every engine a backup writes to, in registration order.
//
// **The write set governs writes only.** Nothing reads through it — see List and
// Locate — because a backup written by an engine that no longer receives anything is
// still the user's backup.
//
// The order is registration order, which puts the local engine first. That is load
// bearing for a fan-out backup: the local pass is the cheap one and it ignores the
// context deadline entirely, so running it first leaves the whole remaining downtime
// budget to the engines that honour one.
func (s *Set) Writers() []apps.Provider {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]apps.Provider, 0, len(s.writers))
	for _, id := range s.order {
		if slices.Contains(s.writers, id) {
			if p := s.byID[id]; p != nil {
				out = append(out, p)
			}
		}
	}
	return out
}

// SetWriters replaces which engines receive backups. It refuses an unknown ID
// rather than silently dropping it, because silently writing somewhere other than
// where the user asked is how a user ends up believing their data is offsite when
// it is not.
//
// An empty set is allowed and means "nothing is backed up" — a real state
// the settings page can produce, and one the backup path reports as a refusal rather
// than backing up nowhere and calling it a success.
func (s *Set) SetWriters(ids []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		if _, ok := s.byID[id]; !ok {
			return fmt.Errorf("unknown backup engine: %s", id)
		}
	}
	s.writers = append([]string(nil), ids...)
	return nil
}

// SetMissing records the engines the configuration enables that this box does not
// have. Replaced wholesale, like SetWriters, by whoever applies the settings.
func (s *Set) SetMissing(ids []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.missing = append([]string(nil), ids...)
}

// Missing is every engine the configuration enables that is not registered.
//
// It is what tells an empty Writers apart: no writers and nothing missing is a box
// where nobody asked for backups, while no writers and something
// missing is a destination that is failing — the user asked, and it cannot be reached.
func (s *Set) Missing() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string(nil), s.missing...)
}

// List returns every backup of one app, from every engine, newest first.
//
// **Backups are NOT merged across engines.** A copy in the local archive and a
// snapshot in a repository are two backups that happen to share a stamp: they were
// written separately, they can be deleted separately, and restoring one is not
// restoring the other. Folding them into a single row meant the identity of a backup
// was (app, stamp), which only holds while exactly one engine is offsite — with two
// remote engines it silently conflated two unrelated snapshots and reported the pair
// as "on this disk + offsite", which was true of neither.
//
// So the identity of a backup is **(engine, app, stamp)**, and every caller that
// restores or deletes one says which engine it means. Engines run independently; the
// selected engine governs writes and nothing else.
//
// An engine that cannot answer is skipped rather than fatal — see logRead.
func (s *Set) List(ctx context.Context, app string) []apps.Backup {
	var out []apps.Backup
	for _, p := range s.providers() {
		out = append(out, s.ListIn(ctx, p.ID(), app)...)
	}
	return sortedBackups(out)
}

// ListIn returns one app's backups from ONE engine, newest first.
//
// This is the shape a caller needs when it presents a group per engine rather than one
// merged list. It exists for the same reason ListAllIn does: a group belongs to an
// engine, and so does the operation its rows start.
//
// It is the per-app read to reach for when a backup that has just finished has to be in
// the answer — the per-app Backups tab, through List. An adapter engine answers it from
// its cached whole listing, which every write verb drops, so "just finished" still holds
// (adapter/listing.go). The store's install picker reads ListForInstall instead, whose
// own cache keeps a last good listing when an engine fails.
//
// An unknown engine lists nothing rather than erroring, which is the same answer the
// engines that cannot be reached give.
func (s *Set) ListIn(ctx context.Context, engine, app string) []apps.Backup {
	// Guarded here, not just in each engine: the name arrives from a URL and reaches a
	// subprocess argument in a remote engine. Nothing to list is the honest answer for
	// a name no app can have.
	if !apps.ValidProjectName(app) {
		return nil
	}
	p, ok := s.Get(engine)
	if !ok {
		return nil
	}
	got, err := p.List(ctx, app)
	if err != nil {
		logRead(err, "list "+app, p)
		return nil
	}
	return sortedBackups(got)
}

// ListForInstall returns one app's backups in each engine that holds any, keyed by
// engine ID — what the store's install-from-backup picker offers when a catalog row
// is clicked.
//
// It answers from each engine's *whole* listing, cached, rather than asking each
// engine about this one app. ListIn is the honest per-app read and stays that for
// the pages that need it, but on this path its cost is a subprocess per engine per
// click: opening the picker on a box with a remote engine measured at eight to
// twenty-seven seconds, during which the Install button did nothing at all. One
// query per engine answers every row in the catalog instead — which is what
// Provider.ListAll is for — and having paid it once, the rest of a browsing session
// is free.
//
// Staleness is bounded and cannot mislead here: the picker lists what could be
// restored onto an app that is *not installed*, so a backup finished in the last
// half-minute being absent from it costs a fresh install nobody was promised
// otherwise. The per-app Backups tab, where a backup that just completed has to
// appear, still reads live through List.
func (s *Set) ListForInstall(ctx context.Context, app string) map[string][]apps.Backup {
	// Guarded here for the same reason ListIn guards it: the name arrives from a URL
	// and is matched against keys a repository supplied.
	if !apps.ValidProjectName(app) {
		return nil
	}
	out := map[string][]apps.Backup{}
	for _, id := range s.IDs() {
		list := s.cachedListing(ctx, id)[app]
		if len(list) == 0 {
			continue
		}
		// Copied before sorting: the slice belongs to the cached listing, and
		// ordering it in place would reorder what every later reader is handed.
		out[id] = sortedBackups(append([]apps.Backup(nil), list...))
	}
	return out
}

// cachedListing returns one engine's entire listing, reading through to the engine
// at most once per listingTTL.
func (s *Set) cachedListing(ctx context.Context, id string) map[string][]apps.Backup {
	p, ok := s.Get(id)
	if !ok {
		return nil
	}
	l := s.listingFor(id)
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.at.IsZero() && time.Since(l.at) < listingTTL {
		return l.byApp
	}
	got, err := p.ListAll(ctx)
	if err != nil {
		logRead(err, "list all", p)
		// A failed read does not evict a listing that is merely old. The picker
		// offering what it offered a moment ago is better than it offering nothing
		// and the install quietly landing on a clean slate.
		return l.byApp
	}
	l.byApp, l.at = got, time.Now()
	return got
}

// listingFor returns the cache slot for an engine, creating it on first use.
func (s *Set) listingFor(id string) *engineListing {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listings == nil {
		s.listings = map[string]*engineListing{}
	}
	l := s.listings[id]
	if l == nil {
		l = &engineListing{}
		s.listings[id] = l
	}
	return l
}

// sortedBackups orders newest first.
//
// Stable, and fed in registration order, so two engines holding the same stamp keep a
// fixed relative order — the local engine first, because it is registered first. A row
// order that changed between reloads would move the delete button under the cursor.
func sortedBackups(out []apps.Backup) []apps.Backup {
	// The stamp is fixed-width and lexically ordered, so comparing names is comparing
	// times. Name (not Stamp) breaks the tie between "<stamp>" and "<stamp>.zip".
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Stamp != out[j].Stamp {
			return out[i].Stamp > out[j].Stamp
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// logRead reports an engine that could not answer a read.
//
// An engine that is not configured contributes nothing and is not an error: that is
// the normal state of a remote engine on a box whose host-side setup has not run, and
// it must not stop the local engine's archives from being listed. Any other error is
// logged and skipped for the same reason — a broken repository should degrade the
// page, not empty it.
func logRead(err error, what string, p apps.Provider) {
	if !errors.Is(err, apps.ErrNotConfigured) {
		log.Printf("backup: %s from engine %s: %v", what, p.ID(), err)
	}
}

// ListAll is the global Backups view: every app with backups in any engine, grouped,
// newest first within each group, with local folder archives measured and totals
// summed.
//
// It asks each engine once — not once per app — because for a remote engine every
// call is a subprocess against the repository, and this page lists every app at once.
// That is the whole reason Provider.ListAll exists in the bulk shape it does.
//
// It is the engine-aware replacement for the old apps.ListAll, which could only ever
// see the data disk. The difference shows up in the case the page exists for — an app
// that is gone from this box — because after a rebuild the only thing that still knows
// the app existed is the repository.
//
// installed marks the orphans (apps.Registry.InstalledCheck); pass nil to skip that.
// backupsDir is needed to measure folder archives, which Measure leaves to the callers
// that actually display a size.
func (s *Set) ListAll(ctx context.Context, backupsDir string, installed func(app string) bool) []apps.AppBackups {
	// app -> every engine's backups of it, concatenated in registration order. Not
	// deduped: see List for why (engine, app, stamp) is the identity.
	byApp := map[string][]apps.Backup{}
	for _, p := range s.providers() {
		got, err := p.ListAll(ctx)
		if err != nil {
			logRead(err, "list all", p)
			continue
		}
		for app, list := range got {
			byApp[app] = append(byApp[app], list...)
		}
	}

	return groupApps(byApp, backupsDir, installed)
}

// ListAllIn is ListAll for ONE engine — the shape the Backups page reads, because it
// shows a tab per engine and each tab is that engine's repository, not a view of a
// union. Totals are per engine for the same reason: a header summing across engines
// would describe a quantity of storage nobody is paying for.
func (s *Set) ListAllIn(ctx context.Context, engine, backupsDir string, installed func(app string) bool) []apps.AppBackups {
	p, ok := s.Get(engine)
	if !ok {
		return nil
	}
	got, err := p.ListAll(ctx)
	if err != nil {
		logRead(err, "list all", p)
		return nil
	}
	return groupApps(got, backupsDir, installed)
}

// groupApps turns app -> backups into the page's per-app groups, measured and sorted.
func groupApps(byApp map[string][]apps.Backup, backupsDir string, installed func(app string) bool) []apps.AppBackups {
	out := make([]apps.AppBackups, 0, len(byApp))
	for app, all := range byApp {
		list := apps.Measure(backupsDir, sortedBackups(all))
		if len(list) == 0 {
			continue
		}
		var total int64
		for i := range list {
			total += list[i].Size
		}
		orphan := installed != nil && !installed(app)
		out = append(out, apps.AppBackups{App: app, Orphan: orphan, Backups: list, Total: total})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].App < out[j].App })
	return out
}

// LocateIn finds a backup in ONE named engine.
//
// This is the shape every user-initiated restore and delete uses, because the user
// picked a row and a row belongs to an engine. Locate below is the weaker form, for
// the one caller that genuinely has no engine to name.
func (s *Set) LocateIn(ctx context.Context, engine, app, stamp string) (apps.Provider, apps.Backup, error) {
	if err := validName(app, stamp); err != nil {
		return nil, apps.Backup{}, err
	}
	p, ok := s.Get(engine)
	if !ok {
		return nil, apps.Backup{}, fmt.Errorf("unknown backup engine: %s", engine)
	}
	got, err := p.List(ctx, app)
	if err != nil {
		return nil, apps.Backup{}, err
	}
	for _, b := range got {
		if b.Name == stamp {
			return p, b, nil
		}
	}
	return nil, apps.Backup{}, fmt.Errorf("backup not found in engine %s: %s", engine, stamp)
}

// Locate finds *an* engine that can serve a read of (app, stamp), with no engine
// named.
//
// It is the compatibility form, not the shape any current UI uses. Every surface that
// offers a backup now offers it as a row belonging to an engine — the Backups page, and
// the store's install-from-backup picker, which used to be the one caller with no
// engine to name — so they all go through LocateIn. This answers the request that
// still arrives without one, from a client that predates the grouped list, by guessing
// as well as it can rather than failing.
//
// **Dispatch is on where the backup actually is, never on which engine is
// selected.** Without this, switching engine orphans every backup the previous one
// wrote — they would still exist, and nothing would be able to reach them.
//
// Among engines that have it, the one offering an instant restore wins: a local
// archive is a rename, so preferring it turns a download into no work at all.
func (s *Set) Locate(ctx context.Context, app, stamp string) (apps.Provider, apps.Backup, error) {
	if err := validName(app, stamp); err != nil {
		return nil, apps.Backup{}, err
	}
	var (
		best   apps.Provider
		bestB  apps.Backup
		bestOK bool
	)
	for _, p := range s.providers() {
		got, err := p.List(ctx, app)
		if err != nil {
			continue
		}
		for _, b := range got {
			if b.Name != stamp {
				continue
			}
			if !bestOK || (p.Caps().InstantRestore && !best.Caps().InstantRestore) {
				best, bestB, bestOK = p, b, true
			}
		}
	}
	if !bestOK {
		return nil, apps.Backup{}, fmt.Errorf("backup not found: %s", stamp)
	}
	return best, bestB, nil
}

// Delete removes one backup from ONE engine.
//
// It used to delete from every engine holding the stamp, which followed from rows
// being merged: one row meant one backup, so deleting it had to remove every copy or
// the row reappeared. Now that a row *is* an engine's backup, deleting the local
// archive must leave the offsite snapshot alone — that is the whole point of keeping
// both, and a delete that quietly took the offsite copy too would destroy the only
// disaster-recovery copy the user had.
func (s *Set) Delete(ctx context.Context, engine, app, stamp string) error {
	p, _, err := s.LocateIn(ctx, engine, app, stamp)
	if err != nil {
		return err
	}
	return p.Delete(ctx, app, stamp)
}

// ErrInstalled refuses a bulk delete aimed at an app that is installed.
//
// The bulk deletes are for clearing what an uninstalled app left behind. For an
// installed app the same click would also take the backup made before its last
// update — the one an owner reaches for when an update goes wrong — so that stays one
// row at a time, deliberately.
var ErrInstalled = errors.New("this app is installed; its backups are deleted one at a time")

// DeleteResult is what a bulk delete did to one app's backups in one engine.
type DeleteResult struct {
	App     string `json:"app"`
	Deleted int    `json:"deleted"`
	// Failed counts the backups that are still there because deleting them failed.
	// Error is the first reason, which is the one the page shows: the rest are almost
	// always the same sentence.
	Failed int    `json:"failed,omitempty"`
	Error  string `json:"error,omitempty"`
}

// BulkDelete is what a bulk delete needs to know about the box, and who follows it.
type BulkDelete struct {
	// Installed is required: with no way to tell an installed app from an uninstalled
	// one there is nothing to stand on, and the answer is a refusal. It is asked again
	// before every backup, not once — the page's list can be minutes old, a repository
	// takes seconds per snapshot, and an app reinstalled meanwhile is no longer the
	// uninstalled app the owner agreed to clear.
	Installed func(app string) bool
	// Skip names an app to leave alone whatever its state, or nil. The server passes
	// the apps a restore is running for: a restore of an uninstalled app has no folder
	// yet, so it looks uninstalled until it lands. Asked before every backup too.
	Skip func(app string) bool
	// Progress, or nil, is told how many backups there are once they are counted, then
	// again after each one.
	Progress func(BulkProgress)
}

// BulkProgress is how far a bulk delete has got, over every app it covers.
type BulkProgress struct {
	Total   int `json:"total"`
	Deleted int `json:"deleted"`
	Failed  int `json:"failed"`
}

func (o BulkDelete) report(p BulkProgress) {
	if o.Progress != nil {
		o.Progress(p)
	}
}

// spared reports whether app may not be touched at this moment.
func (o BulkDelete) spared(app string) bool {
	return o.Installed == nil || o.Installed(app) || (o.Skip != nil && o.Skip(app))
}

// DeleteAllOf removes every backup of one uninstalled app from ONE engine.
//
// Still one engine, for the reason Delete gives: clearing an app's archives off the
// data disk must leave its offsite snapshots alone. It deletes backup by backup and
// carries on past a failure, so one stuck snapshot does not keep the rest, and the
// result says how many are left.
func (s *Set) DeleteAllOf(ctx context.Context, engine, app string, o BulkDelete) (DeleteResult, error) {
	res := DeleteResult{App: app}
	if !apps.ValidProjectName(app) {
		return res, fmt.Errorf("invalid app name: %s", app)
	}
	if o.Installed == nil || o.Installed(app) {
		return res, ErrInstalled
	}
	p, ok := s.Get(engine)
	if !ok {
		return res, fmt.Errorf("unknown backup engine: %s", engine)
	}
	// The engine's own error, not ListIn's silent nothing: "deleted 0" about a
	// repository that could not be reached would read as an app with no backups.
	list, err := p.List(ctx, app)
	if err != nil {
		return res, err
	}
	prog := BulkProgress{Total: len(list)}
	o.report(prog)
	return deleteEach(ctx, p, app, list, o, &prog), nil
}

// deleteEach deletes one app's backups, stopping if the app comes back meanwhile.
func deleteEach(ctx context.Context, p apps.Provider, app string, list []apps.Backup, o BulkDelete, prog *BulkProgress) DeleteResult {
	res := DeleteResult{App: app}
	for _, b := range list {
		if o.spared(app) {
			break
		}
		if err := p.Delete(ctx, app, b.Name); err != nil {
			res.Failed++
			prog.Failed++
			if res.Error == "" {
				res.Error = err.Error()
			}
		} else {
			res.Deleted++
			prog.Deleted++
		}
		o.report(*prog)
	}
	return res
}

// DeleteUninstalled clears every uninstalled app's backups from ONE engine — the
// "delete all" over the page's uninstalled list.
//
// One result per app it found, in name order; an app it skipped or that turned out to
// be installed has none.
func (s *Set) DeleteUninstalled(ctx context.Context, engine string, o BulkDelete) ([]DeleteResult, error) {
	if o.Installed == nil {
		return nil, ErrInstalled
	}
	p, ok := s.Get(engine)
	if !ok {
		return nil, fmt.Errorf("unknown backup engine: %s", engine)
	}
	all, err := p.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	var prog BulkProgress
	names := make([]string, 0, len(all))
	for app, list := range all {
		if apps.ValidProjectName(app) && !o.spared(app) {
			names = append(names, app)
			prog.Total += len(list)
		}
	}
	sort.Strings(names)
	o.report(prog)
	out := []DeleteResult{}
	for _, app := range names {
		if o.spared(app) {
			continue
		}
		out = append(out, deleteEach(ctx, p, app, sortedBackups(all[app]), o, &prog))
	}
	return out, nil
}

// validName rejects an app or backup name that is not one, before any engine is
// asked about it.
//
// The set is the single door every read and delete goes through, so this is where the
// traversal guard belongs: an engine must not be handed a name that could become a
// path, and "notes" must come back as a malformed request rather than as a backup
// that happens not to exist — the second invites a retry, the first says what is
// wrong. Each provider still validates for itself; this is the check that does not
// depend on every future engine remembering to.
func validName(app, stamp string) error {
	if !apps.ValidProjectName(app) {
		return fmt.Errorf("invalid app name: %s", app)
	}
	if _, ok := apps.ParseBackupName(app, stamp); !ok {
		return fmt.Errorf("not a backup name: %s", stamp)
	}
	return nil
}

// providers returns a snapshot of the registered engines in registration order, so
// callers iterate without holding the lock across engine calls that may block on a
// network.
func (s *Set) providers() []apps.Provider {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]apps.Provider, 0, len(s.order))
	for _, id := range s.order {
		out = append(out, s.byID[id])
	}
	return out
}
