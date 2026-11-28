package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/yundera/maison/internal/appenv"
	"github.com/yundera/maison/internal/config"
	"github.com/yundera/maison/internal/envinject"
	"github.com/yundera/maison/internal/oidcprov"
)

// switchIDP is a minimal RFC 7591 / 7592 provider: POST /reg issues c1, c2, …;
// DELETE /clients/{id} deletes one, unless refuseDelete is set.
type switchIDP struct {
	mu           sync.Mutex
	n            int
	calls        []string
	refuseDelete bool
}

func (f *switchIDP) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func newSwitchRegistry(t *testing.T) (*Registry, *switchIDP, string, *[]string) {
	t.Helper()
	f := &switchIDP{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/reg":
			f.n++
			id := fmt.Sprintf("c%d", f.n)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"client_id": id, "client_secret": "secret-" + id,
				"registration_client_uri": "http://" + r.Host + "/clients/" + id, "registration_access_token": "rat-" + id,
			})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/clients/"):
			if f.refuseDelete {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	cfg := config.Config{DataRoot: t.TempDir()}
	cfg.OIDC = func() oidcprov.Provider {
		return oidcprov.Provider{Mode: oidcprov.ModeDCR, RegistrationEndpoint: srv.URL + "/reg", Issuer: "https://auth.box.example", Token: "tok"}
	}
	r := New(cfg, nil)
	restarts := &[]string{}
	r.restartHook = func(_ context.Context, id string) (bool, error) {
		*restarts = append(*restarts, id)
		return true, nil
	}
	dir := seedCredentialsApp(t, r, "immich", oidcBase, "", "APP_URLS=https://immich-box.example\nKEEP=me\n")
	return r, f, dir, restarts
}

func envOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	return envinject.EnvFileVars(b)
}

func TestOIDCOffAndOn(t *testing.T) {
	r, idp, dir, restarts := newSwitchRegistry(t)
	ctx := context.Background()

	if _, err := r.OIDCResync(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	if env := envOf(t, dir); env[oidcprov.VarClientID] != "c1" {
		t.Fatalf("env = %v", env)
	}
	// The live client cannot be removed bare: that is the off switch's job.
	if _, err := r.OIDCRemove(ctx, "immich"); !errors.Is(err, ErrOIDCLive) {
		t.Fatalf("remove of the live client: %v", err)
	}
	*restarts = nil
	// A deployment-wide OIDC_* from .env.app, as appenv.Sync writes it in.
	if err := os.MkdirAll(r.cfg.StateDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(appenv.Path(r.cfg), []byte("OIDC_REGISTRAR_URL=http://registrar\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := envinject.EnsureVars(filepath.Join(dir, ".env"), map[string]string{"OIDC_REGISTRAR_URL": "http://registrar"}); err != nil {
		t.Fatal(err)
	}

	// Off: the client deleted, the state and every OIDC_* gone, the app restarted.
	out, err := r.OIDCOff(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if out.Action != "off" || out.ClientID != "c1" || !out.Restarted || out.Warning != "" || idp.count("DELETE /clients/c1") != 1 {
		t.Fatalf("off = %+v, calls %v", out, idp.calls)
	}
	if len(*restarts) != 1 || (*restarts)[0] != "immich" {
		t.Fatalf("restarts = %v", *restarts)
	}
	env := envOf(t, dir)
	for _, k := range append(oidcprov.Vars, "OIDC_REGISTRAR_URL") {
		if _, ok := env[k]; ok {
			t.Errorf("%s still in the .env: %v", k, env)
		}
	}
	if env["KEEP"] != "me" || env["APP_URLS"] == "" {
		t.Fatalf("off touched the rest of the .env: %v", env)
	}
	if !oidcprov.IsOff(dir) {
		t.Fatal("no opt-out written")
	}
	if st, _ := oidcprov.LoadState(dir); st != nil {
		t.Fatalf("state kept: %+v", st)
	}
	rows := r.OIDCApps()
	if len(rows) != 1 || !rows[0].Off || rows[0].Registered || rows[0].Stale {
		t.Fatalf("rows = %+v", rows)
	}
	if info, err := r.OIDCInfo("immich"); err != nil || !info.Off || info.ClientID != "" {
		t.Fatalf("info = %+v, %v", info, err)
	}

	// While off, the levers that need a client are refused.
	if _, err := r.OIDCResync(ctx, "immich"); !errors.Is(err, ErrOIDCOff) {
		t.Fatalf("resync while off: %v", err)
	}
	if _, err := r.OIDCRotate(ctx, "immich"); !errors.Is(err, ErrOIDCOff) {
		t.Fatalf("rotate while off: %v", err)
	}

	// On: a new client registered, its variables written, the app restarted.
	*restarts = nil
	out, err = r.OIDCOn(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if out.Action != "on" || out.ClientID != "c2" || !out.NewClient || !out.Restarted || len(*restarts) != 1 {
		t.Fatalf("on = %+v, restarts %v", out, *restarts)
	}
	env = envOf(t, dir)
	if env[oidcprov.VarClientID] != "c2" || env[oidcprov.VarClientSecret] != "secret-c2" || env[oidcprov.VarIssuer] != "https://auth.box.example" {
		t.Fatalf("env after on = %v", env)
	}
	if oidcprov.IsOff(dir) {
		t.Fatal("opt-out still there")
	}
	if rows := r.OIDCApps(); rows[0].Off || !rows[0].Registered {
		t.Fatalf("rows after on = %+v", rows)
	}
}

// A provider that refuses the DELETE: the app is off all the same, and the
// registration stays as a stale client that Remove retries.
func TestOIDCOffWithAProviderRefusingTheDelete(t *testing.T) {
	r, idp, dir, _ := newSwitchRegistry(t)
	ctx := context.Background()
	if _, err := r.OIDCResync(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	idp.refuseDelete = true
	out, err := r.OIDCOff(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if out.Warning == "" {
		t.Fatalf("off = %+v", out)
	}
	if env := envOf(t, dir); env[oidcprov.VarClientID] != "" {
		t.Fatalf("env = %v", env)
	}
	if rows := r.OIDCApps(); !rows[0].Off || !rows[0].Registered || !rows[0].Stale {
		t.Fatalf("rows = %+v", rows)
	}
	if _, err := r.OIDCRemove(ctx, "immich"); err == nil {
		t.Fatal("remove succeeded against a refusing provider")
	}
	idp.refuseDelete = false
	if out, err := r.OIDCRemove(ctx, "immich"); err != nil || out.ClientID != "c1" {
		t.Fatalf("remove = %+v, %v", out, err)
	}
	if rows := r.OIDCApps(); !rows[0].Off || rows[0].Registered || rows[0].Stale {
		t.Fatalf("rows after remove = %+v", rows)
	}
	if !oidcprov.IsOff(dir) {
		t.Fatal("remove turned the app back on")
	}
}

// A stopped app is not started by either switch.
func TestOIDCOffLeavesAStoppedAppStopped(t *testing.T) {
	r, _, _, _ := newSwitchRegistry(t)
	r.restartHook = func(context.Context, string) (bool, error) { return false, nil }
	if _, err := r.OIDCResync(context.Background(), "immich"); err != nil {
		t.Fatal(err)
	}
	out, err := r.OIDCOff(context.Background(), "immich")
	if err != nil || out.Restarted {
		t.Fatalf("off = %+v, %v", out, err)
	}
}
