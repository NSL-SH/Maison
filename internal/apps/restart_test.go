package apps

import (
	"context"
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
