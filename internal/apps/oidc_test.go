package apps

import (
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/yundera/maison/internal/appenv"
	"github.com/yundera/maison/internal/config"
	"github.com/yundera/maison/internal/oidcprov"
)

const oidcBase = `services: {immich: {image: a:1, container_name: immich}}
x-compose-app:
  title: {en_us: Immich}
  oidc:
    callbacks: [/auth/login]
    backchannel_logout: /api/oauth/backchannel-logout
`

const oidcEnv = `APP_URLS=https://immich-box.example,https://immich.box.example
OIDC_ISSUER_URL=https://auth.box.example
OIDC_CLIENT_ID=immich
OIDC_CLIENT_SECRET=s3cret
`

func newOIDCRegistry(t *testing.T, mode string) *Registry {
	t.Helper()
	cfg := config.Config{DataRoot: t.TempDir()}
	cfg.OIDC = func() oidcprov.Provider {
		return oidcprov.Provider{Mode: mode, Issuer: "https://auth.box.example", Backchannel: oidcprov.BackchannelInternal}
	}
	r := New(cfg, nil)
	seedCredentialsApp(t, r, "immich", oidcBase, "", oidcEnv)
	return r
}

func TestOIDCInfo(t *testing.T) {
	r := newOIDCRegistry(t, oidcprov.ModeDCR)
	got, err := r.OIDCInfo("immich")
	if err != nil {
		t.Fatal(err)
	}
	want := OIDCInfo{
		Mode:                 oidcprov.ModeDCR,
		Issuer:               "https://auth.box.example",
		ClientID:             "immich",
		RedirectURIs:         []string{"https://immich-box.example/auth/login", "https://immich.box.example/auth/login"},
		BackchannelLogoutURI: "http://immich/api/oauth/backchannel-logout",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("info = %+v\nwant %+v", got, want)
	}
	seedCredentialsApp(t, r, "plain", "services: {}\nx-compose-app: {title: {en_us: Plain}}\n", "", "")
	if _, err := r.OIDCInfo("plain"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an app without oidc: err = %v", err)
	}
}

func TestEnvPolicyLocksProvisionedOIDC(t *testing.T) {
	for mode, want := range map[string]map[string]string{
		oidcprov.ModeDCR:    {"OIDC_ISSUER_URL": appenv.SourceMaison, "OIDC_CLIENT_ID": appenv.SourceMaison, "OIDC_CLIENT_SECRET": appenv.SourceSecret},
		oidcprov.ModeManual: {"OIDC_ISSUER_URL": appenv.SourceMaison, "OIDC_CLIENT_ID": "", "OIDC_CLIENT_SECRET": ""},
	} {
		r := newOIDCRegistry(t, mode)
		got, err := r.GetEnv("immich")
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range got {
			if w, ok := want[e.Key]; ok && e.Source != w {
				t.Errorf("%s: %s source = %q, want %q", mode, e.Key, e.Source, w)
			}
			if e.Key == "OIDC_CLIENT_SECRET" && (!e.Masked || e.Value != "") {
				t.Errorf("%s: the client secret is not masked: %+v", mode, e)
			}
		}
	}
}

func TestSSOConfiguredByTheManagedSetting(t *testing.T) {
	r := newOIDCRegistry(t, oidcprov.ModeManual)
	if !ssoConfigured(appenv.Load(r.cfg), r.cfg.OIDCProvider()) {
		t.Fatal("mode manual: no SSO")
	}
}
