package idp_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/yundera/maison/internal/idp"
	"github.com/yundera/maison/internal/oidcprov"
	"github.com/yundera/maison/internal/xcomposeapp"
)

// harness is a provider mounted the way the server mounts it, a browser with a
// cookie jar that does not follow redirects, and an app's back-channel endpoint.
type harness struct {
	t       *testing.T
	p       *idp.IdP
	srv     *httptest.Server
	browser *http.Client
	ready   chan struct{}

	mu      sync.Mutex
	logouts []string // logout tokens received
	app     *httptest.Server
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, ready: make(chan struct{}, 4)}
	p, err := idp.New(idp.Config{Dir: t.TempDir(), InternalURL: "http://maison:8080"})
	if err != nil {
		t.Fatal(err)
	}
	p.SetHooks(func() { h.ready <- struct{}{} }, nil)
	h.p = p
	r := chi.NewRouter()
	r.Mount(idp.Prefix, p.Handler())
	h.srv = httptest.NewServer(r)
	t.Cleanup(h.srv.Close)
	jar, _ := cookiejar.New(nil)
	h.browser = &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	h.app = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		h.mu.Lock()
		h.logouts = append(h.logouts, r.PostFormValue("logout_token"))
		h.mu.Unlock()
	}))
	t.Cleanup(h.app.Close)
	oidcprov.SetLocal(idp.RegistrationHost, p.RegistrationHandler(), p.InternalIssuer())
	t.Cleanup(func() { oidcprov.SetLocal("", nil, "") })
	return h
}

var csrfField = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// form GETs a page, then POSTs its form with the CSRF token it carries.
func (h *harness) form(page, action string, values url.Values) *http.Response {
	h.t.Helper()
	resp, err := h.browser.Get(h.srv.URL + page)
	if err != nil {
		h.t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	m := csrfField.FindSubmatch(body)
	if m == nil {
		h.t.Fatalf("GET %s: no csrf field (status %d)", page, resp.StatusCode)
	}
	values.Set("csrf", string(m[1]))
	resp, err = h.browser.PostForm(h.srv.URL+action, values)
	if err != nil {
		h.t.Fatal(err)
	}
	return resp
}

func (h *harness) setup() {
	h.t.Helper()
	resp := h.form("/oidc/setup", "/oidc/setup", url.Values{
		"setup_code": {strings.ToLower(h.p.SetupCode())},
		"username":   {"owner"},
		"password":   {"correct horse battery"},
		"password2":  {"correct horse battery"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		h.t.Fatalf("setup: status %d", resp.StatusCode)
	}
	select {
	case <-h.ready:
	case <-time.After(5 * time.Second):
		h.t.Fatal("OnReady did not run after setup")
	}
}

func decodeClaims(t *testing.T, tok string) map[string]any {
	t.Helper()
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("not a JWT: %q", tok)
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestSetupRefusesAWrongCode(t *testing.T) {
	h := newHarness(t)
	resp := h.form("/oidc/setup", "/oidc/setup", url.Values{
		"setup_code": {"AAAA-AAAA"}, "username": {"owner"},
		"password": {"correct horse battery"}, "password2": {"correct horse battery"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || h.p.HasOwner() {
		t.Fatalf("status %d, owner %v: a wrong setup code must create nothing", resp.StatusCode, h.p.HasOwner())
	}
}

func TestFullFlow(t *testing.T) {
	h := newHarness(t)
	h.setup()
	if h.p.Issuer() != h.srv.URL+"/oidc" {
		t.Fatalf("issuer %q, want the origin signed in at", h.p.Issuer())
	}

	// Register the app the way stackup does, through oidcprov, in process.
	prov := oidcprov.Provider{
		Mode: oidcprov.ModeDCR, RegistrationEndpoint: idp.RegistrationEndpoint, Issuer: h.p.Issuer(),
		Token: h.p.RegistrationToken(), Backchannel: oidcprov.BackchannelInternal, InternalIssuer: h.p.InternalIssuer(),
	}
	appHost := strings.TrimPrefix(h.app.URL, "http://")
	res, err := oidcprov.Ensure(context.Background(), prov, oidcprov.App{
		ID: "notes", URLs: []string{"https://notes.example.com"}, Host: appHost,
		Spec: &xcomposeapp.OIDC{Callbacks: []string{"/cb"}, PostLogout: []string{"/bye"}, BackchannelLogout: "/bcl"},
	}, nil, "")
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	clientID, secret := res.Vars[oidcprov.VarClientID], res.Vars[oidcprov.VarClientSecret]
	if clientID == "" || secret == "" || res.Vars[oidcprov.VarInternalIssuer] != "http://maison:8080/oidc" {
		t.Fatalf("vars %v", res.Vars)
	}

	// Discovery.
	resp, err := http.Get(h.srv.URL + "/oidc/.well-known/openid-configuration")
	if err != nil {
		t.Fatal(err)
	}
	var disc map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&disc)
	resp.Body.Close()
	if disc["issuer"] != h.p.Issuer() || disc["backchannel_logout_supported"] != true {
		t.Fatalf("discovery %v", disc)
	}

	// Authorize, with the session setup opened, and PKCE.
	verifier := "a-verifier-long-enough-to-be-a-real-one-0123456789"
	sum := sha256Sum(verifier)
	q := url.Values{
		"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {"https://notes.example.com/cb"},
		"scope": {"openid profile email groups"}, "state": {"st"}, "nonce": {"nn"},
		"code_challenge": {sum}, "code_challenge_method": {"S256"},
	}
	resp, err = h.browser.Get(h.srv.URL + "/oidc/authorize?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusFound || loc.Host != "notes.example.com" || loc.Query().Get("state") != "st" {
		t.Fatalf("authorize: %d %s", resp.StatusCode, loc)
	}
	code := loc.Query().Get("code")

	// Token: a wrong verifier first, which also burns the code.
	tokenReq := func(code, verifier string) *http.Response {
		form := url.Values{"grant_type": {"authorization_code"}, "code": {code},
			"redirect_uri": {"https://notes.example.com/cb"}, "code_verifier": {verifier}}
		req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/oidc/token", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetBasicAuth(url.QueryEscape(clientID), url.QueryEscape(secret))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	if resp := tokenReq(code, "wrong"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a wrong code_verifier: status %d", resp.StatusCode)
	}
	if resp := tokenReq(code, verifier); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a used code: status %d", resp.StatusCode)
	}

	// Again, properly.
	resp, _ = h.browser.Get(h.srv.URL + "/oidc/authorize?" + q.Encode())
	resp.Body.Close()
	loc, _ = url.Parse(resp.Header.Get("Location"))
	resp = tokenReq(loc.Query().Get("code"), verifier)
	var tok struct {
		IDToken     string `json:"id_token"`
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&tok)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || tok.IDToken == "" {
		t.Fatalf("token: status %d", resp.StatusCode)
	}
	claims := decodeClaims(t, tok.IDToken)
	if claims["iss"] != h.p.Issuer() || claims["aud"] != clientID || claims["nonce"] != "nn" ||
		claims["preferred_username"] != "owner" || claims["sid"] == "" {
		t.Fatalf("id_token claims %v", claims)
	}
	if g, _ := claims["groups"].([]any); len(g) != 1 || g[0] != "admin" {
		t.Fatalf("groups %v", claims["groups"])
	}

	// Userinfo.
	req, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/oidc/userinfo", nil)
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	resp, _ = http.DefaultClient.Do(req)
	var ui map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&ui)
	resp.Body.Close()
	if ui["sub"] != claims["sub"] {
		t.Fatalf("userinfo %v", ui)
	}

	// prompt=none with a session answers silently; prompt=login shows the form.
	q.Set("prompt", "login")
	resp, _ = h.browser.Get(h.srv.URL + "/oidc/authorize?" + q.Encode())
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `action="/oidc/login"`) || strings.Contains(string(body), "prompt=login") {
		t.Fatalf("prompt=login: status %d, want the form without prompt=login in continue", resp.StatusCode)
	}

	// Logout to the registered post-logout URI; the app hears it on the back channel.
	resp, _ = h.browser.Get(h.srv.URL + "/oidc/logout?" + url.Values{
		"id_token_hint": {tok.IDToken}, "post_logout_redirect_uri": {"https://notes.example.com/bye"}, "state": {"z"},
	}.Encode())
	resp.Body.Close()
	if got := resp.Header.Get("Location"); got != "https://notes.example.com/bye?state=z" {
		t.Fatalf("logout redirect %q", got)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.mu.Lock()
		n := len(h.logouts)
		var lt string
		if n > 0 {
			lt = h.logouts[0]
		}
		h.mu.Unlock()
		if n > 0 {
			lc := decodeClaims(t, lt)
			if lc["sid"] != claims["sid"] || lc["aud"] != clientID || lc["nonce"] != nil {
				t.Fatalf("logout token %v", lc)
			}
			if _, ok := lc["events"].(map[string]any)["http://schemas.openid.net/event/backchannel-logout"]; !ok {
				t.Fatalf("logout token events %v", lc["events"])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no back-channel logout")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Signed out: prompt=none now fails back to the app.
	q.Set("prompt", "none")
	resp, _ = h.browser.Get(h.srv.URL + "/oidc/authorize?" + q.Encode())
	resp.Body.Close()
	loc, _ = url.Parse(resp.Header.Get("Location"))
	if loc.Query().Get("error") != "login_required" {
		t.Fatalf("after logout, prompt=none: %s", loc)
	}
}

func TestAuthorizeNeverRedirectsToAnUnregisteredURI(t *testing.T) {
	h := newHarness(t)
	h.setup()
	prov := oidcprov.Provider{Mode: oidcprov.ModeDCR, RegistrationEndpoint: idp.RegistrationEndpoint, Issuer: h.p.Issuer(), Token: h.p.RegistrationToken()}
	res, err := oidcprov.Ensure(context.Background(), prov, oidcprov.App{
		ID: "a", URLs: []string{"https://a.example.com"}, Spec: &xcomposeapp.OIDC{Callbacks: []string{"/cb"}},
	}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	q := url.Values{"response_type": {"code"}, "client_id": {res.Vars[oidcprov.VarClientID]},
		"redirect_uri": {"https://evil.example.com/cb"}, "scope": {"openid"}}
	resp, _ := h.browser.Get(h.srv.URL + "/oidc/authorize?" + q.Encode())
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || resp.Header.Get("Location") != "" {
		t.Fatalf("status %d, Location %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestRegistrationNeedsTheToken(t *testing.T) {
	h := newHarness(t)
	prov := oidcprov.Provider{Mode: oidcprov.ModeDCR, RegistrationEndpoint: idp.RegistrationEndpoint, Issuer: "https://x/oidc", Token: "not-it"}
	_, err := oidcprov.Ensure(context.Background(), prov, oidcprov.App{
		ID: "a", URLs: []string{"https://a.example.com"}, Spec: &xcomposeapp.OIDC{Callbacks: []string{"/cb"}},
	}, nil, "")
	if err == nil || h.p.Status().Clients != 0 {
		t.Fatalf("err %v, clients %d", err, h.p.Status().Clients)
	}
	// And the registration endpoint is not on the public router.
	resp, _ := http.Post(h.srv.URL+"/oidc/register", "application/json", strings.NewReader(`{}`))
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("public /oidc/register: status %d", resp.StatusCode)
	}
}

// Registration runs inside Maison's own HTTP requests (an app's start, the SSO
// page's off switch), whose context carries chi's routing context for another path
// and method. That must not leak into the in-process registration router.
func TestRegistrationInsideAnotherChiRequest(t *testing.T) {
	h := newHarness(t)
	h.setup()
	prov := oidcprov.Provider{Mode: oidcprov.ModeDCR, RegistrationEndpoint: idp.RegistrationEndpoint, Issuer: h.p.Issuer(), Token: h.p.RegistrationToken()}
	app := oidcprov.App{ID: "a", URLs: []string{"https://a.example.com"}, Spec: &xcomposeapp.OIDC{Callbacks: []string{"/cb"}}}

	outer := chi.NewRouter()
	var res oidcprov.Result
	var regErr, delErr error
	outer.Route("/api", func(r chi.Router) {
		r.Post("/apps/{id}/{action}", func(w http.ResponseWriter, r *http.Request) {
			res, regErr = oidcprov.Ensure(r.Context(), prov, app, nil, "")
			if regErr == nil {
				delErr = oidcprov.Delete(r.Context(), res.State)
			}
		})
	})
	rec := httptest.NewRecorder()
	outer.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/apps/a/start", nil))
	if regErr != nil {
		t.Fatalf("register inside a chi request: %v", regErr)
	}
	if delErr != nil {
		t.Fatalf("delete inside a chi POST: %v", delErr)
	}
	if n := h.p.Status().Clients; n != 0 {
		t.Fatalf("%d clients left after the delete", n)
	}
}

func TestLoginThrottles(t *testing.T) {
	h := newHarness(t)
	h.setup()
	h.browser.Jar, _ = cookiejar.New(nil) // a fresh browser, signed out
	var last int
	for i := 0; i < 6; i++ {
		resp := h.form("/oidc/login", "/oidc/login", url.Values{"username": {"owner"}, "password": {"wrong password"}})
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		last = resp.StatusCode
		if i == 5 && !strings.Contains(string(body), "Too many failed attempts") {
			t.Fatalf("6th attempt not throttled: %d", last)
		}
	}
	// Even the right password waits while throttled.
	resp := h.form("/oidc/login", "/oidc/login", url.Values{"username": {"owner"}, "password": {"correct horse battery"}})
	resp.Body.Close()
	if resp.StatusCode == http.StatusSeeOther {
		t.Fatal("signed in while throttled")
	}
}

func TestPasswordResetEndsSessions(t *testing.T) {
	h := newHarness(t)
	h.setup()
	if h.p.Status().Sessions != 1 {
		t.Fatalf("sessions %d", h.p.Status().Sessions)
	}
	if err := h.p.SetOwnerPassword("", "another long password"); err != nil {
		t.Fatal(err)
	}
	if h.p.Status().Sessions != 0 {
		t.Fatal("a password reset left a session open")
	}
	if err := h.p.SetOwnerPassword("", "short"); err == nil {
		t.Fatal("a short password was accepted")
	}
}

func sha256Sum(v string) string {
	return base64.RawURLEncoding.EncodeToString(sha256Bytes(v))
}
