package server

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/yundera/maison/internal/audit"
	"github.com/yundera/maison/internal/brand"
	"github.com/yundera/maison/internal/config"
	"github.com/yundera/maison/internal/gateauth"
)

// readAudit returns the backup entries a request made, newest first: the startup
// steps (the first boot seeds engine approvals) are audited too, and not the subject here.
func readAudit(t *testing.T, cfg config.Config) []audit.Entry {
	t.Helper()
	all, err := audit.Open(filepath.Join(cfg.StateDir(), "audit.jsonl")).Read("backup", 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []audit.Entry
	for _, e := range all {
		if e.Who.Source != audit.SourceStartup {
			got = append(got, e)
		}
	}
	return got
}

// The first boot's approval seeding is itself on the record, attributed to startup.
func TestStartupWritesAreAttributed(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir()}
	New(cfg, fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}})
	all, err := audit.Open(filepath.Join(cfg.StateDir(), "audit.jsonl")).Read("backup", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].Who.Source != audit.SourceStartup || all[0].Who.Route != "seed engine approvals" {
		t.Errorf("startup entries = %+v", all)
	}
}

func putBackupConfig(t *testing.T, h http.Handler, body string, headers map[string]string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/backup/config", strings.NewReader(body))
	req.Host = "maison-wisera.inojob.com"
	req.RemoteAddr = "172.18.0.9:51234"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body)
	}
}

// The chris.nsl.sh question, answered: a save through the gate records who made it,
// from where, and what it changed.
func TestBackupConfigWriteThroughGateIsAudited(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir(), AssertionSecret: testAssertionKey, AssertionAudience: brand.Slug}
	h := New(cfg, fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}})

	putBackupConfig(t, h, `{"enabled":true,"hour":4,"minute":15}`, map[string]string{
		gateauth.Header: assertion(t, testAssertionKey, brand.Slug),
		"User-Agent":    "test-browser/1",
		"Origin":        "https://maison-wisera.inojob.com",
	})

	got := readAudit(t, cfg)
	if len(got) != 1 {
		t.Fatalf("entries = %d, want 1: %+v", len(got), got)
	}
	e := got[0]
	w := e.Who
	if w.Source != audit.SourceHTTP || w.Route != "PUT /api/backup/config" {
		t.Errorf("source/route = %q %q", w.Source, w.Route)
	}
	if !w.Verified || w.User != "alice" || w.Method != "oidc" {
		t.Errorf("identity = %+v, want verified alice via oidc", w)
	}
	if w.RemoteAddr != "172.18.0.9" || w.UserAgent != "test-browser/1" || w.Origin != "https://maison-wisera.inojob.com" {
		t.Errorf("origin fields = %+v", w)
	}
	fields := map[string]audit.Change{}
	for _, c := range e.Changes {
		fields[c.Field] = c
	}
	if c, ok := fields["enabled"]; !ok || c.Before != false || c.After != true {
		t.Errorf("enabled change = %+v (all: %+v)", c, e.Changes)
	}
	if _, ok := fields["hour"]; !ok {
		t.Errorf("hour change missing: %+v", e.Changes)
	}

	// The same document again changes nothing and adds nothing.
	putBackupConfig(t, h, `{"enabled":true,"hour":4,"minute":15}`, map[string]string{
		gateauth.Header: assertion(t, testAssertionKey, brand.Slug),
	})
	if n := len(readAudit(t, cfg)); n != 1 {
		t.Errorf("a no-op save was recorded: %d entries", n)
	}
}

// Without the gate's key nothing is verified, and a forward-auth header is kept as
// what it is: a claim.
func TestBackupConfigWriteWithoutGateRecordsAClaim(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir()}
	h := New(cfg, fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}})

	putBackupConfig(t, h, `{"enabled":true,"hour":4,"minute":15}`, map[string]string{"Remote-User": "admin"})
	got := readAudit(t, cfg)
	if len(got) != 1 {
		t.Fatalf("entries = %d, want 1", len(got))
	}
	if w := got[0].Who; w.Verified || w.User != "" || w.ClaimedUser != "admin" {
		t.Errorf("who = %+v, want an unverified claim of admin", w)
	}
	if d := got[0].Who.Describe(); !strings.Contains(d, "unverified claim admin") {
		t.Errorf("Describe() = %q", d)
	}
}

// The maison CLI's approval goes through the admin socket and is attributed to it.
func TestAdminApprovalIsAudited(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir()}
	s := approvalServer(t, cfg)
	s.audit = audit.Open(filepath.Join(cfg.StateDir(), "audit.jsonl"))
	s.backupConf.OnWrite(s.auditBackupWrite)
	declareEngine(t, cfg, "kopia", "ghcr.io/yundera/maison-kopia-engine:1.3.0")
	s.rescanEngines()

	rec := httptest.NewRecorder()
	s.adminRouter().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/backup/engines/kopia/approve", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}
	got := readAudit(t, cfg)
	if len(got) != 1 {
		t.Fatalf("entries = %d, want 1: %+v", len(got), got)
	}
	w := got[0].Who
	if w.Source != audit.SourceAdmin || w.Route != "POST /backup/engines/kopia/approve" {
		t.Errorf("who = %+v", w)
	}
	// The engine had no entry before: one change carrying the new entry, approval in it.
	if c := got[0].Changes; len(c) != 1 || !strings.HasPrefix(c[0].Field, "engines") ||
		!strings.Contains(audit.Summary(c), "ghcr.io/yundera/maison-kopia-engine") {
		t.Errorf("changes = %+v", c)
	}
}

// What holyhorse showed on the first live try: unticking "Use this destination" sends
// enabled:false for an engine whose enabled was unset. That is the change the trail is
// for, and it must be recorded.
func TestSwitchingADestinationOffIsAudited(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir(), AssertionSecret: testAssertionKey, AssertionAudience: brand.Slug}
	h := New(cfg, fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}})
	gate := map[string]string{gateauth.Header: assertion(t, testAssertionKey, brand.Slug)}

	putBackupConfig(t, h, `{"hour":3,"minute":30,"engines":{"kopia":{}}}`, gate)
	putBackupConfig(t, h, `{"hour":3,"minute":30,"engines":{"kopia":{"enabled":false},"local":{"enabled":false}}}`, gate)

	got := readAudit(t, cfg)
	if len(got) == 0 {
		t.Fatal("switching destinations off left no audit entry")
	}
	s := audit.Summary(got[0].Changes)
	if !strings.Contains(s, "engines.kopia.enabled ∅→false") || !strings.Contains(s, `engines.local ∅→{"enabled":false`) {
		t.Errorf("newest entry = %s", s)
	}
	if !got[0].Who.Verified || got[0].Who.User != "alice" {
		t.Errorf("who = %+v", got[0].Who)
	}
}
