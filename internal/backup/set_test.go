package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yundera/maison/internal/apps"
	"github.com/yundera/maison/internal/backup/backuptest"
	"github.com/yundera/maison/internal/config"
)

const (
	older = "2026-01-01_120000"
	newer = "2026-02-02_120000"
)

func names(bs []apps.Backup) []string {
	out := make([]string, len(bs))
	for i, b := range bs {
		out[i] = b.Name
	}
	return out
}

// The write engine is a choice; reading must not follow it. This is the rule that
// keeps a user's existing backups reachable after they switch engines — without it
// they are all still there and none of them can be found.
func TestReadingIgnoresTheSelectedEngine(t *testing.T) {
	local := backuptest.NewLocalLike(apps.EngineLocal)
	remote := backuptest.NewRemote("kopia")
	local.Seed("jellyfin", older)
	remote.Seed("jellyfin", newer)

	s := New(local, remote)
	if err := s.SetWriters([]string{"kopia"}); err != nil {
		t.Fatalf("SetWriters: %v", err)
	}

	// Selected engine is kopia, but the local archive must still be listed...
	got := names(s.List(context.Background(), "jellyfin"))
	if len(got) != 2 || got[0] != newer || got[1] != older {
		t.Fatalf("List = %v, want newest-first [%s %s]", got, newer, older)
	}

	// ...and still be reachable for restore, from the engine that actually has it.
	p, _, err := s.Locate(context.Background(), "jellyfin", older)
	if err != nil {
		t.Fatalf("Locate(%s): %v", older, err)
	}
	if p.ID() != apps.EngineLocal {
		t.Fatalf("Locate(%s) dispatched to %q, want the engine holding it (%q)", older, p.ID(), apps.EngineLocal)
	}
}

// A stamp held by two engines is TWO backups, not one seen twice. They were written
// separately and can be deleted separately, so each gets its own row naming its own
// engine — the old union folded them together, which only ever worked while exactly
// one engine was offsite.
func TestEnginesAreNotMergedIntoOneRow(t *testing.T) {
	local := backuptest.NewLocalLike(apps.EngineLocal)
	remote := backuptest.NewRemote("kopia")
	local.Seed("jellyfin", newer)
	remote.Seed("jellyfin", newer)

	got := New(local, remote).List(context.Background(), "jellyfin")
	if len(got) != 2 {
		t.Fatalf("List returned %d rows for one stamp in two engines: %v", len(got), names(got))
	}
	// Registration order breaks the tie, so the local engine leads and the order is
	// the same on every reload.
	if got[0].Engine != apps.EngineLocal || got[1].Engine != "kopia" {
		t.Errorf("engines = %q, %q; want %q then kopia", got[0].Engine, got[1].Engine, apps.EngineLocal)
	}
	for _, b := range got {
		if b.Tier == "both" {
			t.Errorf("row from engine %s still reports the merged tier %q", b.Engine, b.Tier)
		}
	}
}

// Among engines holding the same backup, the one that can restore it without
// copying wins — otherwise a backup that is sitting on the local disk would be
// downloaded again.
func TestLocatePrefersInstantRestore(t *testing.T) {
	remote := backuptest.NewRemote("kopia")
	local := backuptest.NewLocalLike(apps.EngineLocal)
	remote.Seed("jellyfin", newer)
	local.Seed("jellyfin", newer)

	// Registered remote-first, so a naive "first match wins" would pick the wrong one.
	p, _, err := New(remote, local).Locate(context.Background(), "jellyfin", newer)
	if err != nil {
		t.Fatalf("Locate: %v", err)
	}
	if p.ID() != apps.EngineLocal {
		t.Fatalf("Locate picked %q, want %q (instant restore)", p.ID(), apps.EngineLocal)
	}
}

// An unconfigured remote engine is the normal state of a box whose host-side setup
// has not run. It must contribute nothing rather than empty the page.
func TestUnconfiguredEngineDoesNotBreakListing(t *testing.T) {
	local := backuptest.NewLocalLike(apps.EngineLocal)
	local.Seed("jellyfin", newer)
	remote := backuptest.NewRemote("kopia")
	remote.ListErr = apps.ErrNotConfigured

	got := New(local, remote).List(context.Background(), "jellyfin")
	if len(got) != 1 || got[0].Name != newer {
		t.Fatalf("List = %v, want the local archive to survive an unconfigured engine", names(got))
	}
}

// A broken repository should degrade the page, not empty it — same reasoning as
// above, but for a real failure rather than an expected state.
func TestBrokenEngineDoesNotBreakListing(t *testing.T) {
	local := backuptest.NewLocalLike(apps.EngineLocal)
	local.Seed("jellyfin", newer)
	remote := backuptest.NewRemote("kopia")
	remote.ListErr = errors.New("repository unreachable")

	if got := New(local, remote).List(context.Background(), "jellyfin"); len(got) != 1 {
		t.Fatalf("List = %v, want the local archive to survive a broken engine", names(got))
	}
}

// Deleting the local archive must leave the offsite snapshot alone. This is the
// safety property of the split: the offsite copy is the disaster-recovery copy, and a
// delete that spanned engines would destroy it while appearing to free disk space.
func TestDeleteTouchesOnlyTheNamedEngine(t *testing.T) {
	local := backuptest.NewLocalLike(apps.EngineLocal)
	remote := backuptest.NewRemote("kopia")
	local.Seed("jellyfin", newer)
	remote.Seed("jellyfin", newer)

	s := New(local, remote)
	if err := s.Delete(context.Background(), apps.EngineLocal, "jellyfin", newer); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	got := s.List(context.Background(), "jellyfin")
	if len(got) != 1 || got[0].Engine != "kopia" {
		t.Fatalf("after deleting the local copy, List = %v, want the kopia row alone", got)
	}
	if strings.Contains(strings.Join(remote.Calls, " "), "delete:") {
		t.Errorf("the offsite engine was asked to delete: calls = %v", remote.Calls)
	}
	if !strings.Contains(strings.Join(local.Calls, " "), "delete:jellyfin/"+newer) {
		t.Errorf("the local engine was not asked to delete: calls = %v", local.Calls)
	}
}

// An engine that does not hold the backup is an error, not a silent success — a
// delete that reported "ok" while the row stayed put would read as a broken page.
func TestDeleteFromAnEngineThatDoesNotHoldItFails(t *testing.T) {
	local := backuptest.NewLocalLike(apps.EngineLocal)
	remote := backuptest.NewRemote("kopia")
	local.Seed("jellyfin", newer)

	s := New(local, remote)
	if err := s.Delete(context.Background(), "kopia", "jellyfin", newer); err == nil {
		t.Fatal("Delete from an engine without the backup succeeded")
	}
	if got := s.List(context.Background(), "jellyfin"); len(got) != 1 {
		t.Errorf("the local copy was disturbed: %v", names(got))
	}
	_ = remote
}

func TestDeleteUnknownBackupIsAnError(t *testing.T) {
	s := New(backuptest.NewLocalLike(apps.EngineLocal))
	if err := s.Delete(context.Background(), apps.EngineLocal, "jellyfin", newer); err == nil {
		t.Fatal("Delete of a backup no engine holds should fail")
	}
}

// Writing somewhere other than where the user asked is how someone ends up
// believing their data is offsite when it is not, so an unknown engine must be a
// refusal rather than a fallback.
func TestSetWritersRefusesUnknownEngine(t *testing.T) {
	s := New(backuptest.NewLocalLike(apps.EngineLocal))
	if err := s.SetWriters([]string{"kopia"}); err == nil {
		t.Fatal("SetWriters accepted an unregistered engine")
	}
	if got := writerID(s); got != apps.EngineLocal {
		t.Fatalf("writer = %q after a refused SetWriters, want it unchanged (%q)", got, apps.EngineLocal)
	}
}

// The first engine registered is the write target, which makes the always-present
// local engine the default without anyone having to configure it.
func TestFirstRegisteredEngineIsTheDefaultWriter(t *testing.T) {
	s := New(backuptest.NewLocalLike(apps.EngineLocal), backuptest.NewRemote("kopia"))
	if got := writerID(s); got != apps.EngineLocal {
		t.Fatalf("default Writer = %q, want %q", got, apps.EngineLocal)
	}
}

// Re-registering a reconfigured engine must not move it, or the picker reorders
// itself under the user for no visible reason.
func TestReRegisterKeepsPosition(t *testing.T) {
	s := New(backuptest.NewLocalLike(apps.EngineLocal), backuptest.NewRemote("kopia"))
	s.Register(backuptest.NewRemote("kopia"))
	if got := s.IDs(); len(got) != 2 || got[0] != apps.EngineLocal || got[1] != "kopia" {
		t.Fatalf("IDs = %v, want [local kopia]", got)
	}
}

// The global page has to work on a box where nothing is installed and nothing is on
// the data disk. That is the rebuilt-box case — a fresh machine with the repository
// reconnected — and it is the one the page matters most in, because the repository is
// the only thing left that knows the app existed.
func TestListAllSeesAppsThatOnlyExistRemotely(t *testing.T) {
	local := backuptest.NewLocalLike(apps.EngineLocal)
	remote := backuptest.NewRemote("kopia")
	remote.Seed("jellyfin", older)
	remote.Seed("nextcloud", newer)

	// appsDir is a directory with nothing in it: no app is installed.
	got := New(local, remote).ListAll(context.Background(), t.TempDir(), installedIn(t.TempDir()))

	if len(got) != 2 {
		t.Fatalf("ListAll returned %d groups (%+v); want jellyfin and nextcloud", len(got), got)
	}
	for _, g := range got {
		if !g.Orphan {
			t.Errorf("%s: Orphan = false; nothing is installed, so every group is an orphan", g.App)
		}
		if len(g.Backups) != 1 {
			t.Errorf("%s: %d backups; want 1", g.App, len(g.Backups))
		}
	}
}

// An app with archives on the disk *and* snapshots in a repository is one app, and
// the group must carry the union rather than whichever engine answered first.
func TestListAllMergesEnginesIntoOneGroupPerApp(t *testing.T) {
	local := backuptest.NewLocalLike(apps.EngineLocal)
	remote := backuptest.NewRemote("kopia")
	local.Seed("jellyfin", older)
	remote.Seed("jellyfin", newer)

	got := New(local, remote).ListAll(context.Background(), t.TempDir(), installedIn(t.TempDir()))

	if len(got) != 1 {
		t.Fatalf("ListAll returned %d groups; want 1", len(got))
	}
	if g := names(got[0].Backups); len(g) != 2 || g[0] != newer || g[1] != older {
		t.Errorf("backups = %v; want both, newest first", g)
	}
}

// A repository that cannot be reached must degrade the page, not empty it: the
// archives on the local disk are still there and still restorable.
func TestListAllSurvivesABrokenEngine(t *testing.T) {
	local := backuptest.NewLocalLike(apps.EngineLocal)
	remote := backuptest.NewRemote("kopia")
	local.Seed("jellyfin", older)
	remote.ListErr = errors.New("repository unreachable")

	got := New(local, remote).ListAll(context.Background(), t.TempDir(), installedIn(t.TempDir()))

	if len(got) != 1 || got[0].App != "jellyfin" {
		t.Fatalf("ListAll = %+v; want jellyfin from the working engine", got)
	}
}

// Orphan is the flag the page keys its "uninstalled" tag off, so it has to follow the
// app folder rather than the backup's engine.
func TestListAllMarksOnlyMissingAppsAsOrphans(t *testing.T) {
	remote := backuptest.NewRemote("kopia")
	remote.Seed("jellyfin", older)
	remote.Seed("nextcloud", older)

	appsDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(appsDir, "jellyfin"), 0o755); err != nil {
		t.Fatal(err)
	}

	for _, g := range New(remote).ListAll(context.Background(), t.TempDir(), installedIn(appsDir)) {
		want := g.App == "nextcloud"
		if g.Orphan != want {
			t.Errorf("%s: Orphan = %v; want %v", g.App, g.Orphan, want)
		}
	}
}

// A name that is not a name is a malformed request, not a backup that happens to be
// missing — and it must be refused before any engine is handed it, since this is the
// one guard that does not depend on every future engine remembering to check.
func TestLocateAndDeleteRefuseNamesThatAreNotNames(t *testing.T) {
	s := New(backuptest.NewLocalLike(apps.EngineLocal))

	for _, c := range []struct{ app, stamp, want string }{
		{"jellyfin", "notes", "not a backup name"},
		{"../etc", older, "invalid app name"},
		{"jellyfin", "../../etc/passwd", "not a backup name"},
	} {
		if _, _, err := s.Locate(context.Background(), c.app, c.stamp); err == nil ||
			!strings.Contains(err.Error(), c.want) {
			t.Errorf("Locate(%q, %q) = %v; want %q", c.app, c.stamp, err, c.want)
		}
		// The guard has to hold on the engine-targeted path too: that is the one every
		// delete now goes through, so a name that could become a path must be refused
		// before an engine is handed it.
		if err := s.Delete(context.Background(), apps.EngineLocal, c.app, c.stamp); err == nil ||
			!strings.Contains(err.Error(), c.want) {
			t.Errorf("Delete(%q, %q) = %v; want %q", c.app, c.stamp, err, c.want)
		}
	}
}

// seedDir writes a small app-shaped tree, so a measured folder archive has a size
// that is worth asserting on rather than 0.
func seedDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "db"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"docker-compose.yml": "services: {}\n",
		".env":               "PUID=1000\n",
		"db/data.sqlite":     "rows",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// ListAll over the real local engine, on a real directory tree.
//
// The fakes above pin the merge rules; this pins that the thing the page actually
// runs on a box still measures folder archives and still marks an uninstalled app as
// an orphan. It replaces a test that called apps.ListAll directly — that function is
// gone, because a second way to list every backup is a second way to miss the ones a
// remote engine holds.
func TestListAllOverTheRealLocalEngine(t *testing.T) {
	root := t.TempDir()
	cfg := config.Config{DataRoot: root}
	seedDir(t, filepath.Join(cfg.AppsDir(), "jellyfin")) // installed
	seedDir(t, filepath.Join(cfg.BackupsDir(), "jellyfin", newer))
	// sonarr has an archive but no app folder: uninstalled, and reachable only here.
	seedDir(t, filepath.Join(cfg.BackupsDir(), "sonarr", older))

	got := New(apps.NewLocalProvider(cfg)).ListAll(context.Background(), cfg.BackupsDir(), installedIn(cfg.AppsDir()))

	if len(got) != 2 {
		t.Fatalf("ListAll = %+v; want jellyfin and sonarr", got)
	}
	if got[0].App != "jellyfin" || got[0].Orphan {
		t.Errorf("jellyfin = %+v; want Orphan=false", got[0])
	}
	if got[1].App != "sonarr" || !got[1].Orphan {
		t.Errorf("sonarr = %+v; want Orphan=true", got[1])
	}
	// seedDir writes 13 + 10 + 4 bytes, nested one directory deep — so this also pins
	// that the walk recurses. Unmeasured folder archives would leave every size at 0,
	// and a list of "—" cannot answer what is eating the disk.
	const want = 13 + 10 + 4
	if got[0].Total != want || got[0].Backups[0].Size != want {
		t.Errorf("jellyfin measured %d (row %d); want %d",
			got[0].Total, got[0].Backups[0].Size, want)
	}
}

// A remote-only backup has no folder on this disk. Measuring must leave the size the
// engine reported alone rather than walking a path that is not there and calling the
// backup empty.
func TestMeasureLeavesRemoteSizesAlone(t *testing.T) {
	remote := backuptest.NewRemote("kopia")
	remote.Seed("jellyfin", older)

	got := New(remote).ListAll(context.Background(), t.TempDir(), installedIn(t.TempDir()))
	if len(got) != 1 || len(got[0].Backups) != 1 {
		t.Fatalf("ListAll = %+v; want one remote backup", got)
	}
	if got[0].Backups[0].Tier != apps.TierRemote {
		t.Errorf("tier = %q; want %q", got[0].Backups[0].Tier, apps.TierRemote)
	}
}

// The global page must cost one call per engine, not one per app. For a remote engine
// each call is a subprocess against the repository, so a per-app shape would turn
// opening the page on a box with twenty apps into twenty of them.
func TestListAllAsksEachEngineOnce(t *testing.T) {
	remote := backuptest.NewRemote("kopia")
	for _, app := range []string{"jellyfin", "nextcloud", "sonarr", "radarr"} {
		remote.Seed(app, older)
	}

	got := New(remote).ListAll(context.Background(), t.TempDir(), installedIn(t.TempDir()))

	if len(got) != 4 {
		t.Fatalf("ListAll returned %d groups; want 4", len(got))
	}
	if remote.ListAllCalls != 1 {
		t.Errorf("engine was asked %d times for %d apps; want exactly 1",
			remote.ListAllCalls, len(got))
	}
}

// Listing an app name that no app can have must not reach an engine: for a remote one
// the name becomes a subprocess argument, and for the local one a path.
func TestListRefusesAnAppNameThatIsNotOne(t *testing.T) {
	remote := backuptest.NewRemote("kopia")
	remote.Seed("jellyfin", older)
	s := New(remote)

	for _, bad := range []string{"../etc", ".backups", "a/b", ""} {
		if got := s.List(context.Background(), bad); got != nil {
			t.Errorf("List(%q) = %+v; want nothing", bad, got)
		}
	}
}

// The store grid renders an Install button per catalog row, and each click used to
// ask every engine about that one app. For a remote engine each of those is a
// subprocess against the repository, so the picker's cost scaled with how many apps
// the user clicked. One bulk query per engine answers the whole catalog.
func TestTheInstallPickerAsksEachEngineOnceForTheWholeCatalog(t *testing.T) {
	local := backuptest.NewLocalLike(apps.EngineLocal)
	remote := backuptest.NewRemote("kopia")
	local.Seed("jellyfin", older)
	remote.Seed("nextcloud", newer)
	s := New(local, remote)

	for _, app := range []string{"jellyfin", "nextcloud", "immich", "jellyfin"} {
		s.ListForInstall(context.Background(), app)
	}

	for _, f := range []*backuptest.Fake{local, remote} {
		if f.ListAllCalls != 1 {
			t.Errorf("%s was listed in bulk %d times for four clicks, want 1", f.ID(), f.ListAllCalls)
		}
		if f.ListCalls != 0 {
			t.Errorf("%s got %d per-app listings, want none — the picker reads the catalog in bulk", f.ID(), f.ListCalls)
		}
	}
}

// The picker offers a group per engine because restoring is an operation on one
// engine's copy: a stamp held by two engines is two rows, and the one clicked
// decides which is fetched. Grouping is what the click path needs to stay correct,
// so caching must not flatten it.
func TestTheInstallPickerGroupsByEngine(t *testing.T) {
	local := backuptest.NewLocalLike(apps.EngineLocal)
	remote := backuptest.NewRemote("kopia")
	local.Seed("jellyfin", older)
	remote.Seed("jellyfin", older, newer)
	s := New(local, remote)

	got := s.ListForInstall(context.Background(), "jellyfin")
	if len(got) != 2 {
		t.Fatalf("ListForInstall returned %d groups, want one per engine holding something", len(got))
	}
	if n := names(got[apps.EngineLocal]); len(n) != 1 || n[0] != older {
		t.Errorf("local group = %v, want [%s]", n, older)
	}
	// Newest first inside a group, like every other backup listing.
	if n := names(got["kopia"]); len(n) != 2 || n[0] != newer || n[1] != older {
		t.Errorf("kopia group = %v, want newest-first [%s %s]", n, newer, older)
	}
	// An engine holding nothing for this app contributes no group at all, so the
	// picker shows no empty heading for it.
	if _, ok := s.ListForInstall(context.Background(), "immich")[apps.EngineLocal]; ok {
		t.Error("an engine with nothing for the app still produced a group")
	}
}

// The name arrives from a URL and is matched against keys a repository supplied, so
// it is guarded here as it is in ListIn — and a name no app can have reaches no
// engine at all.
func TestTheInstallPickerRejectsAnImpossibleAppName(t *testing.T) {
	local := backuptest.NewLocalLike(apps.EngineLocal)
	s := New(local)
	if got := s.ListForInstall(context.Background(), "../etc"); got != nil {
		t.Fatalf("ListForInstall(%q) = %v, want nothing", "../etc", got)
	}
	if local.ListAllCalls != 0 {
		t.Errorf("an impossible name still reached the engine %d times", local.ListAllCalls)
	}
}

// A broken engine must not empty the picker. Offering what it offered a moment ago
// is better than offering nothing and letting the install land on a clean slate —
// which is the one outcome here that loses data the user still had.
func TestAFailingEngineKeepsThePickersLastListing(t *testing.T) {
	remote := backuptest.NewRemote("kopia")
	remote.Seed("jellyfin", newer)
	s := New(remote)

	if n := names(s.ListForInstall(context.Background(), "jellyfin")["kopia"]); len(n) != 1 {
		t.Fatalf("first listing = %v, want [%s]", n, newer)
	}

	remote.ListErr = errors.New("repository unreachable")
	expireListings(s)

	if n := names(s.ListForInstall(context.Background(), "jellyfin")["kopia"]); len(n) != 1 || n[0] != newer {
		t.Fatalf("listing after the engine broke = %v, want the last good one [%s]", n, newer)
	}
}

// The cached listing is handed to every later reader, so a caller that sorts or
// otherwise reorders what it was given must not reorder the cache with it.
func TestThePickerDoesNotHandOutTheCachedSlice(t *testing.T) {
	remote := backuptest.NewRemote("kopia")
	remote.Seed("jellyfin", older, newer)
	s := New(remote)

	got := s.ListForInstall(context.Background(), "jellyfin")["kopia"]
	for i := range got {
		got[i] = apps.Backup{Name: "scribbled"}
	}

	if n := names(s.ListForInstall(context.Background(), "jellyfin")["kopia"]); len(n) != 2 || n[0] != newer {
		t.Fatalf("second listing = %v, want [%s %s] — the first reader corrupted the cache", n, newer, older)
	}
}

// expireListings ages every cached listing out of listingTTL, standing in for the
// passage of time.
func expireListings(s *Set) {
	for _, id := range s.IDs() {
		l := s.listingFor(id)
		l.mu.Lock()
		l.at = time.Time{}
		l.mu.Unlock()
	}
}

// writerID is the first engine the schedule writes to, for a test that set up one.
func writerID(s *Set) string {
	w := s.Writers()
	if len(w) == 0 {
		return ""
	}
	return w[0].ID()
}

// Deleting everything an uninstalled app left in one engine takes every one of its
// backups there — and nothing from the other engine, which may be the only copy left.
func TestDeleteAllOfClearsOneAppInOneEngine(t *testing.T) {
	local := backuptest.NewLocalLike(apps.EngineLocal)
	remote := backuptest.NewRemote("kopia")
	local.Seed("jellyfin", older)
	local.Seed("jellyfin", newer)
	local.Seed("nextcloud", older)
	remote.Seed("jellyfin", newer)

	s := New(local, remote)
	res, err := s.DeleteAllOf(context.Background(), apps.EngineLocal, "jellyfin", BulkDelete{Installed: installedIn(t.TempDir())})
	if err != nil {
		t.Fatalf("DeleteAllOf: %v", err)
	}
	if res.Deleted != 2 || res.Failed != 0 {
		t.Errorf("result = %+v; want 2 deleted, none failed", res)
	}
	if got := s.ListIn(context.Background(), apps.EngineLocal, "jellyfin"); len(got) != 0 {
		t.Errorf("local still holds %v", names(got))
	}
	if got := s.ListIn(context.Background(), apps.EngineLocal, "nextcloud"); len(got) != 1 {
		t.Errorf("another app's backup was touched: %v", names(got))
	}
	if got := s.ListIn(context.Background(), "kopia", "jellyfin"); len(got) != 1 {
		t.Errorf("the offsite copy was touched: %v", names(got))
	}
}

// An installed app is refused: its backups include the one taken before its last
// update, and those go one row at a time.
func TestDeleteAllOfRefusesAnInstalledApp(t *testing.T) {
	local := backuptest.NewLocalLike(apps.EngineLocal)
	local.Seed("jellyfin", older)
	appsDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(appsDir, "jellyfin"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := New(local)
	if _, err := s.DeleteAllOf(context.Background(), apps.EngineLocal, "jellyfin", BulkDelete{Installed: installedIn(appsDir)}); !errors.Is(err, ErrInstalled) {
		t.Fatalf("err = %v; want ErrInstalled", err)
	}
	if _, err := s.DeleteAllOf(context.Background(), apps.EngineLocal, "jellyfin", BulkDelete{}); !errors.Is(err, ErrInstalled) {
		t.Fatalf("with no installed check, err = %v; want ErrInstalled", err)
	}
	if got := s.ListIn(context.Background(), apps.EngineLocal, "jellyfin"); len(got) != 1 {
		t.Errorf("backups were deleted: %v", names(got))
	}
}

// A repository that cannot be listed is an error, not "deleted 0".
func TestDeleteAllOfReportsAnUnreadableEngine(t *testing.T) {
	remote := backuptest.NewRemote("kopia")
	remote.Seed("jellyfin", older)
	remote.ListErr = errors.New("repository unreachable")
	if _, err := New(remote).DeleteAllOf(context.Background(), "kopia", "jellyfin", BulkDelete{Installed: installedIn(t.TempDir())}); err == nil {
		t.Fatal("DeleteAllOf over an unreadable engine succeeded")
	}
}

// A backup that will not go is counted and named, and the rest still go.
func TestDeleteAllOfCountsFailures(t *testing.T) {
	remote := backuptest.NewRemote("kopia")
	remote.Seed("jellyfin", older)
	remote.Seed("jellyfin", newer)
	remote.DeleteErr = errors.New("locked")
	res, err := New(remote).DeleteAllOf(context.Background(), "kopia", "jellyfin", BulkDelete{Installed: installedIn(t.TempDir())})
	if err != nil {
		t.Fatalf("DeleteAllOf: %v", err)
	}
	if res.Failed != 2 || res.Deleted != 0 || !strings.Contains(res.Error, "locked") {
		t.Errorf("result = %+v; want 2 failed with the engine's reason", res)
	}
}

// The page-wide "delete all uninstalled" leaves installed apps and skipped apps alone.
func TestDeleteUninstalledSparesInstalledAndSkipped(t *testing.T) {
	local := backuptest.NewLocalLike(apps.EngineLocal)
	local.Seed("jellyfin", older)  // installed
	local.Seed("nextcloud", older) // uninstalled
	local.Seed("nextcloud", newer)
	local.Seed("immich", older) // uninstalled, but being restored
	appsDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(appsDir, "jellyfin"), 0o755); err != nil {
		t.Fatal(err)
	}

	s := New(local)
	var seen []BulkProgress
	got, err := s.DeleteUninstalled(context.Background(), apps.EngineLocal, BulkDelete{
		Installed: installedIn(appsDir),
		Skip:      func(app string) bool { return app == "immich" },
		Progress:  func(p BulkProgress) { seen = append(seen, p) },
	})
	if err != nil {
		t.Fatalf("DeleteUninstalled: %v", err)
	}
	if len(got) != 1 || got[0].App != "nextcloud" || got[0].Deleted != 2 {
		t.Fatalf("results = %+v; want nextcloud alone, 2 deleted", got)
	}
	// Counted up front, then one report per backup: what the page's counter shows.
	want := []BulkProgress{{Total: 2}, {Total: 2, Deleted: 1}, {Total: 2, Deleted: 2}}
	if !slices.Equal(seen, want) {
		t.Errorf("progress = %+v; want %+v", seen, want)
	}
	for _, app := range []string{"jellyfin", "immich"} {
		if l := s.ListIn(context.Background(), apps.EngineLocal, app); len(l) != 1 {
			t.Errorf("%s was touched: %v", app, names(l))
		}
	}
}

// installedIn is the installed test these fixtures need: an app has a folder. The real
// one is apps.NewInstalledCheck, tested there.
func installedIn(dir string) func(app string) bool {
	return func(app string) bool {
		_, err := os.Stat(filepath.Join(dir, app))
		return err == nil
	}
}

// A long delete outlives the moment it was asked for. An app that comes back, or that a
// restore starts on, while its backups are going keeps the ones that are left.
func TestDeleteUninstalledStopsWhenTheAppComesBack(t *testing.T) {
	for _, how := range []string{"installed", "restoring"} {
		t.Run(how, func(t *testing.T) {
			remote := backuptest.NewRemote("kopia")
			remote.Seed("jellyfin", older)
			remote.Seed("jellyfin", newer)
			back := false
			o := BulkDelete{
				Installed: func(string) bool { return back && how == "installed" },
				Skip:      func(string) bool { return back && how == "restoring" },
				Progress:  func(p BulkProgress) { back = p.Deleted == 1 },
			}
			s := New(remote)
			got, err := s.DeleteUninstalled(context.Background(), "kopia", o)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].Deleted != 1 || got[0].Failed != 0 {
				t.Errorf("results = %+v; want one deleted, then a stop", got)
			}
			if l := s.ListIn(context.Background(), "kopia", "jellyfin"); len(l) != 1 {
				t.Errorf("left %v; want one backup", names(l))
			}
		})
	}
}
