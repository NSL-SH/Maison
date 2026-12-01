package oidcprov

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/yundera/maison/internal/xcomposeapp"
)

// fakeIdP is an RFC 7591/7592 provider that rotates the RAT on every PUT, like
// Keycloak and Zitadel.
type fakeIdP struct {
	mu      sync.Mutex
	srv     *httptest.Server
	token   string
	clients map[string]*fakeClient
	seq     int
	calls   []string
	// putStatus, when set, is what every PUT answers instead.
	putStatus int
	// down answers 503 to everything.
	down bool
}

type fakeClient struct {
	meta   map[string]any
	rat    string
	secret string
}

func newIdP(t *testing.T) *fakeIdP {
	f := &fakeIdP{token: "initial-token", clients: map[string]*fakeClient{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIdP) endpoint() string { return f.srv.URL + "/register" }

func (f *fakeIdP) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	if f.down {
		w.Header().Set("Retry-After", "15")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"temporarily_unavailable","error_description":"Dex is not running"}`))
		return
	}
	bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	var meta map[string]any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&meta)
	}
	if r.URL.Path == "/register" && r.Method == http.MethodPost {
		if bearer != f.token {
			http.Error(w, `{"error":"invalid_token"}`, http.StatusUnauthorized)
			return
		}
		f.seq++
		id := fmt.Sprintf("%v-%d", meta["client_name"], f.seq)
		c := &fakeClient{meta: meta, rat: fmt.Sprintf("rat-%d", f.seq), secret: fmt.Sprintf("secret-%d", f.seq)}
		f.clients[id] = c
		f.answer(w, http.StatusCreated, id, c, true)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/register/")
	c, ok := f.clients[id]
	if !ok {
		http.Error(w, `{"error":"invalid_client_id"}`, http.StatusNotFound)
		return
	}
	if bearer != c.rat {
		http.Error(w, `{"error":"invalid_token"}`, http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodPut:
		if f.putStatus != 0 {
			http.Error(w, `{}`, f.putStatus)
			return
		}
		if meta["client_id"] != id {
			http.Error(w, `{"error":"invalid_client_metadata"}`, http.StatusBadRequest)
			return
		}
		f.seq++
		c.meta = meta
		c.rat = fmt.Sprintf("rat-%d", f.seq) // rotated
		f.answer(w, http.StatusOK, id, c, false)
	case http.MethodDelete:
		delete(f.clients, id)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *fakeIdP) answer(w http.ResponseWriter, status int, id string, c *fakeClient, withSecret bool) {
	out := map[string]any{
		"client_id":                 id,
		"client_secret_expires_at":  0,
		"registration_client_uri":   f.srv.URL + "/register/" + id,
		"registration_access_token": c.rat,
		"redirect_uris":             c.meta["redirect_uris"],
	}
	if withSecret {
		out["client_secret"] = c.secret
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(out)
}

func (f *fakeIdP) takeCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.calls
	f.calls = nil
	return c
}

func immich() App {
	return App{
		ID:   "immich",
		URLs: []string{"https://immich-box.example.com", "https://immich.box.example.com/"},
		Host: "immich",
		Spec: &xcomposeapp.OIDC{
			Callbacks:         []string{"/auth/login", "/api/oauth/mobile-redirect"},
			PostLogout:        []string{"/"},
			BackchannelLogout: "/api/oauth/backchannel-logout",
		},
	}
}

// A store app with a router in front of its AppShield gate: the router is the main
// service, the gate is the container named after the app. The registrar accepts
// only http://<client_id>/… for an internal back-channel URI, so the gate's name
// must be the one sent.
func TestBuildMetadataBackchannelPrefersTheContainerNamedAfterTheApp(t *testing.T) {
	p := Provider{Mode: ModeDCR, Backchannel: BackchannelInternal}
	a := App{
		ID:    "ittools",
		URLs:  []string{"https://ittools-box.example.com"},
		Host:  "ittools-router",
		Hosts: []string{"ittools", "ittools-backend", "ittools-router"},
		Spec:  &xcomposeapp.OIDC{Callbacks: []string{"/AppShield/sso/callback"}, BackchannelLogout: "/AppShield/sso/backchannel-logout"},
	}
	m, err := BuildMetadata(p, a)
	if err != nil {
		t.Fatal(err)
	}
	if want := "http://ittools/AppShield/sso/backchannel-logout"; m.BackchannelLogoutURI != want {
		t.Errorf("backchannel = %q, want %q", m.BackchannelLogoutURI, want)
	}
	// No container named after the app: the main service, as before.
	a.Hosts = []string{"ittools-backend", "ittools-router"}
	if m, _ := BuildMetadata(p, a); m.BackchannelLogoutURI != "http://ittools-router/AppShield/sso/backchannel-logout" {
		t.Errorf("fallback backchannel = %q", m.BackchannelLogoutURI)
	}
	// The public form is unaffected.
	p.Backchannel = BackchannelPublic
	a.Hosts = []string{"ittools", "ittools-router"}
	if m, _ := BuildMetadata(p, a); m.BackchannelLogoutURI != "https://ittools-box.example.com/AppShield/sso/backchannel-logout" {
		t.Errorf("public backchannel = %q", m.BackchannelLogoutURI)
	}
}

func dcr(f *fakeIdP) Provider {
	return Provider{Mode: ModeDCR, RegistrationEndpoint: f.endpoint(), Issuer: "https://auth.box.example.com", Token: f.token, Backchannel: BackchannelInternal}
}

func TestBuildMetadata(t *testing.T) {
	p := Provider{Mode: ModeDCR, Backchannel: BackchannelInternal}
	m, err := BuildMetadata(p, immich())
	if err != nil {
		t.Fatal(err)
	}
	want := Metadata{
		ClientName: "immich",
		RedirectURIs: []string{
			"https://immich-box.example.com/auth/login", "https://immich-box.example.com/api/oauth/mobile-redirect",
			"https://immich.box.example.com/auth/login", "https://immich.box.example.com/api/oauth/mobile-redirect",
		},
		PostLogoutRedirectURIs: []string{"https://immich-box.example.com/", "https://immich.box.example.com/"},
		BackchannelLogoutURI:   "http://immich/api/oauth/backchannel-logout",
		Scope:                  "openid email profile",
	}
	if !reflect.DeepEqual(m, want) {
		t.Fatalf("metadata = %+v\nwant %+v", m, want)
	}
	p.Backchannel = BackchannelPublic
	if m, _ := BuildMetadata(p, immich()); m.BackchannelLogoutURI != "https://immich-box.example.com/api/oauth/backchannel-logout" {
		t.Errorf("public backchannel = %q", m.BackchannelLogoutURI)
	}
	p.Backchannel = BackchannelOff
	if m, _ := BuildMetadata(p, immich()); m.BackchannelLogoutURI != "" {
		t.Errorf("off backchannel = %q", m.BackchannelLogoutURI)
	}
	a := immich()
	a.URLs = nil
	if _, err := BuildMetadata(p, a); err == nil {
		t.Error("no APP_URLS: want an error")
	}
}

func TestEnsurePostsThenKeepsQuiet(t *testing.T) {
	f := newIdP(t)
	p := dcr(f)
	r, err := Ensure(context.Background(), p, immich(), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.takeCalls(); !reflect.DeepEqual(got, []string{"POST /register"}) {
		t.Fatalf("calls = %v", got)
	}
	if !r.Changed || r.State.ClientID != "immich-1" || r.State.RegistrationAccessToken != "rat-1" ||
		r.State.RegistrationClientURI != f.srv.URL+"/register/immich-1" || r.State.Endpoint != p.RegistrationEndpoint {
		t.Fatalf("state = %+v", r.State)
	}
	wantVars := map[string]string{
		VarIssuer:       "https://auth.box.example.com",
		VarDiscovery:    "https://auth.box.example.com/.well-known/openid-configuration",
		VarClientID:     "immich-1",
		VarClientSecret: "secret-1",
	}
	if !reflect.DeepEqual(r.Vars, wantVars) {
		t.Fatalf("vars = %v", r.Vars)
	}
	if len(r.RedirectURIs) != 4 {
		t.Fatalf("redirect URIs = %v", r.RedirectURIs)
	}
	// Unchanged metadata: no call, same values — even with the provider down.
	f.down = true
	r2, err := Ensure(context.Background(), p, immich(), r.State, "secret-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.takeCalls(); len(got) != 0 {
		t.Fatalf("calls on an unchanged up = %v", got)
	}
	if r2.Changed || !reflect.DeepEqual(r2.Vars, wantVars) {
		t.Fatalf("unchanged result = %+v", r2)
	}
}

func TestEnsurePutsOnChangeAndKeepsRotatedRAT(t *testing.T) {
	f := newIdP(t)
	p := dcr(f)
	r, err := Ensure(context.Background(), p, immich(), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	f.takeCalls()
	a := immich()
	a.URLs = append(a.URLs, "https://immich.other.example.org")
	r2, err := Ensure(context.Background(), p, a, r.State, "secret-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.takeCalls(); !reflect.DeepEqual(got, []string{"PUT /register/immich-1"}) {
		t.Fatalf("calls = %v", got)
	}
	if r2.State.RegistrationAccessToken != "rat-2" {
		t.Fatalf("RAT = %q, want the rotated rat-2", r2.State.RegistrationAccessToken)
	}
	if r2.State.ClientID != "immich-1" || r2.Vars[VarClientSecret] != "secret-1" {
		t.Fatalf("a PUT must keep the client and its secret: %+v %v", r2.State, r2.Vars)
	}
	if r2.State.MetadataHash == r.State.MetadataHash {
		t.Fatal("hash not updated")
	}
	if got := f.clients["immich-1"].meta["redirect_uris"].([]any); len(got) != 6 {
		t.Fatalf("provider has %d redirect URIs, want 6", len(got))
	}
	// A second change uses the rotated RAT: the old one is refused by the fake.
	a.URLs = a.URLs[:1]
	r3, err := Ensure(context.Background(), p, a, r2.State, "secret-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.takeCalls(); !reflect.DeepEqual(got, []string{"PUT /register/immich-1"}) {
		t.Fatalf("calls = %v", got)
	}
	if r3.State.RegistrationAccessToken != "rat-3" {
		t.Fatalf("RAT = %q", r3.State.RegistrationAccessToken)
	}
}

func TestEnsureRePostsWhenTheProviderLostTheClient(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusUnauthorized} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			f := newIdP(t)
			p := dcr(f)
			r, err := Ensure(context.Background(), p, immich(), nil, "")
			if err != nil {
				t.Fatal(err)
			}
			if status == http.StatusNotFound {
				delete(f.clients, "immich-1")
			} else {
				f.putStatus = http.StatusUnauthorized
			}
			f.takeCalls()
			a := immich()
			a.Spec.Callbacks = append(a.Spec.Callbacks, "/user-settings")
			r2, err := Ensure(context.Background(), p, a, r.State, "secret-1")
			if err != nil {
				t.Fatal(err)
			}
			if got := f.takeCalls(); !reflect.DeepEqual(got, []string{"PUT /register/immich-1", "POST /register"}) {
				t.Fatalf("calls = %v", got)
			}
			if r2.State.ClientID != "immich-2" || r2.Vars[VarClientSecret] != "secret-2" {
				t.Fatalf("re-registration = %+v %v", r2.State, r2.Vars)
			}
		})
	}
}

func TestEnsureRePostsWhenTheSecretIsLost(t *testing.T) {
	f := newIdP(t)
	p := dcr(f)
	r, _ := Ensure(context.Background(), p, immich(), nil, "")
	f.takeCalls()
	r2, err := Ensure(context.Background(), p, immich(), r.State, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.takeCalls(); !reflect.DeepEqual(got, []string{"DELETE /register/immich-1", "POST /register"}) {
		t.Fatalf("calls = %v", got)
	}
	if r2.Vars[VarClientSecret] != "secret-2" || len(f.clients) != 1 {
		t.Fatalf("vars = %v, clients = %d", r2.Vars, len(f.clients))
	}
}

func TestEnsureRePostsOnAnotherEndpoint(t *testing.T) {
	f := newIdP(t)
	p := dcr(f)
	r, _ := Ensure(context.Background(), p, immich(), nil, "")
	f.takeCalls()
	g := newIdP(t)
	r2, err := Ensure(context.Background(), dcr(g), immich(), r.State, "secret-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.takeCalls()) != 0 || !reflect.DeepEqual(g.takeCalls(), []string{"POST /register"}) {
		t.Fatal("a changed endpoint must register at the new provider only")
	}
	if r2.State.Endpoint != g.endpoint() {
		t.Fatalf("endpoint = %q", r2.State.Endpoint)
	}
}

func TestEnsureReportsTheProviderError(t *testing.T) {
	f := newIdP(t)
	f.down = true
	_, err := Ensure(context.Background(), dcr(f), immich(), nil, "")
	var pe *Error
	if !errors.As(err, &pe) || pe.Status != 503 || pe.RetryAfter != "15" || pe.Code != "temporarily_unavailable" {
		t.Fatalf("err = %#v", err)
	}
	f.down = false
	p := dcr(f)
	p.Token = "wrong"
	if _, err := Ensure(context.Background(), p, immich(), nil, ""); !errors.As(err, &pe) || pe.Status != 401 {
		t.Fatalf("err = %v", err)
	}
}

func TestEnsureManual(t *testing.T) {
	p := Provider{Mode: ModeManual, Issuer: "https://idp.example.com/realms/home"}
	r, err := Ensure(context.Background(), p, immich(), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		VarIssuer:    "https://idp.example.com/realms/home",
		VarDiscovery: "https://idp.example.com/realms/home/.well-known/openid-configuration",
	}
	if !reflect.DeepEqual(r.Vars, want) || r.State != nil {
		t.Fatalf("manual result = %+v", r)
	}
	if len(r.RedirectURIs) != 4 {
		t.Fatalf("redirect URIs to register = %v", r.RedirectURIs)
	}
}

func TestDelete(t *testing.T) {
	f := newIdP(t)
	r, _ := Ensure(context.Background(), dcr(f), immich(), nil, "")
	f.takeCalls()
	if err := Delete(context.Background(), r.State); err != nil {
		t.Fatal(err)
	}
	if got := f.takeCalls(); !reflect.DeepEqual(got, []string{"DELETE /register/immich-1"}) || len(f.clients) != 0 {
		t.Fatalf("calls = %v, clients = %d", got, len(f.clients))
	}
	// Already gone counts as done; nothing to call is nothing to do.
	if err := Delete(context.Background(), r.State); err != nil {
		t.Fatalf("second delete: %v", err)
	}
	if err := Delete(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	f.down = true
	if err := Delete(context.Background(), r.State); err == nil {
		t.Fatal("a 503 must be reported")
	}
}

func TestStateRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if st, err := LoadState(dir); st != nil || err != nil {
		t.Fatalf("absent state = %v, %v", st, err)
	}
	want := &State{Endpoint: "http://x/register", ClientID: "a", RegistrationClientURI: "http://x/register/a", RegistrationAccessToken: "rat", MetadataHash: "h"}
	if err := SaveState(dir, want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadState(dir)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("state = %+v, %v", got, err)
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(filepath.Join(dir, StateFile))
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %v", fi.Mode().Perm())
		}
	}
}

func TestSplitURLs(t *testing.T) {
	if got := SplitURLs(" https://a , ,https://b"); !reflect.DeepEqual(got, []string{"https://a", "https://b"}) {
		t.Fatal(got)
	}
}

// A .env that does not hold the secret the state's client was issued is repaired
// with a fresh registration.
func TestEnsureRePostsOnAMismatchedSecret(t *testing.T) {
	f := newIdP(t)
	p := dcr(f)
	r, _ := Ensure(context.Background(), p, immich(), nil, "")
	if r.State.SecretHash == "" || strings.Contains(r.State.SecretHash, "secret-1") {
		t.Fatalf("secret hash = %q", r.State.SecretHash)
	}
	f.takeCalls()
	r2, err := Ensure(context.Background(), p, immich(), r.State, "typed-by-hand")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.takeCalls(); !reflect.DeepEqual(got, []string{"DELETE /register/immich-1", "POST /register"}) {
		t.Fatalf("calls = %v", got)
	}
	if r2.Vars[VarClientSecret] != "secret-2" {
		t.Fatalf("vars = %v", r2.Vars)
	}
}

func TestInternalIssuerIsWrittenWhenSet(t *testing.T) {
	p := Provider{Mode: ModeManual, Issuer: "https://auth.box.example.com", InternalIssuer: "http://dex:5556"}
	r, err := Ensure(context.Background(), p, immich(), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if r.Vars[VarInternalIssuer] != "http://dex:5556" || r.Vars[VarIssuer] != "https://auth.box.example.com" {
		t.Fatalf("manual vars = %v", r.Vars)
	}
	f := newIdP(t)
	d := dcr(f)
	d.InternalIssuer = "http://dex:5556"
	r, err = Ensure(context.Background(), d, immich(), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if r.Vars[VarInternalIssuer] != "http://dex:5556" || r.Vars[VarClientID] == "" {
		t.Fatalf("dcr vars = %v", r.Vars)
	}
	// None set: none written (the four of TestEnsurePostsThenKeepsQuiet).
	if _, ok := vars(Provider{Issuer: "https://x"}, "id", "s")[VarInternalIssuer]; ok {
		t.Fatal("an internal issuer was written for a provider without one")
	}
}
