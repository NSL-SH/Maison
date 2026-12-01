package stackup

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/yundera/maison/internal/appenv"
	"github.com/yundera/maison/internal/config"
	"github.com/yundera/maison/internal/envinject"
	"github.com/yundera/maison/internal/incident"
	"github.com/yundera/maison/internal/oidcprov"
	"github.com/yundera/maison/internal/xcomposeapp"
)

// oidcApp sets up an app folder whose .env.app carries a deployment-wide OIDC_*
// (a gate's), and a provider that registers clients.
func oidcApp(t *testing.T) (cfg config.Config, dir string, posts *atomic.Int32, down *atomic.Bool, reports *[]incident.Report) {
	t.Helper()
	posts, down = &atomic.Int32{}, &atomic.Bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.Header().Set("Retry-After", "15")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		posts.Add(1)
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"client_id": m["client_name"], "client_secret": "s3cret", "client_secret_expires_at": 0,
			"registration_client_uri": "http://" + r.Host + "/register/immich", "registration_access_token": "rat",
		})
	}))
	t.Cleanup(srv.Close)

	cfg = testConfig(t)
	if err := os.MkdirAll(cfg.StateDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(appenv.Path(cfg), []byte("OIDC_ISSUER_URL=https://gate-issuer.example\nOIDC_CLIENT_ID=shared\nOIDC_REGISTRAR_URL=http://registrar\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.OIDC = func() oidcprov.Provider {
		return oidcprov.Provider{Mode: oidcprov.ModeDCR, RegistrationEndpoint: srv.URL + "/register", Issuer: "https://auth.box.example", Token: "tok", Backchannel: oidcprov.BackchannelInternal}
	}
	reports = &[]incident.Report{}
	cfg.Report = func(r incident.Report) { *reports = append(*reports, r) }
	cfg.Resolve = func(string) {}

	dir = filepath.Join(cfg.AppsDir(), "immich")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("APP_URLS=https://immich-box.example\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfg, dir, posts, down, reports
}

func oidcSpec() Spec {
	return Spec{OIDC: &xcomposeapp.OIDC{Callbacks: []string{"/auth/login"}}, MainHost: "immich"}
}

// syncAndConverge is the part of an up that matters here: appenv.Sync, then
// converge, with prior the .env as the up found it.
func syncAndConverge(t *testing.T, cfg config.Config, dir string) map[string]string {
	t.Helper()
	prior := envinject.EnvFileVars(readEnvFile(dir))
	if err := appenv.Sync(cfg, "immich", dir); err != nil {
		t.Fatal(err)
	}
	if _, err := Converge(context.Background(), cfg, "immich", dir, oidcSpec(), prior); err != nil {
		t.Fatalf("converge: %v", err)
	}
	return envinject.EnvFileVars(readEnvFile(dir))
}

func TestOIDCVarsOverrideTheDeploymentsOnEveryUp(t *testing.T) {
	cfg, dir, posts, down, reports := oidcApp(t)
	want := map[string]string{
		"OIDC_ISSUER_URL":    "https://auth.box.example",
		"OIDC_DISCOVERY_URL": "https://auth.box.example/.well-known/openid-configuration",
		"OIDC_CLIENT_ID":     "immich",
		"OIDC_CLIENT_SECRET": "s3cret",
	}
	check := func(env map[string]string) {
		t.Helper()
		for k, v := range want {
			if env[k] != v {
				t.Errorf("%s = %q, want %q", k, env[k], v)
			}
		}
	}
	check(syncAndConverge(t, cfg, dir))
	if posts.Load() != 1 {
		t.Fatalf("posts = %d", posts.Load())
	}
	st, err := oidcprov.LoadState(dir)
	if err != nil || st == nil || st.ClientID != "immich" || st.RegistrationAccessToken != "rat" {
		t.Fatalf("state = %+v, %v", st, err)
	}
	if fi, _ := os.Stat(filepath.Join(dir, oidcprov.StateFile)); fi == nil {
		t.Fatal("no state file")
	}

	// The next up: Sync writes the gate's values back first; ours win again, with
	// no call to the provider.
	check(syncAndConverge(t, cfg, dir))
	if posts.Load() != 1 {
		t.Fatalf("an unchanged up registered again: posts = %d", posts.Load())
	}

	// The provider down while the metadata changed: the up still succeeds, the app
	// keeps its values over the gate's, and an incident says so.
	down.Store(true)
	if err := envinject.EnsureVars(filepath.Join(dir, ".env"), map[string]string{"APP_URLS": "https://immich-box.example,https://immich.other.example"}); err != nil {
		t.Fatal(err)
	}
	check(syncAndConverge(t, cfg, dir))
	if len(*reports) != 1 || (*reports)[0].ID != "app.oidc:immich" || (*reports)[0].Kind != incident.KindAppOIDC ||
		!strings.Contains((*reports)[0].Detail, "503") {
		t.Fatalf("reports = %+v", *reports)
	}
}

func TestOIDCOffLeavesTheEnvAlone(t *testing.T) {
	cfg, dir, posts, _, _ := oidcApp(t)
	cfg.OIDC = func() oidcprov.Provider { return oidcprov.Provider{Mode: oidcprov.ModeNone} }
	env := syncAndConverge(t, cfg, dir)
	if env["OIDC_ISSUER_URL"] != "https://gate-issuer.example" || posts.Load() != 0 {
		t.Fatalf("mode none touched the app: %v, posts %d", env, posts.Load())
	}
	if st, _ := oidcprov.LoadState(dir); st != nil {
		t.Fatal("mode none wrote a state")
	}
}

func TestOIDCManualWritesOnlyTheIssuer(t *testing.T) {
	cfg, dir, posts, _, _ := oidcApp(t)
	cfg.OIDC = func() oidcprov.Provider {
		return oidcprov.Provider{Mode: oidcprov.ModeManual, Issuer: "https://idp.example/realms/home"}
	}
	if err := envinject.EnsureVars(filepath.Join(dir, ".env"), map[string]string{"OIDC_CLIENT_ID": "typed", "OIDC_CLIENT_SECRET": "by-hand"}); err != nil {
		t.Fatal(err)
	}
	env := syncAndConverge(t, cfg, dir)
	if env["OIDC_ISSUER_URL"] != "https://idp.example/realms/home" || env["OIDC_CLIENT_SECRET"] != "by-hand" ||
		env["OIDC_CLIENT_ID"] != "typed" || posts.Load() != 0 {
		t.Fatalf("manual: %v, posts %d", env, posts.Load())
	}
}

// An app whose owner turned single sign-on off gets no client, and none of the
// OIDC_* either: not its own, and not the deployment-wide ones .env.app hands
// every app, which appenv.Sync writes in on the same up.
func TestOIDCAppTurnedOffGetsNoClientAndNoSharedVars(t *testing.T) {
	cfg, dir, posts, _, reports := oidcApp(t)
	if err := oidcprov.SetOff(dir, true); err != nil {
		t.Fatal(err)
	}
	if err := envinject.EnsureVars(filepath.Join(dir, ".env"), map[string]string{"MINE": "kept", "OIDC_TYPED_BY_HAND": "kept"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		env := syncAndConverge(t, cfg, dir)
		for _, k := range oidcprov.Vars {
			if _, ok := env[k]; ok {
				t.Fatalf("up %d: %s in the .env of an app with SSO off: %v", i, k, env)
			}
		}
		if _, ok := env["OIDC_REGISTRAR_URL"]; ok {
			t.Fatalf("up %d: .env.app's OIDC_REGISTRAR_URL reached an app with SSO off: %v", i, env)
		}
		if env["MINE"] != "kept" || env["OIDC_TYPED_BY_HAND"] != "kept" {
			t.Fatalf("up %d: a variable of the app's own was dropped: %v", i, env)
		}
	}
	if posts.Load() != 0 || len(*reports) != 0 {
		t.Fatalf("posts = %d, reports = %v", posts.Load(), *reports)
	}
	if st, _ := oidcprov.LoadState(dir); st != nil {
		t.Fatal("a state was written")
	}

	// Back on: the next up registers.
	if err := oidcprov.SetOff(dir, false); err != nil {
		t.Fatal(err)
	}
	if env := syncAndConverge(t, cfg, dir); env["OIDC_CLIENT_ID"] != "immich" || posts.Load() != 1 {
		t.Fatalf("on: %v, posts %d", env, posts.Load())
	}
}

// A provider with an internal address (Dex on a Yundera box) gives every
// provisioned app OIDC_INTERNAL_ISSUER_URL, so a store gate's back channel stays on
// the box; dropped from the setting, it leaves the app — unless the deployment hands
// it to every app through .env.app, which is not Maison's to remove.
func TestOIDCInternalIssuerFollowsTheProvider(t *testing.T) {
	cfg, dir, _, _, _ := oidcApp(t)
	withInternal := cfg.OIDC
	cfg.OIDC = func() oidcprov.Provider {
		p := withInternal()
		p.InternalIssuer = "http://dex:5556"
		return p
	}
	env := syncAndConverge(t, cfg, dir)
	if env[oidcprov.VarInternalIssuer] != "http://dex:5556" || env[oidcprov.VarIssuer] != "https://auth.box.example" {
		t.Fatalf("with an internal issuer: %v", env)
	}

	cfg.OIDC = withInternal
	if env := syncAndConverge(t, cfg, dir); env[oidcprov.VarInternalIssuer] != "" {
		t.Fatalf("a dropped internal issuer stayed: %q", env[oidcprov.VarInternalIssuer])
	}

	if err := envinject.EnsureVars(appenv.Path(cfg), map[string]string{oidcprov.VarInternalIssuer: "http://idp.lan:8080"}); err != nil {
		t.Fatal(err)
	}
	if env := syncAndConverge(t, cfg, dir); env[oidcprov.VarInternalIssuer] != "http://idp.lan:8080" {
		t.Fatalf("the deployment's internal issuer was removed: %q", env[oidcprov.VarInternalIssuer])
	}
}

func TestOIDCOffKeysIncludeTheInternalIssuer(t *testing.T) {
	cfg, _, _, _, _ := oidcApp(t)
	for _, k := range OIDCOffKeys(cfg) {
		if k == oidcprov.VarInternalIssuer {
			return
		}
	}
	t.Fatalf("OIDCOffKeys = %v, want %s in it", OIDCOffKeys(cfg), oidcprov.VarInternalIssuer)
}
