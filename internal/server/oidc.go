package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/yundera/maison/internal/apps"
	"github.com/yundera/maison/internal/idp"
	"github.com/yundera/maison/internal/oidcprov"
	"github.com/yundera/maison/internal/secrets"
	"github.com/yundera/maison/internal/stackup"
	"github.com/yundera/maison/internal/usersettings"
)

// THE SSO SETTINGS PAGE
//
// Single sign-on for apps with native OpenID Connect, box-wide: the oidc setting
// (managed by the deployment, or the owner's on a box where nobody manages it), a
// live check of the provider, and every app that declares an oidc block with its
// client, its incident and the owner's levers on it (internal/apps/oidcops.go).
//
// Provider-neutral like the rest of the feature: nothing here knows whose identity
// provider it is. The link to where accounts are managed is the setting's
// account_url, when the deployment (or the owner) gave one.

// userOIDCToken is the secret the owner's registration token is stored under, when
// they type one on the SSO page. A deployment managing the setting names its own.
const userOIDCToken = "oidc_registration_token_user"

// oidcView is the SSO page's payload.
type oidcView struct {
	// Mode is the setting's: dcr, manual or none.
	Mode string `json:"mode"`
	// EffectiveMode is what apps get right now: none when a dcr token does not
	// resolve, which the page says.
	EffectiveMode        string `json:"effective_mode"`
	ManagedBy            string `json:"managed_by,omitempty"`
	Issuer               string `json:"issuer,omitempty"`
	DiscoveryURL         string `json:"discovery_url,omitempty"`
	RegistrationEndpoint string `json:"registration_endpoint,omitempty"`
	Backchannel          string `json:"backchannel,omitempty"`
	InternalIssuer       string `json:"internal_issuer,omitempty"`
	// TokenSet says a registration token is configured. Never the token, nor its
	// reference: the page only needs to know whether to ask for one.
	TokenSet   bool   `json:"token_set"`
	AccountURL string `json:"account_url,omitempty"`
	// SignOutURL is where "Sign out" goes (usersettings.OIDC.SignOutURL).
	SignOutURL string       `json:"sign_out_url,omitempty"`
	Apps       []oidcAppRow `json:"apps"`
}

// oidcAppRow is an app of the table with its open app.oidc incident, if any.
type oidcAppRow struct {
	apps.OIDCApp
	Incident *oidcIncidentBrief `json:"incident,omitempty"`
}

type oidcIncidentBrief struct {
	ID     string    `json:"id"`
	Title  string    `json:"title"`
	Detail string    `json:"detail"`
	Since  time.Time `json:"since"`
}

func (s *Server) oidcView() oidcView {
	st := s.settings.Get()
	v := oidcView{Mode: oidcprov.ModeNone, EffectiveMode: s.cfg.OIDCProvider().Mode, Apps: []oidcAppRow{}}
	v.ManagedBy, _ = st.IsManaged("oidc")
	if o := st.OIDC; o != nil {
		v.Mode = o.Mode
		v.Issuer = o.Issuer
		v.DiscoveryURL = oidcprov.Provider{Issuer: o.Issuer}.DiscoveryURL()
		v.RegistrationEndpoint = o.RegistrationEndpoint
		v.Backchannel = o.Backchannel
		v.InternalIssuer = o.InternalIssuer
		v.TokenSet = o.Token != ""
		v.AccountURL = o.AccountURL
		v.SignOutURL = o.SignOutURL
	}
	if v.Mode == "" {
		v.Mode = oidcprov.ModeNone
	}
	if p := s.cfg.OIDCProvider(); p.Builtin {
		// Maison's own provider serves the apps: the setting names none.
		v.Mode = modeBuiltin
		v.EffectiveMode = oidcprov.ModeNone // until the owner exists and the issuer is known
		if p.Mode == oidcprov.ModeDCR {
			v.EffectiveMode = modeBuiltin
		}
		v.Issuer = s.idp.Issuer()
		v.DiscoveryURL = oidcprov.Provider{Issuer: v.Issuer}.DiscoveryURL()
		v.RegistrationEndpoint = ""
		v.Backchannel = oidcprov.BackchannelInternal
		v.TokenSet = false
		v.AccountURL = idp.Prefix + "/account"
		v.SignOutURL = idp.Prefix + "/logout"
	}
	if s.apps == nil {
		return v
	}
	open := map[string]oidcIncidentBrief{}
	if s.incidents != nil {
		for _, inc := range s.incidents.Snapshot().Open {
			open[inc.ID] = oidcIncidentBrief{ID: inc.ID, Title: inc.Title, Detail: inc.Detail, Since: inc.Since}
		}
	}
	for _, a := range s.apps.OIDCApps() {
		row := oidcAppRow{OIDCApp: a}
		if inc, ok := open[stackup.OIDCIncidentID(a.ID)]; ok {
			row.Incident = &inc
		}
		v.Apps = append(v.Apps, row)
	}
	return v
}

// handleGetOIDC is the SSO page's payload.
func (s *Server) handleGetOIDC(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.oidcView())
}

// oidcCheck is the live check of the provider.
type oidcCheck struct {
	Discovery    *oidcprov.Probe `json:"discovery,omitempty"`
	Registration *oidcprov.Probe `json:"registration,omitempty"`
}

// handleCheckOIDC checks, from the box, that the issuer's discovery document
// answers and that the registration endpoint can be reached — without registering
// anything. A setting with nothing to check answers with nothing checked.
func (s *Server) handleCheckOIDC(w http.ResponseWriter, r *http.Request) {
	o := s.settings.Get().OIDC
	var out oidcCheck
	if o == nil || !o.Provisions() {
		writeJSON(w, http.StatusOK, out)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), oidcprov.Timeout)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		d := oidcprov.CheckDiscovery(ctx, o.Issuer)
		out.Discovery = &d
	}()
	if o.Mode == usersettings.OIDCModeDCR {
		reg := oidcprov.CheckRegistration(ctx, o.RegistrationEndpoint)
		out.Registration = &reg
	}
	<-done
	writeJSON(w, http.StatusOK, out)
}

// oidcSettingBody is the owner's edit of the oidc setting. Token is the plain
// registration token: empty keeps the stored one.
type oidcSettingBody struct {
	Mode                 string `json:"mode"`
	RegistrationEndpoint string `json:"registration_endpoint"`
	Issuer               string `json:"issuer"`
	Token                string `json:"token"`
	Backchannel          string `json:"backchannel"`
	InternalIssuer       string `json:"internal_issuer"`
	AccountURL           string `json:"account_url"`
	SignOutURL           string `json:"sign_out_url"`
}

// handlePutOIDC sets the oidc setting on a box where the deployment does not
// manage it (409 where it does). A typed token goes to the secret store and the
// setting keeps its reference; it is never returned. Apps pick the change up on
// their next up, or a re-sync.
func (s *Server) handlePutOIDC(w http.ResponseWriter, r *http.Request) {
	if owner, managed := s.settings.Get().IsManaged("oidc"); managed {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "single sign-on is managed by " + owner})
		return
	}
	var in oidcSettingBody
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	cur := s.settings.Get().OIDC
	curToken := ""
	if cur != nil {
		curToken = cur.Token
	}
	token := strings.TrimSpace(in.Token)
	if _, isRef := secrets.IsRef(token); isRef {
		// A reference the client made up: never point the setting at a secret it
		// has not stored through this page.
		token = ""
	}
	ref := curToken
	if token != "" {
		ref = secrets.Ref(userOIDCToken)
	}
	o := usersettings.OIDC{
		Mode:                 in.Mode,
		RegistrationEndpoint: in.RegistrationEndpoint,
		Issuer:               in.Issuer,
		Token:                ref,
		Backchannel:          in.Backchannel,
		InternalIssuer:       in.InternalIssuer,
		AccountURL:           in.AccountURL,
		SignOutURL:           in.SignOutURL,
	}
	n, err := usersettings.NormalizeOIDC(o)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if token != "" {
		if err := s.secrets.Set(userOIDCToken, token); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}
	if err := s.settings.SetOIDC(&n); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, usersettings.ErrManaged) {
			status = http.StatusConflict
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	// A token the setting no longer uses (mode manual or none) is not kept.
	if n.Token == "" && s.secrets.Has(userOIDCToken) {
		_ = s.secrets.Delete(userOIDCToken)
	}
	writeJSON(w, http.StatusOK, s.oidcView())
}

// handleOIDCAppAction runs one of the owner's levers on an app's client:
// POST /settings/oidc/apps/{id}/{action}, action off, on, resync, rotate or
// remove. It answers with what was done and the page's new payload.
func (s *Server) handleOIDCAppAction(w http.ResponseWriter, r *http.Request) {
	if !s.requireApps(w) {
		return
	}
	id := chi.URLParam(r, "id")
	var (
		out apps.OIDCOutcome
		err error
	)
	switch chi.URLParam(r, "action") {
	case "off":
		out, err = s.apps.OIDCOff(r.Context(), id)
	case "on":
		out, err = s.apps.OIDCOn(r.Context(), id)
	case "resync":
		out, err = s.apps.OIDCResync(r.Context(), id)
	case "rotate":
		out, err = s.apps.OIDCRotate(r.Context(), id)
	case "remove":
		out, err = s.apps.OIDCRemove(r.Context(), id)
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown action"})
		return
	}
	s.answerOIDCAction(w, out, err)
}

type oidcManualBody struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
}

// handlePutOIDCManual stores the client id and secret registered by hand, in mode
// manual. An empty secret keeps the stored one.
func (s *Server) handlePutOIDCManual(w http.ResponseWriter, r *http.Request) {
	if !s.requireApps(w) {
		return
	}
	var in oidcManualBody
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	out, err := s.apps.OIDCSetManual(r.Context(), chi.URLParam(r, "id"), in.ClientID, in.ClientSecret)
	s.answerOIDCAction(w, out, err)
}

func (s *Server) answerOIDCAction(w http.ResponseWriter, out apps.OIDCOutcome, err error) {
	if err != nil {
		status := http.StatusBadGateway // the provider refused, or did not answer
		switch {
		case errors.Is(err, os.ErrNotExist):
			status = http.StatusNotFound
		case errors.Is(err, apps.ErrOIDCMode), errors.Is(err, apps.ErrOIDCOff), errors.Is(err, apps.ErrOIDCLive):
			status = http.StatusConflict
		case errors.Is(err, apps.ErrOIDCInput):
			status = http.StatusBadRequest
		}
		writeJSON(w, status, map[string]any{"error": err.Error(), "outcome": out, "view": s.oidcView()})
		return
	}
	s.broadcastApps()
	writeJSON(w, http.StatusOK, map[string]any{"outcome": out, "view": s.oidcView()})
}

// modeBuiltin is how the SSO page names Maison's own provider. It is not a value
// of the setting: the built-in provider serves the apps whenever the setting
// names no other one (builtin.go).
const modeBuiltin = "builtin"

// sessionView is what the dashboard's chrome needs to know about signing out.
type sessionView struct {
	// SignOutURL is where "Sign out" navigates; empty, the dashboard offers none.
	SignOutURL string `json:"sign_out_url,omitempty"`
	// User is the signed-in owner, with Maison's own sign-in only.
	User string `json:"user,omitempty"`
	// AccountURL is where the owner changes their password, with Maison's own
	// sign-in only.
	AccountURL string `json:"account_url,omitempty"`
}

// handleGetSession tells the dashboard where "Sign out" goes, if anywhere. Without
// MAISON_AUTH=builtin Maison keeps no session of its own: whoever put a sign-in in
// front of it (a gate, an identity provider) says where its sign-out is, in the
// oidc setting. With it, the session is Maison's and so is the sign-out.
func (s *Server) handleGetSession(w http.ResponseWriter, _ *http.Request) {
	var v sessionView
	if s.idp != nil {
		v.SignOutURL = idp.Prefix + "/logout"
		v.AccountURL = idp.Prefix + "/account"
		v.User = s.idp.Status().Owner
		writeJSON(w, http.StatusOK, v)
		return
	}
	if o := s.settings.Get().OIDC; o != nil {
		v.SignOutURL = o.SignOutURL
	}
	writeJSON(w, http.StatusOK, v)
}
