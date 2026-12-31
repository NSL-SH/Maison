package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/yundera/maison/internal/apps"
	"github.com/yundera/maison/internal/backup"
	"github.com/yundera/maison/internal/dockerx"
)

// Bulk deletes run in the background (docs/backup.md, "Deleting in bulk"). A repository
// deletes snapshot by snapshot, about ten seconds each, so clearing a few uninstalled
// apps is a quarter of an hour of work: far past what the gate or the gateway in front
// of Maison waits for an answer. Held open, the request was cut and the page reported a
// failure while the delete carried on unseen, then stopped at its own time limit.
//
// So a DELETE answers 202 with the run, and GET /api/backups/deletion follows it.

// bulkDeleteTimeout is a backstop for an engine that has stopped answering, not a
// budget: each delete already has its engine's own timeout.
const bulkDeleteTimeout = 12 * time.Hour

// bulkDeleteRun is the last bulk delete, or the one running. It lives in memory: a
// Maison restarted half-way forgets it, the backups not yet deleted are still listed,
// and asking again takes up where it stopped.
type bulkDeleteRun struct {
	Status string `json:"status"` // idle | running | done | error
	Engine string `json:"engine,omitempty"`
	// App is the app being cleared, empty for every uninstalled app.
	App string `json:"app,omitempty"`
	backup.BulkProgress
	// Error is the first reason a backup would not go, or why nothing could start.
	Error string `json:"error,omitempty"`
}

type bulkDeleteState struct {
	mu  sync.Mutex
	run bulkDeleteRun
}

func (st *bulkDeleteState) get() bulkDeleteRun {
	st.mu.Lock()
	defer st.mu.Unlock()
	r := st.run
	if r.Status == "" {
		r.Status = "idle"
	}
	return r
}

// start claims the one slot there is. Two deletes at once would only wait for each
// other on the repository's lock.
func (st *bulkDeleteState) start(engine, app string) (bulkDeleteRun, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.run.Status == "running" {
		return st.run, false
	}
	st.run = bulkDeleteRun{Status: "running", Engine: engine, App: app}
	return st.run, true
}

func (st *bulkDeleteState) progress(p backup.BulkProgress) {
	st.mu.Lock()
	st.run.BulkProgress = p
	st.mu.Unlock()
}

func (st *bulkDeleteState) finish(results []backup.DeleteResult, err error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.run.Status = "done"
	for _, r := range results {
		if r.Error != "" {
			st.run.Error = r.Error
			break
		}
	}
	if err != nil {
		st.run.Status, st.run.Error = "error", err.Error()
	}
}

// installedCheck is the Backups page's "is this app installed?". Without Docker every
// folder counts as an app: see apps.NewInstalledCheck.
func (s *Server) installedCheck(ctx context.Context) func(app string) bool {
	if s.apps == nil {
		return apps.NewInstalledCheck(s.cfg.AppsDir(), "", func() ([]dockerx.Container, error) {
			return nil, errors.New("docker unavailable")
		})
	}
	return s.apps.InstalledCheck(ctx)
}

// restoreRunning reports whether a backup or restore is in flight for app. A restore
// of an uninstalled app has no folder until it lands, so it looks uninstalled the
// whole time it is running — and deleting the archive it is reading is the one thing
// a bulk delete must never do.
func (s *Server) restoreRunning(app string) bool {
	if s.apps == nil {
		return false
	}
	for _, st := range s.apps.Backups() {
		if st.ID == app && st.Phase != apps.PhaseError {
			return true
		}
	}
	return false
}

// bulkDeleteCovers reports whether a running bulk delete may be deleting app's backups
// in engine. A restore is refused then: the backup it names could go while it is read.
// An empty engine — a restore that names none — is any engine.
func (s *Server) bulkDeleteCovers(ctx context.Context, engine, app string) bool {
	run := s.bulkDelete.get()
	if run.Status != "running" || (engine != "" && engine != run.Engine) {
		return false
	}
	if run.App != "" {
		return run.App == app
	}
	return !s.installedCheck(ctx)(app)
}

// refuseRestoreDuringDelete answers 409 and returns true when bulkDeleteCovers.
func (s *Server) refuseRestoreDuringDelete(w http.ResponseWriter, r *http.Request, engine, app string) bool {
	if !s.bulkDeleteCovers(r.Context(), engine, app) {
		return false
	}
	writeJSON(w, http.StatusConflict, map[string]string{"error": "this app's backups are being deleted; try again when that has finished"})
	return true
}

// handleBulkDelete is GET /api/backups/deletion.
func (s *Server) handleBulkDelete(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.bulkDelete.get())
}

// handleDeleteAppBackups removes every backup of one UNINSTALLED app from ONE engine.
//
// The same two rules as handleDeleteBackup, plus a third: the engine is required and
// there is no "everywhere"; the names are validated; and the app must not be installed
// (backup.ErrInstalled), re-checked here rather than trusted from the page.
func (s *Server) handleDeleteAppBackups(w http.ResponseWriter, r *http.Request) {
	app := chi.URLParam(r, "app")
	engine := r.URL.Query().Get("engine")
	if engine == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "engine is required"})
		return
	}
	if !apps.ValidProjectName(app) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid app name: " + app})
		return
	}
	if s.restoreRunning(app) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "a backup or restore of this app is running"})
		return
	}
	if s.installedCheck(r.Context())(app) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": backup.ErrInstalled.Error()})
		return
	}
	s.startBulkDelete(w, engine, app, func(ctx context.Context, o backup.BulkDelete) ([]backup.DeleteResult, error) {
		res, err := s.engines.DeleteAllOf(ctx, engine, app, o)
		return []backup.DeleteResult{res}, err
	})
}

// handleDeleteUninstalledBackups clears every uninstalled app's backups from ONE
// engine. The query must say uninstalled=true: a bare DELETE /api/backups reads as
// "delete every backup", which is not something this server does.
func (s *Server) handleDeleteUninstalledBackups(w http.ResponseWriter, r *http.Request) {
	engine := r.URL.Query().Get("engine")
	if engine == "" || r.URL.Query().Get("uninstalled") != "true" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "engine and uninstalled=true are required"})
		return
	}
	s.startBulkDelete(w, engine, "", func(ctx context.Context, o backup.BulkDelete) ([]backup.DeleteResult, error) {
		return s.engines.DeleteUninstalled(ctx, engine, o)
	})
}

// startBulkDelete runs fn detached from the request and answers 202 with the run.
func (s *Server) startBulkDelete(w http.ResponseWriter, engine, app string, fn func(context.Context, backup.BulkDelete) ([]backup.DeleteResult, error)) {
	if _, ok := s.engines.Get(engine); !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown backup engine: " + engine})
		return
	}
	run, ok := s.bulkDelete.start(engine, app)
	if !ok {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "backups are already being deleted"})
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), bulkDeleteTimeout)
		defer cancel()
		results, err := fn(ctx, backup.BulkDelete{
			Installed: s.installedCheck(ctx),
			Skip:      s.restoreRunning,
			Progress:  s.bulkDelete.progress,
		})
		s.bulkDelete.finish(results, err)

		what := fmt.Sprintf("%d uninstalled app(s)", len(results))
		if app != "" {
			what = "uninstalled app " + app
		}
		end := s.bulkDelete.get()
		log.Printf("backups: deleted %d backup(s) of %s from %s (%d failed)", end.Deleted, what, engine, end.Failed)
		if end.Error != "" {
			log.Printf("backups: bulk delete from %s: %s", engine, end.Error)
		}
	}()
	writeJSON(w, http.StatusAccepted, run)
}
