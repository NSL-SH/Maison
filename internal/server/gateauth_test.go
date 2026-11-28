package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/yundera/maison/internal/brand"
	"github.com/yundera/maison/internal/config"
	"github.com/yundera/maison/internal/gateauth"
	"github.com/yundera/maison/internal/routing"
	"github.com/yundera/maison/internal/usersettings"
)

const testAssertionKey = "0123456789abcdef0123456789abcdef"

// assertion signs what an AppShield gate named `aud` would send right now.
func assertion(t *testing.T, key, aud string) string {
	t.Helper()
	enc := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	now := time.Now().Unix()
	in := enc(map[string]string{"alg": "HS256", "typ": "JWT"}) + "." + enc(map[string]any{
		"method": "oidc", "user": "alice", "iss": "appshield", "aud": aud, "sub": "alice",
		"iat": now, "exp": now + 60,
	})
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(in))
	return in + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// The incident seen on a staging box: a container on the shared network, sending
// only a dashboard Host, stopped and started an app and read its OIDC client. With
// the gate's key configured every /api route and the /ws upgrade answer 401 to
// anything but a valid assertion; the rest of the dashboard stays reachable.
func TestAPIRequiresGateAssertion(t *testing.T) {
	h := New(config.Config{
		DataRoot:          t.TempDir(),
		AssertionSecret:   testAssertionKey,
		AssertionAudience: brand.Slug,
	}, fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}})

	valid := assertion(t, testAssertionKey, brand.Slug)
	for _, c := range []struct {
		name, method, path string
		headers            map[string]string
		want401            bool
	}{
		{"stop, Host only", http.MethodPost, "/api/apps/immich/stop", nil, true},
		{"start, Host only", http.MethodPost, "/api/apps/immich/start", nil, true},
		{"read an app's OIDC client", http.MethodGet, "/api/apps/immich/oidc", nil, true},
		{"read an app's env", http.MethodGet, "/api/apps/immich/env", nil, true},
		{"install", http.MethodPost, "/api/store/immich/install", nil, true},
		{"settings", http.MethodGet, "/api/settings", nil, true},
		{"live channel", http.MethodGet, "/ws", nil, true},
		{"forged forward-auth header", http.MethodGet, "/api/settings", map[string]string{"Remote-User": "admin", "X-Forwarded-User": "admin"}, true},
		{"assertion for another gate", http.MethodGet, "/api/settings", map[string]string{gateauth.Header: assertion(t, testAssertionKey, "auth-console")}, true},
		{"assertion under another key", http.MethodGet, "/api/settings", map[string]string{gateauth.Header: assertion(t, "another key entirely, 32 bytes!!", brand.Slug)}, true},
		{"garbage assertion", http.MethodGet, "/api/settings", map[string]string{gateauth.Header: "x.y.z"}, true},

		{"settings through the gate", http.MethodGet, "/api/settings", map[string]string{gateauth.Header: valid}, false},
		{"stop through the gate", http.MethodPost, "/api/apps/immich/stop", map[string]string{gateauth.Header: valid}, false},
		{"liveness probe", http.MethodGet, "/ping", nil, false},
		{"the SPA shell", http.MethodGet, "/", nil, false},
		{"the PWA manifest (a gate bypass, no assertion)", http.MethodGet, "/manifest.webmanifest", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, c.path, nil)
			req.Host = "maison-wisera.inojob.com"
			for k, v := range c.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if got := rec.Code == http.StatusUnauthorized; got != c.want401 {
				t.Errorf("%s %s -> %d %s; want 401: %v", c.method, c.path, rec.Code, rec.Body.String(), c.want401)
			}
		})
	}
}

// A box whose template does not hand Maison the key yet keeps working exactly as
// before: nothing to verify against, so nothing is refused.
func TestAPIOpenWithoutAssertionKey(t *testing.T) {
	h := New(config.Config{DataRoot: t.TempDir()}, fstest.MapFS{})
	for _, path := range []string{"/api/settings", "/api/apps/immich/oidc"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code == http.StatusUnauthorized {
			t.Errorf("GET %s -> 401 with no key configured", path)
		}
	}
}

// With the key, X-Maison-Auth follows the assertion and no longer a header any
// client could send.
func TestAuthHeaderFollowsAssertion(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir(), Routing: func() routing.Setting { return routing.Setting{} }}
	s := &Server{
		cfg:      cfg,
		settings: usersettings.New(filepath.Join(cfg.StateDir(), "settings.json")),
		gateAuth: gateauth.Verifier{Secret: []byte(testAssertionKey), Audience: brand.Slug},
	}
	h := s.rootHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	for _, c := range []struct {
		name    string
		headers map[string]string
		want    string
	}{
		{"assertion", map[string]string{gateauth.Header: assertion(t, testAssertionKey, brand.Slug)}, "1"},
		{"forward-auth header only", map[string]string{"Remote-User": "alice"}, ""},
		{"nothing", nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			for k, v := range c.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if got := rec.Header().Get(brand.AuthHeader); got != c.want {
				t.Errorf("%s = %q, want %q", brand.AuthHeader, got, c.want)
			}
		})
	}
}

// A ports-mode box names the host it is first opened at as APP_URL. With the key,
// only a request the gate let in gets to say what that is.
func TestSeenHostNeedsAssertion(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir(), Routing: func() routing.Setting { return routing.Setting{Renderer: routing.Ports} }}
	s := &Server{
		cfg:      cfg,
		settings: usersettings.New(filepath.Join(cfg.StateDir(), "settings.json")),
		gateAuth: gateauth.Verifier{Secret: []byte(testAssertionKey), Audience: brand.Slug},
	}
	h := s.rootHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))

	req := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	req.Host = "attacker.example.com"
	h.ServeHTTP(httptest.NewRecorder(), req)
	if got := s.settings.Get().SeenHost; got != "" {
		t.Fatalf("an unauthenticated request recorded the box's host as %q", got)
	}

	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "box.example.com"
	req.Header.Set(gateauth.Header, assertion(t, testAssertionKey, brand.Slug))
	h.ServeHTTP(httptest.NewRecorder(), req)
	if got := s.settings.Get().SeenHost; got != "box.example.com" {
		t.Errorf("SeenHost = %q after a request through the gate, want box.example.com", got)
	}
}
