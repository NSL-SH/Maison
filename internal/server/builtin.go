package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/yundera/maison/internal/apps"
	"github.com/yundera/maison/internal/config"
	"github.com/yundera/maison/internal/idp"
	"github.com/yundera/maison/internal/incident"
	"github.com/yundera/maison/internal/oidcprov"
	"github.com/yundera/maison/internal/routing"
)

// MAISON'S OWN SIGN-IN (MAISON_AUTH=builtin)
//
// A standalone box has no gate in front of Maison and no identity provider. With
// MAISON_AUTH=builtin, Maison is both: internal/idp signs the owner in, guards the
// dashboard with that session, and is the OpenID Connect provider every app with
// an oidc block gets its client at — unless the oidc setting names another one,
// which then serves the apps (the dashboard keeps the built-in sign-in).
//
// The apps' clients are registered by the very code that registers them at Dex
// (internal/oidcprov, mode dcr), against the provider's registration endpoint
// served in process: so the SSO page's levers work unchanged.
//
// See docs/standalone-oidc-study.md.

// newBuiltinIdP opens the provider. A provider that cannot open its state is fatal:
// running on with the dashboard unguarded would be the one wrong answer.
func newBuiltinIdP(cfg config.Config) *idp.IdP {
	p, err := idp.New(idp.Config{
		Dir:         filepath.Join(cfg.StateDir(), "idp"),
		PublicURL:   cfg.PublicURL,
		InternalURL: cfg.InternalURL,
	})
	if err != nil {
		log.Fatalf("auth: MAISON_AUTH=builtin, but the built-in sign-in cannot start: %v", err)
	}
	oidcprov.SetLocal(idp.RegistrationHost, p.RegistrationHandler(), p.InternalIssuer())
	return p
}

// builtinProvider is the built-in provider as oidcprov sees it: a dcr provider
// whose registration endpoint is in process. Nothing provisions before the owner
// exists and the issuer is known.
func builtinProvider(p *idp.IdP) oidcprov.Provider {
	if p == nil || !p.Ready() {
		return oidcprov.Provider{Mode: oidcprov.ModeNone, Builtin: true}
	}
	return oidcprov.Provider{
		Mode:                 oidcprov.ModeDCR,
		RegistrationEndpoint: idp.RegistrationEndpoint,
		Issuer:               p.Issuer(),
		Token:                p.RegistrationToken(),
		Backchannel:          oidcprov.BackchannelInternal,
		InternalIssuer:       p.InternalIssuer(),
		Builtin:              true,
	}
}

// startBuiltin hooks the provider into the rest of the server, once s exists.
func (s *Server) startBuiltin() {
	if s.idp == nil {
		return
	}
	if s.gateAuth.Enabled() {
		log.Printf("auth: MAISON_AUTH=builtin and IDENTITY_ASSERTION_SECRET are both set — the built-in sign-in guards the dashboard, the gate's assertion is not checked")
		s.gateAuth.Secret = nil
	}
	log.Printf("auth: built-in sign-in — /api and /ws require the owner's session")
	s.idp.SetHooks(s.resyncOIDCApps, s.sharedCookieWarning)
	go s.watchSharedCookies(context.Background())
}

// resyncOIDCApps registers every app that asks for single sign-on at the built-in
// provider, once it can serve them (the owner just set up, the issuer just
// recorded): apps installed before that came up without a client.
func (s *Server) resyncOIDCApps() {
	if s.apps == nil {
		return
	}
	for _, a := range s.apps.OIDCApps() {
		if a.Off || a.Problem != "" {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		if _, err := s.apps.OIDCResync(ctx, a.ID); err != nil && !errors.Is(err, apps.ErrOIDCMode) {
			log.Printf("auth: registering %s at the built-in provider: %v", a.ID, err)
		}
		cancel()
	}
	s.broadcastApps()
}

// builtinGate guards the dashboard origin with the owner's session. It reports
// whether the request is signed in and whether it may proceed; when it may not, it
// has answered: a navigation goes to the setup or sign-in page, anything else gets
// a 401.
func (s *Server) builtinGate(w http.ResponseWriter, r *http.Request) (authed, proceed bool) {
	path := r.URL.Path
	if s.idp.Session(r) != nil {
		return true, true
	}
	if builtinOpen(path) {
		return false, true
	}
	api := path == "/ws" || path == "/api" || strings.HasPrefix(path, "/api/")
	target := idp.Prefix + "/setup"
	if s.idp.HasOwner() {
		// Back to the page after signing in; an API call returns to the dashboard.
		cont := "/"
		if !api {
			cont = path
			if r.URL.RawQuery != "" {
				cont += "?" + r.URL.RawQuery
			}
		}
		target = idp.Prefix + "/login?continue=" + url.QueryEscape(cont)
	}
	if !api && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		http.Redirect(w, r, target, http.StatusFound)
		return false, false
	}
	writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated: sign in first", "sign_in": target})
	return false, false
}

// builtinOpen lists what the dashboard origin serves without a session: the
// provider itself, the liveness probe, and stateless files (the same list the
// gate's assertion exempts, see requireGate).
func builtinOpen(path string) bool {
	switch path {
	case "/ping", "/sw.js", "/manifest.webmanifest", "/offline.html", "/favicon.ico":
		return true
	}
	return path == idp.Prefix || strings.HasPrefix(path, idp.Prefix+"/") || strings.HasPrefix(path, "/assets/")
}

// --- ports mode: one cookie for every app -------------------------------------

const sharedCookieIncident = "auth.shared-cookies"

// sharedCookies reports whether the box's apps share the dashboard's host name:
// routing in ports mode, where browsers send the sign-in cookie to every port.
func (s *Server) sharedCookies() bool {
	return s.idp != nil && s.cfg.Routing != nil && s.cfg.Routing().Renderer == routing.Ports
}

const sharedCookieText = "This box has no domain, so every app is served on a port of the dashboard's own address. Browsers send the sign-in cookie to every port, so an app could reuse the owner's sign-in to act on this dashboard. Give the box a domain (Settings › Routing) or connect an external identity provider to remove the risk."

func (s *Server) sharedCookieWarning() string {
	if s.sharedCookies() {
		return sharedCookieText
	}
	return ""
}

// watchSharedCookies keeps the auth.shared-cookies incident in line with the
// routing setting, which the owner or the deployment changes at runtime.
func (s *Server) watchSharedCookies(ctx context.Context) {
	logged := false
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		if s.sharedCookies() {
			if !logged {
				log.Printf("auth: %s", sharedCookieText)
				logged = true
			}
			s.incidents.Report(incident.Report{
				ID: sharedCookieIncident, Kind: incident.KindAuthSharedCookies, Severity: incident.Warning,
				Title:  "Apps share the dashboard's sign-in cookie",
				Detail: sharedCookieText,
			})
		} else {
			logged = false
			s.incidents.Resolve(sharedCookieIncident)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// --- admin socket: `maison auth …` --------------------------------------------

func (s *Server) requireIdP(w http.ResponseWriter) bool {
	if s.idp == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "the built-in sign-in is off (MAISON_AUTH is not builtin)"})
		return false
	}
	return true
}

func (s *Server) handleAdminAuthStatus(w http.ResponseWriter, _ *http.Request) {
	if s.requireIdP(w) {
		writeJSON(w, http.StatusOK, s.idp.Status())
	}
}

func (s *Server) handleAdminSetupCode(w http.ResponseWriter, _ *http.Request) {
	if !s.requireIdP(w) {
		return
	}
	code := s.idp.SetupCode()
	if code == "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "the owner account exists already: there is no setup code (use maison auth password to reset the password)"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"setup_code": code})
}

func (s *Server) handleAdminOwnerPassword(w http.ResponseWriter, r *http.Request) {
	if !s.requireIdP(w) {
		return
	}
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &in); err != nil {
		adminError(w, http.StatusBadRequest, err)
		return
	}
	if err := s.idp.SetOwnerPassword(in.Username, in.Password); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, idp.ErrInput) {
			status = http.StatusBadRequest
		}
		adminError(w, status, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "password set; every session was signed out", "owner": s.idp.Status().Owner})
}

func (s *Server) handleAdminIssuer(w http.ResponseWriter, r *http.Request) {
	if !s.requireIdP(w) {
		return
	}
	var in struct {
		URL string `json:"url"`
	}
	if err := decodeJSON(r, &in); err != nil {
		adminError(w, http.StatusBadRequest, err)
		return
	}
	iss, err := s.idp.SetIssuer(in.URL)
	if err != nil {
		adminError(w, http.StatusBadRequest, err)
		return
	}
	// Every app reads its issuer from its .env: re-sync brings each one up again
	// with the new one (same client, same secret).
	go s.resyncOIDCApps()
	writeJSON(w, http.StatusOK, map[string]string{"issuer": iss, "status": "apps with single sign-on are being re-synced"})
}

func (s *Server) handleAdminSignOutAll(w http.ResponseWriter, _ *http.Request) {
	if s.requireIdP(w) {
		writeJSON(w, http.StatusOK, map[string]int{"signed_out": s.idp.EndAll()})
	}
}

// decodeJSON reads a small JSON body, refusing unknown fields.
func decodeJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// builtinInternal is the provider's server-to-server half, for apps that reach
// Maison at its internal address (MAISON_INTERNAL_URL): nil without the built-in
// sign-in.
func (s *Server) builtinInternal() http.Handler {
	if s.idp == nil || s.idp.InternalHost() == "" {
		return nil
	}
	return http.StripPrefix(idp.Prefix, s.idp.BackchannelHandler())
}

// isInternalIdPRequest reports whether r is an app calling the built-in provider at
// Maison's internal address: that host (with or without its port), under /oidc/.
func (s *Server) isInternalIdPRequest(r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, idp.Prefix+"/") {
		return false
	}
	want := s.idp.InternalHost()
	host := strings.ToLower(r.Host)
	return host == want || hostOnly(host) == hostOnly(want)
}
