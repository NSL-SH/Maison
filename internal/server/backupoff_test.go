package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/yundera/maison/internal/audit"
	"github.com/yundera/maison/internal/config"
	"github.com/yundera/maison/internal/incident"
)

// offServer is a box with two destinations, local and an approved kopia.
func offServer(t *testing.T) *Server {
	t.Helper()
	cfg := config.Config{DataRoot: t.TempDir()}
	declareEngine(t, cfg, "kopia", "ghcr.io/yundera/maison-kopia-engine:1.6.0")
	return approvalServer(t, cfg)
}

var alice = audit.Who{Source: audit.SourceHTTP, Route: "PUT /api/backup/config", Verified: true, User: "alice", RemoteAddr: "172.19.0.16"}

func saveEngines(t *testing.T, s *Server, who audit.Who, engines string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/backup/config",
		strings.NewReader(`{"hour":3,"minute":30,"engines":`+engines+`}`))
	req = req.WithContext(audit.With(req.Context(), who))
	rec := httptest.NewRecorder()
	s.handlePutBackupConfig(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body)
	}
}

func openIncident(s *Server, id string) (incident.Incident, bool) {
	for _, inc := range s.incidents.Snapshot().Open {
		if inc.ID == id {
			return inc, true
		}
	}
	return incident.Incident{}, false
}

// The chris.nsl.sh case: a save that leaves nothing receiving backups is reported at
// once, critical, naming who made it — and closes when a destination is back.
func TestSwitchingEveryDestinationOffRaisesBackupOff(t *testing.T) {
	s := offServer(t)
	saveEngines(t, s, alice, `{"kopia":{"enabled":true},"local":{"enabled":true}}`)
	if w := writerIDs(s.engines); len(w) != 2 {
		t.Fatalf("writers = %v, want both", w)
	}

	saveEngines(t, s, alice, `{"kopia":{"enabled":false},"local":{"enabled":false}}`)
	inc, ok := openIncident(s, idBackupOff)
	if !ok {
		t.Fatalf("no backup.off; open: %+v", s.incidents.Snapshot().Open)
	}
	if inc.Kind != incident.KindBackupOff || inc.Severity != incident.Critical {
		t.Errorf("incident = %+v", inc.Report)
	}
	for _, want := range []string{"alice", "kopia, local", "PUT /api/backup/config", "172.19.0.16"} {
		if !strings.Contains(inc.Detail, want) {
			t.Errorf("detail lacks %q:\n%s", want, inc.Detail)
		}
	}
	if inc.Args["by"] != "alice" {
		t.Errorf("args = %v", inc.Args)
	}
	// Not also a per-destination warning for each: one incident says it.
	if _, ok := openIncident(s, destinationOffID("kopia")); ok {
		t.Error("backup.off came with per-destination warnings too")
	}

	saveEngines(t, s, alice, `{"kopia":{"enabled":true},"local":{"enabled":false}}`)
	if _, ok := openIncident(s, idBackupOff); ok {
		t.Error("backup.off still open with kopia receiving again")
	}
}

// One destination of two: a warning naming it and the one still receiving, closed by
// the detector after a day, or by the destination coming back.
func TestSwitchingOneDestinationOffIsAWarningForADay(t *testing.T) {
	s := offServer(t)
	saveEngines(t, s, alice, `{"kopia":{"enabled":true},"local":{"enabled":true}}`)
	saveEngines(t, s, alice, `{"kopia":{"enabled":false},"local":{"enabled":true}}`)

	inc, ok := openIncident(s, destinationOffID("kopia"))
	if !ok {
		t.Fatalf("no destination-off for kopia; open: %+v", s.incidents.Snapshot().Open)
	}
	if inc.Severity != incident.Warning || !strings.Contains(inc.Detail, "Backups still go to local") {
		t.Errorf("incident = %+v", inc.Report)
	}
	if _, ok := openIncident(s, idBackupOff); ok {
		t.Error("backup.off raised while local still receives")
	}

	s.checkBackupOff(time.Now())
	if _, ok := openIncident(s, destinationOffID("kopia")); !ok {
		t.Error("closed before its day was up")
	}
	s.checkBackupOff(time.Now().Add(25 * time.Hour))
	if _, ok := openIncident(s, destinationOffID("kopia")); ok {
		t.Error("still open after a day")
	}

	// Back on before the day is up closes it straight away.
	saveEngines(t, s, alice, `{"kopia":{"enabled":false},"local":{"enabled":true}}`)
	saveEngines(t, s, alice, `{"kopia":{"enabled":true},"local":{"enabled":true}}`)
	saveEngines(t, s, alice, `{"kopia":{"enabled":false},"local":{"enabled":true}}`)
	saveEngines(t, s, alice, `{"kopia":{"enabled":true},"local":{"enabled":true}}`)
	if _, ok := openIncident(s, destinationOffID("kopia")); ok {
		t.Error("open with kopia receiving again")
	}
}

// A save that changes nothing about where backups go raises nothing.
func TestASaveThatStopsNothingRaisesNothing(t *testing.T) {
	s := offServer(t)
	// The first save takes a fresh box off its implicit fallback (local receiving) and
	// does stop local: that warning is right, and not what this test is about.
	saveEngines(t, s, alice, `{"kopia":{"enabled":true},"local":{"enabled":false}}`)
	if _, ok := openIncident(s, destinationOffID("local")); !ok {
		t.Error("leaving the fallback stopped local without a word")
	}
	before := s.incidents.Snapshot().Open
	saveEngines(t, s, alice, `{"kopia":{"enabled":true},"local":{"enabled":false}}`)
	after := s.incidents.Snapshot().Open
	if len(after) != len(before) {
		t.Errorf("open incidents %d → %d: %+v", len(before), len(after), after)
	}
	for i := range after {
		if after[i].Count != before[i].Count {
			t.Errorf("%s re-asserted by a save that stopped nothing", after[i].ID)
		}
	}
}

// Withdrawing the approval of the only destination is a switch-off too.
func TestRevokingTheOnlyDestinationRaisesBackupOff(t *testing.T) {
	s := offServer(t)
	saveEngines(t, s, alice, `{"kopia":{"enabled":true},"local":{"enabled":false}}`)
	if w := writerIDs(s.engines); len(w) != 1 || w[0] != "kopia" {
		t.Fatalf("writers = %v, want [kopia]", w)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/backup/engines/kopia/revoke", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "kopia")
	who := alice
	who.Route = "POST /api/backup/engines/kopia/revoke"
	req = req.WithContext(audit.With(context.WithValue(req.Context(), chi.RouteCtxKey, rctx), who))
	rec := httptest.NewRecorder()
	s.handleRevokeEngine(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s", rec.Code, rec.Body)
	}
	inc, ok := openIncident(s, idBackupOff)
	if !ok || !strings.Contains(inc.Detail, "revoke") {
		t.Errorf("backup.off = %+v, %v", inc.Report, ok)
	}
}
