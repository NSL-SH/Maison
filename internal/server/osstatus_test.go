package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/yundera/maison/internal/config"
)

func TestReadOSStatus(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	fresh := now.Add(-9 * time.Hour).Format(time.RFC3339)
	old := now.Add(-37 * time.Hour).Format(time.RFC3339)

	for _, c := range []struct {
		name, body string // body "" = no file
		want       osStatus
	}{
		{"no file", "", osStatus{State: "unknown"}},
		{"not json", "nope", osStatus{State: "unknown"}},
		{"ok", `{"state":"ok","checked_at":"` + fresh + `"}`, osStatus{"ok", fresh}},
		{"several reasons", `{"state":"new-major, patch-lag","checked_at":"` + fresh + `"}`, osStatus{"new-major,patch-lag", fresh}},
		{"word off the list", `{"state":"ok,docker 30.0.1 out","checked_at":"` + fresh + `"}`, osStatus{State: "unknown"}},
		{"empty state", `{"state":"","checked_at":"` + fresh + `"}`, osStatus{State: "unknown"}},
		{"too old", `{"state":"ok","checked_at":"` + old + `"}`, osStatus{"stale", old}},
		{"no time", `{"state":"ok"}`, osStatus{State: "stale"}},
		{"extra fields dropped", `{"state":"ok","checked_at":"` + fresh + `","installed":"29.10.1"}`, osStatus{"ok", fresh}},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "status.json")
			if c.body != "" {
				if err := os.WriteFile(path, []byte(c.body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if got := readOSStatus(path, now); got != c.want {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

// The route answers without the gate's assertion (the monitor has no login), and
// exists only when the deployment names the file.
func TestOSStatusRoute(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.json")
	at := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	if err := os.WriteFile(path, []byte(`{"state":"new-major","checked_at":"`+at+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	h := New(config.Config{
		DataRoot:          t.TempDir(),
		OSStatusFile:      path,
		AssertionSecret:   "a-key-so-the-api-needs-the-gate",
		AssertionAudience: "maison",
	}, fstest.MapFS{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/status/os", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var got osStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("not JSON: %s", rec.Body)
	}
	if got != (osStatus{"new-major", at}) {
		t.Errorf("got %+v", got)
	}

	// Without OS_STATUS_FILE the path is just the SPA's, not a status answer.
	h = New(config.Config{DataRoot: t.TempDir()}, fstest.MapFS{"index.html": {Data: []byte("<html>")}})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/status/os", nil))
	if json.Valid(rec.Body.Bytes()) {
		t.Errorf("route exists without OS_STATUS_FILE: %s", rec.Body)
	}
}
