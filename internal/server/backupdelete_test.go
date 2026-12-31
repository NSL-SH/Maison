package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/yundera/maison/internal/apps"
	"github.com/yundera/maison/internal/backup"
	"github.com/yundera/maison/internal/backup/backuptest"
	"github.com/yundera/maison/internal/config"
)

// slowEngine holds every delete until released, like a repository taking its time.
type slowEngine struct {
	*backuptest.Fake
	release chan struct{}
}

func (e slowEngine) Delete(ctx context.Context, app, stamp string) error {
	select {
	case <-e.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return e.Fake.Delete(ctx, app, stamp)
}

func bulkDeleteServer(t *testing.T, p apps.Provider) (*Server, http.Handler) {
	t.Helper()
	s := &Server{cfg: config.Config{DataRoot: t.TempDir()}, engines: backup.New(p)}
	r := chi.NewRouter()
	r.Delete("/backups/{app}", s.handleDeleteAppBackups)
	r.Delete("/backups", s.handleDeleteUninstalledBackups)
	return s, r
}

func waitBulkDelete(t *testing.T, s *Server) bulkDeleteRun {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if run := s.bulkDelete.get(); run.Status != "running" {
			return run
		}
	}
	t.Fatal("the bulk delete never finished")
	return bulkDeleteRun{}
}

// The request answers at once and its end changes nothing: the gateway in front of
// Maison cuts one that waits, and the owner may close the tab.
func TestBulkDeleteOutlivesItsRequest(t *testing.T) {
	fake := backuptest.NewRemote("kopia")
	fake.Seed("jellyfin", "2026-01-01_120000")
	fake.Seed("jellyfin", "2026-02-02_120000")
	fake.Seed("nextcloud", "2026-01-01_120000")
	e := slowEngine{fake, make(chan struct{})}
	s, h := bulkDeleteServer(t, e)

	ctx, cancel := context.WithCancel(context.Background())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/backups?engine=kopia&uninstalled=true", nil).WithContext(ctx))
	cancel()
	if rec.Code != http.StatusAccepted {
		t.Fatalf("DELETE = %d %s; want 202", rec.Code, rec.Body.String())
	}

	// One at a time, and no restore of what is being deleted meanwhile.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/backups/jellyfin?engine=kopia", nil))
	if rec.Code != http.StatusConflict {
		t.Errorf("second DELETE = %d; want 409", rec.Code)
	}
	bg := context.Background()
	if !s.bulkDeleteCovers(bg, "kopia", "jellyfin") || !s.bulkDeleteCovers(bg, "", "jellyfin") {
		t.Error("a restore of an app being cleared would be let through")
	}
	if s.bulkDeleteCovers(bg, "local", "jellyfin") {
		t.Error("a restore from another destination would be refused")
	}

	close(e.release)
	run := waitBulkDelete(t, s)
	if run.Status != "done" || run.Total != 3 || run.Deleted != 3 || run.Failed != 0 {
		t.Errorf("run = %+v; want 3 of 3 deleted", run)
	}
	if s.bulkDeleteCovers(bg, "kopia", "jellyfin") {
		t.Error("a finished delete still blocks restores")
	}
}

func TestBulkDeleteRefusesAnInstalledApp(t *testing.T) {
	fake := backuptest.NewRemote("kopia")
	fake.Seed("jellyfin", "2026-01-01_120000")
	s, h := bulkDeleteServer(t, fake)
	if err := os.MkdirAll(filepath.Join(s.cfg.AppsDir(), "jellyfin"), 0o755); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/backups/jellyfin?engine=kopia", nil))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "installed") {
		t.Errorf("DELETE = %d %s; want 409", rec.Code, rec.Body.String())
	}
}

// What went wrong has to reach the page: nobody is waiting on the request any more.
func TestBulkDeleteReportsFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		break_ func(*backuptest.Fake)
		status string
		failed int
	}{
		"a backup will not go": {func(f *backuptest.Fake) { f.DeleteErr = errors.New("locked") }, "done", 1},
		"unreadable engine":    {func(f *backuptest.Fake) { f.ListErr = errors.New("locked") }, "error", 0},
	} {
		t.Run(name, func(t *testing.T) {
			fake := backuptest.NewRemote("kopia")
			fake.Seed("jellyfin", "2026-01-01_120000")
			tc.break_(fake)
			s, h := bulkDeleteServer(t, fake)
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodDelete, "/backups?engine=kopia&uninstalled=true", nil))
			run := waitBulkDelete(t, s)
			if run.Status != tc.status || run.Failed != tc.failed || !strings.Contains(run.Error, "locked") {
				t.Errorf("run = %+v; want %s, %d failed, with the reason", run, tc.status, tc.failed)
			}
		})
	}
}
