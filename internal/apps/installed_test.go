package apps

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/yundera/maison/internal/dockerx"
)

func TestInstalledCheck(t *testing.T) {
	dir := t.TempDir()
	for _, app := range []string{"jellyfin", "leftover", "byproject", "bymount", "byworkdir", "left"} {
		if err := os.MkdirAll(filepath.Join(dir, app), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "jellyfin", "docker-compose.yml"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	reads := 0
	check := NewInstalledCheck(dir, "/host/AppData", func() ([]dockerx.Container, error) {
		reads++
		return []dockerx.Container{
			{Project: "byproject", State: "exited"},
			{Name: "plain", Mounts: []string{"/host/AppData/bymount/data", "/host"}},
			{Project: "other", WorkingDir: "/host/AppData/byworkdir"},
			// Shares a prefix with "left" and is not inside it.
			{Name: "near", Mounts: []string{"/host/AppData/left-behind"}},
		}, nil
	})
	for app, want := range map[string]bool{
		"jellyfin": true, "byproject": true, "bymount": true, "byworkdir": true,
		"leftover": false, "left": false, "gone": false,
	} {
		if got := check(app); got != want {
			t.Errorf("%s: installed = %v; want %v", app, got, want)
		}
	}
	if reads != 1 {
		t.Errorf("Docker was read %d times; want once", reads)
	}
}

// Without Docker's answer a leftover folder cannot be told from an app in use, and the
// answer permits deleting backups: it counts as installed.
func TestInstalledCheckWithoutDockerKeepsFolders(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "leftover"), 0o755); err != nil {
		t.Fatal(err)
	}
	check := NewInstalledCheck(dir, "/host/AppData", func() ([]dockerx.Container, error) {
		return nil, errors.New("daemon is not answering")
	})
	if !check("leftover") {
		t.Error("a folder was called uninstalled with Docker down")
	}
	if check("gone") {
		t.Error("an app with no folder was called installed")
	}
}
