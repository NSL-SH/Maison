package apps

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yundera/maison/internal/config"
)

// A restart is a stop then a start, and the start refuses an app whose restore was
// cut short. The restart must refuse before stopping it, or it would leave down an
// app the owner only meant to bounce. With no Docker client, reaching the stop
// would panic: this passing also shows nothing was stopped.
func TestRestartRefusesInterruptedRestoreBeforeStopping(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir()}
	r := New(cfg, nil)
	dir := filepath.Join(cfg.AppsDir(), "psitransfer")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte("services:\n  app:\n    image: example/app:1.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.markRestoring("psitransfer", "test"); err != nil {
		t.Fatal(err)
	}
	err := r.Restart(context.Background(), "psitransfer")
	if err == nil || !strings.Contains(err.Error(), "interrupted restore") {
		t.Fatalf("Restart = %v, want the interrupted-restore refusal", err)
	}
	if r.busy["psitransfer"] != 0 {
		t.Errorf("tile left busy: %d", r.busy["psitransfer"])
	}
}

// An app that cannot be stopped cannot be restarted: one rule, refused with
// ErrNotStoppable before anything reaches Docker.
func TestRestartRefusedWhenNotStoppable(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir()}
	r := New(cfg, nil)
	dir := filepath.Join(cfg.AppsDir(), "maison")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	compose := "services:\n  app:\n    image: example/app:1.0\nx-compose-app:\n  lifecycle:\n    stoppable: false\n"
	if err := os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.Restart(context.Background(), "maison"); !errors.Is(err, ErrNotStoppable) {
		t.Fatalf("Restart = %v, want ErrNotStoppable", err)
	}
	if r.busy["maison"] != 0 {
		t.Errorf("tile left busy: %d", r.busy["maison"])
	}
}
