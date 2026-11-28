package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/yundera/maison/internal/apps"
	"github.com/yundera/maison/internal/config"
	"github.com/yundera/maison/internal/envinject"
	"github.com/yundera/maison/internal/incident"
	"github.com/yundera/maison/internal/live"
	"github.com/yundera/maison/internal/oidcprov"
	"github.com/yundera/maison/internal/secrets"
	"github.com/yundera/maison/internal/system"
	"github.com/yundera/maison/internal/usersettings"
)

// fakeIDP is an RFC 7591 / 7592 provider: POST /reg registers a new client
// (c1, c2, …) with a new secret, PUT and DELETE /clients/{id} manage it, and the
// issuer's discovery document is served. It records every call.
type fakeIDP struct {
	srv *httptest.Server

	mu      sync.Mutex
	calls   []string
	clients map[string]bool
	n       int
	failReg int // status a POST answers with instead, when set
	// reuse has every POST answer with the same client (a new secret), as a
	// registrar that derives the client id from client_name does.
	reuse bool
}

func newFakeIDP(t *testing.T) *fakeIDP {
	t.Helper()
	f := &fakeIDP{clients: map[string]bool{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIDP) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	switch {
	case r.URL.Path == "/.well-known/openid-configuration":
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": f.srv.URL, "authorization_endpoint": f.srv.URL + "/auth"})
	case r.URL.Path == "/reg" && r.Method == http.MethodPost:
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if f.failReg != 0 {
			w.WriteHeader(f.failReg)
			_, _ = w.Write([]byte(`{"error":"server_error","error_description":"registrar is down"}`))
			return
		}
		f.n++
		id, secret := fmt.Sprintf("c%d", f.n), fmt.Sprintf("secret-c%d", f.n)
		if f.reuse {
			id = "immich"
		}
		f.clients[id] = true
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"client_id": id, "client_secret": secret, "redirect_uris": m["redirect_uris"],
			"registration_client_uri": f.srv.URL + "/clients/" + id, "registration_access_token": "rat-" + id,
		})
	case r.URL.Path == "/reg" && r.Method == http.MethodOptions:
		// Like Express: no GET route (404), but OPTIONS lists the route's methods.
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(r.URL.Path, "/clients/"):
		id := strings.TrimPrefix(r.URL.Path, "/clients/")
		if !f.clients[id] || r.Header.Get("Authorization") != "Bearer rat-"+id {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Method {
		case http.MethodPut:
			_ = json.NewEncoder(w).Encode(map[string]any{"client_id": id, "registration_access_token": "rat-" + id})
		case http.MethodDelete:
			delete(f.clients, id)
			w.WriteHeader(http.StatusNoContent)
		}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeIDP) count(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == call {
			n++
		}
	}
	return n
}

const oidcCompose = `name: immich
services:
  immich:
    image: example/immich:1.0
    container_name: immich
x-compose-app:
  oidc:
    callbacks: [/auth/login, /user-settings]
`

// oidcBox is a server with one app that declares an oidc block (immich), wired the
// way New wires it: the setting read live, its token from the secret store, the
// incident register behind cfg.Report.
func oidcBox(t *testing.T) (*Server, http.Handler, *fakeIDP, string) {
	t.Helper()
	idp := newFakeIDP(t)
	cfg := config.Config{DataRoot: t.TempDir()}
	if err := os.MkdirAll(cfg.StateDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	settings := usersettings.New(filepath.Join(cfg.StateDir(), "settings.json"))
	sec := secrets.New(filepath.Join(cfg.StateDir(), secrets.FileName))
	inc := incident.New(filepath.Join(cfg.StateDir(), "incidents.json"))
	cfg.OIDC = func() oidcprov.Provider { return oidcProvider(settings.Get().OIDC, sec) }
	cfg.Report, cfg.Resolve = inc.Report, inc.Resolve
	s := &Server{
		cfg:       cfg,
		apps:      apps.New(cfg, nil),
		settings:  settings,
		secrets:   sec,
		incidents: inc,
		hub:       live.NewHub(system.NewCollector(cfg.DataRoot)),
	}
	dir := filepath.Join(cfg.AppsDir(), "immich")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte(oidcCompose), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("APP_URLS=https://immich.box.example\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Get("/api/settings/oidc", s.handleGetOIDC)
	r.Put("/api/settings/oidc", s.handlePutOIDC)
	r.Get("/api/settings/oidc/check", s.handleCheckOIDC)
	r.Post("/api/settings/oidc/apps/{id}/{action}", s.handleOIDCAppAction)
	r.Put("/api/settings/oidc/apps/{id}/manual", s.handlePutOIDCManual)
	return s, r, idp, dir
}

// manageDCR has the deployment manage the setting in mode dcr at the fake provider.
func manageDCR(t *testing.T, s *Server, idp *fakeIDP) {
	t.Helper()
	if err := s.secrets.Set("oidc_registration_token", "tok"); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"mode":"dcr","registration_endpoint":%q,"issuer":%q,"token":"${secret:oidc_registration_token}","backchannel":"internal","account_url":"https://accounts.box.example"}`,
		idp.srv.URL+"/reg", idp.srv.URL)
	if err := s.settings.Manage("oidc", "mesh", json.RawMessage(raw), s.secrets.Has); err != nil {
		t.Fatal(err)
	}
}

func getView(t *testing.T, h http.Handler) (oidcView, string) {
	t.Helper()
	code, body := call(t, h, http.MethodGet, "/api/settings/oidc", "")
	if code != http.StatusOK {
		t.Fatalf("GET /api/settings/oidc = %d: %s", code, body)
	}
	var v oidcView
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err)
	}
	return v, body
}

type actionAnswer struct {
	Error   string           `json:"error"`
	Outcome apps.OIDCOutcome `json:"outcome"`
	View    oidcView         `json:"view"`
}

func act(t *testing.T, h http.Handler, method, path, body string, want int) actionAnswer {
	t.Helper()
	code, raw := call(t, h, method, path, body)
	if code != want {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, code, want, raw)
	}
	var a actionAnswer
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return a
}

func appEnv(t *testing.T, dir string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	return envinject.EnvFileVars(b)
}

func TestOIDCPageStatusWhenManaged(t *testing.T) {
	s, h, idp, _ := oidcBox(t)
	manageDCR(t, s, idp)

	v, body := getView(t, h)
	if v.Mode != "dcr" || v.EffectiveMode != "dcr" || v.ManagedBy != "mesh" || v.Issuer != idp.srv.URL || !v.TokenSet {
		t.Fatalf("view = %+v", v)
	}
	if v.AccountURL != "https://accounts.box.example" || v.DiscoveryURL != idp.srv.URL+"/.well-known/openid-configuration" {
		t.Errorf("account / discovery = %q / %q", v.AccountURL, v.DiscoveryURL)
	}
	if strings.Contains(body, `"tok"`) || strings.Contains(body, "secret:") {
		t.Errorf("the payload leaks the token or its reference: %s", body)
	}
	if len(v.Apps) != 1 || v.Apps[0].ID != "immich" || v.Apps[0].RedirectURIs != 2 || v.Apps[0].Registered || v.Apps[0].LastSync != nil {
		t.Fatalf("apps = %+v", v.Apps)
	}

	// Managed: the owner cannot edit it.
	if code, body := call(t, h, http.MethodPut, "/api/settings/oidc", `{"mode":"none"}`); code != http.StatusConflict {
		t.Fatalf("PUT on a managed setting = %d: %s", code, body)
	}

	// The live check reaches both URLs, and registers nothing.
	code, body := call(t, h, http.MethodGet, "/api/settings/oidc/check", "")
	var c oidcCheck
	if code != http.StatusOK || json.Unmarshal([]byte(body), &c) != nil {
		t.Fatalf("check = %d: %s", code, body)
	}
	if c.Discovery == nil || !c.Discovery.OK || c.Registration == nil || !c.Registration.OK || c.Registration.Status != http.StatusNoContent {
		t.Fatalf("check = %s", body)
	}
	if idp.count("POST /reg") != 0 {
		t.Fatal("the check registered a client")
	}
}

func TestOIDCCheckReportsAWrongIssuer(t *testing.T) {
	s, h, idp, _ := oidcBox(t)
	if err := s.secrets.Set("oidc_registration_token", "tok"); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"mode":"dcr","registration_endpoint":%q,"issuer":%q,"token":"${secret:oidc_registration_token}"}`, idp.srv.URL+"/nope", idp.srv.URL+"/realms/x")
	if err := s.settings.Manage("oidc", "mesh", json.RawMessage(raw), s.secrets.Has); err != nil {
		t.Fatal(err)
	}
	_, body := call(t, h, http.MethodGet, "/api/settings/oidc/check", "")
	var c oidcCheck
	_ = json.Unmarshal([]byte(body), &c)
	if c.Discovery == nil || c.Discovery.OK || c.Registration == nil || c.Registration.OK || c.Registration.Status != http.StatusNotFound {
		t.Fatalf("check = %s", body)
	}
}

func TestOIDCResyncRotateRemove(t *testing.T) {
	s, h, idp, dir := oidcBox(t)
	manageDCR(t, s, idp)
	const base = "/api/settings/oidc/apps/immich/"

	// Nothing registered yet: a re-sync registers.
	a := act(t, h, http.MethodPost, base+"resync", "", http.StatusOK)
	if !a.Outcome.NewClient || a.Outcome.ClientID != "c1" || !a.Outcome.SecretChanged || idp.count("POST /reg") != 1 {
		t.Fatalf("first resync = %+v, calls %v", a.Outcome, idp.calls)
	}
	if env := appEnv(t, dir); env["OIDC_CLIENT_ID"] != "c1" || env["OIDC_CLIENT_SECRET"] != "secret-c1" || env["OIDC_ISSUER_URL"] != idp.srv.URL {
		t.Fatalf("env = %v", env)
	}
	row := a.View.Apps[0]
	if !row.Registered || row.LastSync == nil || row.ClientID != "c1" || !row.HasSecret {
		t.Fatalf("row = %+v", row)
	}

	// Registered and unchanged: a re-sync still sends the PUT, and keeps the client.
	a = act(t, h, http.MethodPost, base+"resync", "", http.StatusOK)
	if a.Outcome.NewClient || a.Outcome.SecretChanged || idp.count("PUT /clients/c1") != 1 || idp.count("POST /reg") != 1 {
		t.Fatalf("second resync = %+v, calls %v", a.Outcome, idp.calls)
	}

	// The provider lost the client: the PUT's 404 turns into a new POST.
	idp.mu.Lock()
	delete(idp.clients, "c1")
	idp.mu.Unlock()
	a = act(t, h, http.MethodPost, base+"resync", "", http.StatusOK)
	if !a.Outcome.NewClient || a.Outcome.ClientID != "c2" || idp.count("POST /reg") != 2 {
		t.Fatalf("resync after loss = %+v, calls %v", a.Outcome, idp.calls)
	}

	// Rotate: a new client and secret, then the old client deleted.
	a = act(t, h, http.MethodPost, base+"rotate", "", http.StatusOK)
	if a.Outcome.ClientID != "c3" || !a.Outcome.SecretChanged || idp.count("DELETE /clients/c2") != 1 {
		t.Fatalf("rotate = %+v, calls %v", a.Outcome, idp.calls)
	}
	if env := appEnv(t, dir); env["OIDC_CLIENT_SECRET"] != "secret-c3" {
		t.Fatalf("env after rotate = %v", env)
	}

	// The provider fails: 502, the env keeps its client, and the incident is open.
	idp.failReg = http.StatusInternalServerError
	a = act(t, h, http.MethodPost, base+"rotate", "", http.StatusBadGateway)
	if !strings.Contains(a.Error, "registrar is down") || a.View.Apps[0].Incident == nil || a.View.Apps[0].Incident.ID != "app.oidc:immich" {
		t.Fatalf("failed rotate = %+v", a)
	}
	if env := appEnv(t, dir); env["OIDC_CLIENT_ID"] != "c3" {
		t.Fatalf("a failed rotation changed the env: %v", env)
	}
	idp.failReg = 0
	a = act(t, h, http.MethodPost, base+"resync", "", http.StatusOK)
	if a.View.Apps[0].Incident != nil {
		t.Fatalf("a successful re-sync left the incident open: %+v", a.View.Apps[0])
	}

	// Remove is refused for the client the app signs in with: that is "off".
	a = act(t, h, http.MethodPost, base+"remove", "", http.StatusConflict)
	if idp.count("DELETE /clients/c3") != 0 || !strings.Contains(a.Error, "turn single sign-on off") {
		t.Fatalf("remove of the live client = %+v, calls %v", a, idp.calls)
	}

	// Off: DELETE at the provider, the state and every OIDC_* gone, the opt-out kept.
	a = act(t, h, http.MethodPost, base+"off", "", http.StatusOK)
	if a.Outcome.Action != "off" || a.Outcome.ClientID != "c3" || idp.count("DELETE /clients/c3") != 1 {
		t.Fatalf("off = %+v, calls %v", a.Outcome, idp.calls)
	}
	if _, err := os.Stat(filepath.Join(dir, oidcprov.StateFile)); !os.IsNotExist(err) {
		t.Fatalf("state file still there: %v", err)
	}
	env := appEnv(t, dir)
	for _, k := range oidcprov.Vars {
		if _, ok := env[k]; ok {
			t.Fatalf("env after off = %v", env)
		}
	}
	if r := a.View.Apps[0]; !r.Off || r.Registered || r.ClientID != "" {
		t.Fatalf("row after off = %+v", r)
	}
	if _, body := getView(t, h); !strings.Contains(body, `"sso_off":true`) {
		t.Fatalf("view = %s", body)
	}
	// While off: re-sync and rotate are refused, remove has nothing to do.
	act(t, h, http.MethodPost, base+"resync", "", http.StatusConflict)
	act(t, h, http.MethodPost, base+"rotate", "", http.StatusConflict)
	act(t, h, http.MethodPost, base+"remove", "", http.StatusOK)
	posts := idp.count("POST /reg")

	// On: a new registration and its variables.
	a = act(t, h, http.MethodPost, base+"on", "", http.StatusOK)
	if a.Outcome.Action != "on" || !a.Outcome.NewClient || a.Outcome.ClientID != "c4" || idp.count("POST /reg") != posts+1 {
		t.Fatalf("on = %+v, calls %v", a.Outcome, idp.calls)
	}
	if env := appEnv(t, dir); env["OIDC_CLIENT_ID"] != "c4" || env["OIDC_CLIENT_SECRET"] != "secret-c4" {
		t.Fatalf("env after on = %v", env)
	}
	if r := a.View.Apps[0]; r.Off || !r.Registered {
		t.Fatalf("row after on = %+v", r)
	}

	// Unknown app, unknown action.
	act(t, h, http.MethodPost, "/api/settings/oidc/apps/nope/resync", "", http.StatusNotFound)
	if code, _ := call(t, h, http.MethodPost, base+"explode", ""); code != http.StatusBadRequest {
		t.Fatalf("unknown action = %d", code)
	}
	// The manual form is refused in mode dcr.
	act(t, h, http.MethodPut, base+"manual", `{"client_id":"x","client_secret":"y"}`, http.StatusConflict)
}

func TestOIDCOwnerEditsAnUnmanagedSetting(t *testing.T) {
	s, h, idp, dir := oidcBox(t)

	v, _ := getView(t, h)
	if v.Mode != "none" || v.ManagedBy != "" || v.Apps[0].ID != "immich" {
		t.Fatalf("fresh view = %+v", v)
	}
	// In mode none, the levers that need a provider are refused.
	act(t, h, http.MethodPost, "/api/settings/oidc/apps/immich/resync", "", http.StatusConflict)

	body := fmt.Sprintf(`{"mode":"dcr","registration_endpoint":%q,"issuer":%q,"token":"tok","backchannel":"off","account_url":"https://idp.example/account"}`, idp.srv.URL+"/reg", idp.srv.URL)
	code, raw := call(t, h, http.MethodPut, "/api/settings/oidc", body)
	if code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", code, raw)
	}
	if strings.Contains(raw, `"tok"`) || strings.Contains(raw, "secret:") {
		t.Fatalf("the token came back: %s", raw)
	}
	if got := s.settings.Get().OIDC; got == nil || got.Token != secrets.Ref(userOIDCToken) || got.AccountURL != "https://idp.example/account" {
		t.Fatalf("stored = %+v", got)
	}
	if v, _ := s.secrets.Resolve(secrets.Ref(userOIDCToken)); v != "tok" {
		t.Fatalf("secret = %q", v)
	}
	// An edit that leaves the token blank keeps it; a made-up reference is ignored.
	body2 := strings.Replace(body, `"token":"tok"`, `"token":"${secret:other}"`, 1)
	if code, raw := call(t, h, http.MethodPut, "/api/settings/oidc", body2); code != http.StatusOK {
		t.Fatalf("PUT keep = %d: %s", code, raw)
	}
	if s.settings.Get().OIDC.Token != secrets.Ref(userOIDCToken) {
		t.Fatalf("token reference = %q", s.settings.Get().OIDC.Token)
	}
	// It provisions: a re-sync registers with the owner's token.
	act(t, h, http.MethodPost, "/api/settings/oidc/apps/immich/resync", "", http.StatusOK)
	if idp.count("POST /reg") != 1 {
		t.Fatalf("calls = %v", idp.calls)
	}

	// A bad value is a 400 and changes nothing.
	if code, _ := call(t, h, http.MethodPut, "/api/settings/oidc", `{"mode":"dcr","issuer":"nope"}`); code != http.StatusBadRequest {
		t.Fatalf("bad PUT = %d", code)
	}
	if code, _ := call(t, h, http.MethodPut, "/api/settings/oidc", `{"mode":"none","extra":1}`); code != http.StatusBadRequest {
		t.Fatalf("unknown field = %d", code)
	}

	// Mode manual: the token is no longer used, and goes.
	code, raw = call(t, h, http.MethodPut, "/api/settings/oidc", fmt.Sprintf(`{"mode":"manual","issuer":%q}`, idp.srv.URL))
	if code != http.StatusOK {
		t.Fatalf("PUT manual = %d: %s", code, raw)
	}
	if s.secrets.Has(userOIDCToken) {
		t.Fatal("the token secret outlived the mode that used it")
	}

	// The manual form: the id and secret land in the app's .env; a blank secret
	// keeps the stored one; a blank id is refused.
	const manual = "/api/settings/oidc/apps/immich/manual"
	a := act(t, h, http.MethodPut, manual, `{"client_id":"by-hand","client_secret":"hand-secret"}`, http.StatusOK)
	if a.Outcome.ClientID != "by-hand" || !a.Outcome.SecretChanged {
		t.Fatalf("manual = %+v", a.Outcome)
	}
	act(t, h, http.MethodPut, manual, `{"client_id":"by-hand-2","client_secret":""}`, http.StatusOK)
	if env := appEnv(t, dir); env["OIDC_CLIENT_ID"] != "by-hand-2" || env["OIDC_CLIENT_SECRET"] != "hand-secret" {
		t.Fatalf("env = %v", env)
	}
	act(t, h, http.MethodPut, manual, `{"client_id":" ","client_secret":"x"}`, http.StatusBadRequest)
	act(t, h, http.MethodPost, "/api/settings/oidc/apps/immich/rotate", "", http.StatusConflict)

	// The manual-mode view lists the URIs to register by hand through the app's
	// own endpoint, and the page shows the count.
	if v, _ := getView(t, h); v.Mode != "manual" || v.Apps[0].RedirectURIs != 2 || v.TokenSet {
		t.Fatalf("manual view = %+v", v)
	}
	// Removing in mode manual forgets Maison's registration but keeps the
	// operator's id and secret.
	act(t, h, http.MethodPost, "/api/settings/oidc/apps/immich/remove", "", http.StatusOK)
	if env := appEnv(t, dir); env["OIDC_CLIENT_ID"] != "by-hand-2" {
		t.Fatalf("remove in manual erased the operator's client: %v", env)
	}
}

// The admin socket serves the same read-outs and levers, for `maison oidc …`.
func TestOIDCOnTheAdminSocket(t *testing.T) {
	s, _, idp, _ := oidcBox(t)
	manageDCR(t, s, idp)
	h := s.adminRouter()
	if code, body := call(t, h, http.MethodPost, "/oidc/apps/immich/resync", ""); code != http.StatusOK {
		t.Fatalf("resync = %d: %s", code, body)
	}
	code, body := call(t, h, http.MethodGet, "/oidc", "")
	if code != http.StatusOK || !strings.Contains(body, `"client_id":"c1"`) {
		t.Fatalf("status = %d: %s", code, body)
	}
	// maison oidc off / on.
	if code, body := call(t, h, http.MethodPost, "/oidc/apps/immich/off", ""); code != http.StatusOK || !strings.Contains(body, `"sso_off":true`) {
		t.Fatalf("off = %d: %s", code, body)
	}
	if code, body := call(t, h, http.MethodPost, "/oidc/apps/immich/on", ""); code != http.StatusOK || !strings.Contains(body, `"client_id":"c2"`) {
		t.Fatalf("on = %d: %s", code, body)
	}
}

// sign_out_url: the owner sets it on an unmanaged box, it is validated, and the
// dashboard's chrome reads it from /api/session; unset, there is nothing to show.
func TestOIDCSignOutURL(t *testing.T) {
	s, h, idp, _ := oidcBox(t)
	h.(chi.Router).Get("/api/session", s.handleGetSession)

	if code, body := call(t, h, http.MethodGet, "/api/session", ""); code != http.StatusOK || body != "{}\n" {
		t.Fatalf("session, unset = %d %q", code, body)
	}
	if code, body := call(t, h, http.MethodPut, "/api/settings/oidc", `{"mode":"none","sign_out_url":"//evil.example"}`); code != http.StatusBadRequest || !strings.Contains(body, "sign_out_url") {
		t.Fatalf("bad sign_out_url = %d: %s", code, body)
	}
	if code, body := call(t, h, http.MethodPut, "/api/settings/oidc", `{"mode":"none","sign_out_url":"/AppShield/logout"}`); code != http.StatusOK || !strings.Contains(body, `"sign_out_url":"/AppShield/logout"`) {
		t.Fatalf("PUT = %d: %s", code, body)
	}
	if code, body := call(t, h, http.MethodGet, "/api/session", ""); code != http.StatusOK || !strings.Contains(body, `"sign_out_url":"/AppShield/logout"`) {
		t.Fatalf("session = %d: %s", code, body)
	}

	// Managed: the deployment's value, read-only.
	raw := fmt.Sprintf(`{"mode":"manual","issuer":%q,"sign_out_url":"https://auth.box.example/logout"}`, idp.srv.URL)
	if err := s.settings.Manage("oidc", "mesh", json.RawMessage(raw), s.secrets.Has); err != nil {
		t.Fatal(err)
	}
	if v, _ := getView(t, h); v.SignOutURL != "https://auth.box.example/logout" || v.ManagedBy != "mesh" {
		t.Fatalf("view = %+v", v)
	}
	if code, _ := call(t, h, http.MethodPut, "/api/settings/oidc", `{"mode":"none","sign_out_url":"/x"}`); code != http.StatusConflict {
		t.Fatalf("PUT on a managed setting = %d", code)
	}
	if _, body := call(t, h, http.MethodGet, "/api/session", ""); !strings.Contains(body, "https://auth.box.example/logout") {
		t.Fatalf("session = %s", body)
	}
}

// A provider that answers a new POST for the same app with the same client (a new
// secret, the same client_id and management URI) — the mesh-auth registrar does,
// deriving the id from client_name — must not have that client deleted as "the old
// one" after a rotation.
func TestOIDCRotateKeepsAReissuedClient(t *testing.T) {
	s, h, idp, dir := oidcBox(t)
	manageDCR(t, s, idp)
	idp.reuse = true
	act(t, h, http.MethodPost, "/api/settings/oidc/apps/immich/resync", "", http.StatusOK)
	a := act(t, h, http.MethodPost, "/api/settings/oidc/apps/immich/rotate", "", http.StatusOK)
	if a.Outcome.ClientID != "immich" || a.Outcome.NewClient || !a.Outcome.SecretChanged {
		t.Fatalf("rotate = %+v", a.Outcome)
	}
	if n := idp.count("DELETE /clients/immich"); n != 0 {
		t.Fatalf("the re-issued client was deleted (%d DELETE)", n)
	}
	if env := appEnv(t, dir); env["OIDC_CLIENT_SECRET"] != "secret-c2" {
		t.Fatalf("env = %v", env)
	}
	// It still answers to its management token: a re-sync is a PUT, not a new POST.
	act(t, h, http.MethodPost, "/api/settings/oidc/apps/immich/resync", "", http.StatusOK)
	if idp.count("PUT /clients/immich") != 1 || idp.count("POST /reg") != 2 {
		t.Fatalf("calls = %v", idp.calls)
	}
}
