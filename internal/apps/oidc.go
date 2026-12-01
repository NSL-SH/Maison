package apps

import (
	"os"
	"path/filepath"

	"github.com/yundera/maison/internal/composefile"
	"github.com/yundera/maison/internal/envinject"
	"github.com/yundera/maison/internal/oidcprov"
)

// OIDCInfo is the app's single sign-on as the SSO panel shows it: where the app
// signs in, with which client, and the URIs registered for it — or, in mode
// manual, the ones the operator has to register at the provider by hand. Nothing
// secret: the client secret stays in the .env.
type OIDCInfo struct {
	// Mode is the managed setting's: dcr, manual or none.
	Mode                   string   `json:"mode"`
	Issuer                 string   `json:"issuer,omitempty"`
	ClientID               string   `json:"client_id,omitempty"`
	RedirectURIs           []string `json:"redirect_uris,omitempty"`
	PostLogoutRedirectURIs []string `json:"post_logout_redirect_uris,omitempty"`
	BackchannelLogoutURI   string   `json:"backchannel_logout_uri,omitempty"`
	// Problem says why there are no URIs yet (no address, no callback).
	Problem string `json:"problem,omitempty"`
	// Off says the owner turned single sign-on off for this app (Settings › Single
	// sign-on): it gets no client and no OIDC_* whatever the mode.
	Off bool `json:"sso_off,omitempty"`
}

// OIDCInfo describes a managed app's OIDC client. os.ErrNotExist when the app is
// not managed or declares no oidc block.
func (r *Registry) OIDCInfo(id string) (OIDCInfo, error) {
	dir, ca, err := r.mergedApp(id)
	if err != nil {
		return OIDCInfo{}, err
	}
	if ca == nil || ca.OIDC == nil {
		return OIDCInfo{}, os.ErrNotExist
	}
	p := r.cfg.OIDCProvider()
	info := OIDCInfo{Mode: p.Mode, Off: oidcprov.IsOff(dir)}
	if !p.Enabled() || info.Off {
		return info, nil
	}
	info.Issuer = p.Issuer
	raw, _ := os.ReadFile(filepath.Join(dir, ".env"))
	env := envinject.EnvFileVars(raw)
	info.ClientID = env[oidcprov.VarClientID]
	host, hosts := "", []string(nil)
	if b, err := os.ReadFile(filepath.Join(dir, "docker-compose.yml")); err == nil {
		if f, err := composefile.Parse(b); err == nil {
			_, host = f.MainService(ca)
			hosts = f.Hosts()
		}
	}
	m, err := oidcprov.BuildMetadata(p, oidcprov.App{
		ID:    id,
		URLs:  oidcprov.SplitURLs(env["APP_URLS"]),
		Host:  host,
		Hosts: hosts,
		Spec:  ca.OIDC,
	})
	if err != nil {
		info.Problem = err.Error()
		return info, nil
	}
	info.RedirectURIs = m.RedirectURIs
	info.PostLogoutRedirectURIs = m.PostLogoutRedirectURIs
	info.BackchannelLogoutURI = m.BackchannelLogoutURI
	return info, nil
}
