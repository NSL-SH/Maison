package apps

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeSized(t *testing.T, path string, n int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, n), 0o644); err != nil {
		t.Fatal(err)
	}
}

func backdate(t *testing.T, dir string, ago time.Duration) {
	t.Helper()
	at := time.Now().Add(-ago)
	if err := os.Chtimes(dir, at, at); err != nil {
		t.Fatal(err)
	}
}

// A folder archive that has settled is walked once; the page asks again for free.
func TestASettledArchiveIsWalkedOnce(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "jellyfin", "2026-12-01_030000")
	writeSized(t, filepath.Join(dir, "data", "a.bin"), 100)
	backdate(t, dir, time.Hour)

	if got := archiveSize(dir); got != 100 {
		t.Fatalf("first measure = %d, want 100", got)
	}
	// Deep in the tree, where the folder's own time does not move: only a remembered
	// size still says 100.
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	writeSized(t, filepath.Join(dir, "data", "b.bin"), 50)
	if err := os.Chtimes(dir, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	if got := archiveSize(dir); got != 100 {
		t.Errorf("second measure = %d, want the remembered 100", got)
	}
	// A writer that wrote under the final name says so, and the next measure walks.
	ForgetArchiveSize(dir)
	if got := archiveSize(dir); got != 150 {
		t.Errorf("after ForgetArchiveSize = %d, want 150", got)
	}
}

// A folder modified a moment ago may still be being written: walked every time.
func TestAFreshArchiveIsNotRemembered(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "jellyfin", "2026-12-01_030000")
	writeSized(t, filepath.Join(dir, "data", "a.bin"), 100)
	if got := archiveSize(dir); got != 100 {
		t.Fatalf("first measure = %d", got)
	}
	writeSized(t, filepath.Join(dir, "data", "b.bin"), 50)
	if got := archiveSize(dir); got != 150 {
		t.Errorf("second measure = %d, want 150 — a fresh folder's size was kept", got)
	}
}

// A folder whose own time moved is walked again.
func TestAChangedArchiveIsWalkedAgain(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "jellyfin", "2026-12-01_030000")
	writeSized(t, filepath.Join(dir, "a.bin"), 100)
	backdate(t, dir, time.Hour)
	archiveSize(dir)
	writeSized(t, filepath.Join(dir, "b.bin"), 50)
	backdate(t, dir, 30*time.Minute)
	if got := archiveSize(dir); got != 150 {
		t.Errorf("measure = %d, want 150", got)
	}
}
