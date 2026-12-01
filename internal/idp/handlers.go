package idp

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// The provider's endpoints, mounted at Prefix on the dashboard origin.

// Handler serves everything under Prefix (mount it with chi's Mount, which strips
// the prefix).
func (p *IdP) Handler() http.Handler {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
			w.Header().Set("Referrer-Policy", "no-referrer")
			next.ServeHTTP(w, r)
		})
	})
	r.Get("/.well-known/openid-configuration", p.handleDiscovery)
	r.Get("/jwks", p.handleJWKS)
	r.Get("/authorize", p.handleAuthorize)
	r.Post("/token", p.handleToken)
	r.Get("/userinfo", p.handleUserinfo)
	r.Post("/userinfo", p.handleUserinfo)
	r.Get("/logout", p.handleLogout)
	r.Post("/logout", p.handleLogout)
	r.Get("/logged-out", p.handleLoggedOut)
	r.Get("/login", p.handleLoginPage)
	r.Post("/login", p.handleLogin)
	r.Get("/setup", p.handleSetupPage)
	r.Post("/setup", p.handleSetup)
	r.Get("/account", p.handleAccountPage)
	r.Post("/account", p.handleAccount)
	return r
}

// BackchannelHandler serves what apps fetch server to server, at the internal
// address they reach Maison on (Config.InternalURL): discovery, keys, token and
// userinfo, mounted like Handler. Not the browser pages: a cookie set on an
// internal name would be one no browser ever sends back.
func (p *IdP) BackchannelHandler() http.Handler {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			next.ServeHTTP(w, r)
		})
	})
	r.Get("/.well-known/openid-configuration", p.handleDiscovery)
	r.Get("/jwks", p.handleJWKS)
	r.Post("/token", p.handleToken)
	r.Get("/userinfo", p.handleUserinfo)
	r.Post("/userinfo", p.handleUserinfo)
	return r
}

// InternalHost is the host[:port] of Config.InternalURL, lower-cased; "" for none.
func (p *IdP) InternalHost() string {
	u, err := url.Parse(p.cfg.InternalURL)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

// --- discovery and keys ------------------------------------------------------

func (p *IdP) handleDiscovery(w http.ResponseWriter, _ *http.Request) {
	iss := p.Issuer()
	if iss == "" {
		writeJSONResp(w, http.StatusServiceUnavailable, map[string]string{"error": "temporarily_unavailable",
			"error_description": "the owner has not signed in yet, so the issuer is not known"})
		return
	}
	writeJSONResp(w, http.StatusOK, map[string]any{
		"issuer":                                         iss,
		"authorization_endpoint":                         iss + "/authorize",
		"token_endpoint":                                 iss + "/token",
		"userinfo_endpoint":                              iss + "/userinfo",
		"jwks_uri":                                       iss + "/jwks",
		"end_session_endpoint":                           iss + "/logout",
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code"},
		"subject_types_supported":                        []string{"public"},
		"id_token_signing_alg_values_supported":          []string{"RS256"},
		"token_endpoint_auth_methods_supported":          []string{"client_secret_basic", "client_secret_post"},
		"code_challenge_methods_supported":               []string{"S256"},
		"scopes_supported":                               []string{"openid", "profile", "email", "groups"},
		"claims_supported":                               []string{"sub", "iss", "aud", "exp", "iat", "auth_time", "nonce", "sid", "preferred_username", "name", "email", "email_verified", "groups"},
		"prompt_values_supported":                        []string{"none", "login"},
		"backchannel_logout_supported":                   true,
		"backchannel_logout_session_supported":           true,
		"authorization_response_iss_parameter_supported": true,
	})
}

func (p *IdP) handleJWKS(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=300")
	writeJSONResp(w, http.StatusOK, p.keys.jwks())
}

// --- authorize ---------------------------------------------------------------

func (p *IdP) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	c := p.client(q.Get("client_id"))
	redirect := q.Get("redirect_uri")
	// Until the client and its redirect URI check out, nothing is sent anywhere:
	// an error goes to the user, not to an address nobody registered.
	if c == nil {
		p.errorPage(w, http.StatusBadRequest, "Unknown application", "This sign-in request names an application this box does not know. Re-sync it from Settings › Single sign-on.")
		return
	}
	if !contains(c.RedirectURIs, redirect) {
		p.errorPage(w, http.StatusBadRequest, "Unexpected return address", "This sign-in request asks to return to an address the application did not register: "+redirect)
		return
	}
	state := q.Get("state")
	fail := func(code, desc string) {
		u, _ := url.Parse(redirect)
		v := u.Query()
		v.Set("error", code)
		if desc != "" {
			v.Set("error_description", desc)
		}
		if state != "" {
			v.Set("state", state)
		}
		v.Set("iss", p.Issuer())
		u.RawQuery = v.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
	}
	if q.Get("response_type") != "code" {
		fail("unsupported_response_type", "only the authorization code flow is supported")
		return
	}
	scopes := strings.Fields(q.Get("scope"))
	if !contains(scopes, "openid") {
		fail("invalid_scope", "the openid scope is required")
		return
	}
	challenge := q.Get("code_challenge")
	if challenge != "" && q.Get("code_challenge_method") != "S256" {
		fail("invalid_request", "only the S256 code challenge method is supported")
		return
	}
	if q.Get("request") != "" || q.Get("request_uri") != "" {
		fail("request_not_supported", "")
		return
	}
	prompts := strings.Fields(q.Get("prompt"))
	sess := p.Session(r)
	fresh := sess == nil || contains(prompts, "login")
	if sess != nil && q.Get("max_age") != "" {
		if n, err := strconv.Atoi(q.Get("max_age")); err == nil && time.Since(sess.AuthTime) > time.Duration(n)*time.Second {
			fresh = true
		}
	}
	if fresh {
		if contains(prompts, "none") {
			fail("login_required", "")
			return
		}
		// Back here once signed in, without the prompt=login that sent us to the
		// form: asked again, it would loop. max_age is then satisfied anyway.
		again := r.URL.Query()
		again.Set("prompt", strings.Join(remove(prompts, "login"), " "))
		if again.Get("prompt") == "" {
			again.Del("prompt")
		}
		p.loginPage(w, r, Prefix+"/authorize?"+again.Encode(), "", c.Name)
		return
	}
	code := randomToken()
	p.mu.Lock()
	now := time.Now()
	for k, ac := range p.codes { // the map stays small: codes live a minute
		if now.After(ac.Expires) {
			delete(p.codes, k)
		}
	}
	p.codes[sha(code)] = &authCode{
		ClientID: c.ID, RedirectURI: redirect, Scope: scopes, Nonce: q.Get("nonce"), Challenge: challenge,
		SID: sess.SID, Sub: sess.Sub, AuthTime: sess.AuthTime, Expires: now.Add(codeTTL),
	}
	p.mu.Unlock()
	p.addClient(sess.IDHash, c.ID)
	u, _ := url.Parse(redirect)
	v := u.Query()
	v.Set("code", code)
	if state != "" {
		v.Set("state", state)
	}
	v.Set("iss", p.Issuer())
	u.RawQuery = v.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

func remove(list []string, v string) []string {
	out := list[:0:0]
	for _, s := range list {
		if s != v {
			out = append(out, s)
		}
	}
	return out
}

// --- token -------------------------------------------------------------------

func tokenError(w http.ResponseWriter, status int, code, desc string) {
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Basic realm="maison"`)
	}
	writeJSONResp(w, status, map[string]string{"error": code, "error_description": desc})
}

func (p *IdP) handleToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		tokenError(w, http.StatusBadRequest, "invalid_request", "unreadable form")
		return
	}
	id, secret, basic := r.BasicAuth()
	if basic {
		// RFC 6749 §2.3.1: both are form-urlencoded inside the Basic header.
		if v, err := url.QueryUnescape(id); err == nil {
			id = v
		}
		if v, err := url.QueryUnescape(secret); err == nil {
			secret = v
		}
	} else {
		id, secret = r.PostFormValue("client_id"), r.PostFormValue("client_secret")
	}
	c := p.client(id)
	if c == nil || secret == "" || !equalHash(c.SecretHash, secret) {
		tokenError(w, http.StatusUnauthorized, "invalid_client", "client authentication failed")
		return
	}
	if gt := r.PostFormValue("grant_type"); gt != "authorization_code" {
		tokenError(w, http.StatusBadRequest, "unsupported_grant_type", "only authorization_code is supported")
		return
	}
	code := r.PostFormValue("code")
	p.mu.Lock()
	ac := p.codes[sha(code)]
	delete(p.codes, sha(code)) // single use, whatever happens next
	owner := p.st.Owner
	var o Owner
	if owner != nil {
		o = *owner
	}
	iss := p.st.Issuer
	p.mu.Unlock()
	switch {
	case ac == nil || time.Now().After(ac.Expires):
		tokenError(w, http.StatusBadRequest, "invalid_grant", "unknown or expired code")
		return
	case ac.ClientID != c.ID:
		tokenError(w, http.StatusBadRequest, "invalid_grant", "the code was issued to another client")
		return
	case ac.RedirectURI != r.PostFormValue("redirect_uri"):
		tokenError(w, http.StatusBadRequest, "invalid_grant", "redirect_uri does not match the authorization request")
		return
	case owner == nil || o.Sub != ac.Sub:
		tokenError(w, http.StatusBadRequest, "invalid_grant", "the account is gone")
		return
	}
	if ac.Challenge != "" {
		v := r.PostFormValue("code_verifier")
		if v == "" || subtle.ConstantTimeCompare([]byte(s256(v)), []byte(ac.Challenge)) != 1 {
			tokenError(w, http.StatusBadRequest, "invalid_grant", "code_verifier does not match")
			return
		}
	}
	now := time.Now()
	exp := now.Add(tokenTTL)
	idClaims := map[string]any{
		"iss": iss, "sub": o.Sub, "aud": c.ID, "azp": c.ID,
		"iat": now.Unix(), "exp": exp.Unix(), "auth_time": ac.AuthTime.Unix(), "sid": ac.SID,
	}
	if ac.Nonce != "" {
		idClaims["nonce"] = ac.Nonce
	}
	for k, v := range profileClaims(&o, ac.Scope) {
		idClaims[k] = v
	}
	idToken, err := p.keys.sign("JWT", idClaims)
	if err != nil {
		tokenError(w, http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	access, err := p.keys.sign("at+jwt", map[string]any{
		"iss": iss, "sub": o.Sub, "aud": c.ID, "client_id": c.ID,
		"iat": now.Unix(), "exp": exp.Unix(), "jti": randomHex(16), "sid": ac.SID,
		"scope": strings.Join(ac.Scope, " "),
	})
	if err != nil {
		tokenError(w, http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	w.Header().Set("Pragma", "no-cache")
	writeJSONResp(w, http.StatusOK, map[string]any{
		"access_token": access,
		"token_type":   "Bearer",
		"expires_in":   int(tokenTTL / time.Second),
		"id_token":     idToken,
		"scope":        strings.Join(ac.Scope, " "),
	})
}

// profileClaims are the owner's claims the scopes ask for.
func profileClaims(o *Owner, scopes []string) map[string]any {
	out := map[string]any{}
	if contains(scopes, "profile") {
		out["preferred_username"] = o.Username
		name := o.Name
		if name == "" {
			name = o.Username
		}
		out["name"] = name
	}
	if contains(scopes, "email") && o.Email != "" {
		out["email"] = o.Email
		// The owner typed it in themselves; there is no one else to verify it for.
		out["email_verified"] = true
	}
	if contains(scopes, "groups") {
		out["groups"] = []string{"admin"}
	}
	return out
}

// --- userinfo ----------------------------------------------------------------

func (p *IdP) handleUserinfo(w http.ResponseWriter, r *http.Request) {
	tok := bearer(r)
	if tok == "" && r.Method == http.MethodPost {
		tok = r.PostFormValue("access_token")
	}
	var claims struct {
		Iss   string `json:"iss"`
		Sub   string `json:"sub"`
		Exp   int64  `json:"exp"`
		Scope string `json:"scope"`
		SID   string `json:"sid"`
	}
	deny := func(desc string) {
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token", error_description="`+desc+`"`)
		writeJSONResp(w, http.StatusUnauthorized, map[string]string{"error": "invalid_token", "error_description": desc})
	}
	if tok == "" || p.keys.verify(tok, &claims) != nil {
		deny("not a valid access token")
		return
	}
	o := p.ownerCopy()
	switch {
	case claims.Iss != p.Issuer():
		deny("issued by another issuer")
		return
	case time.Now().Unix() > claims.Exp:
		deny("expired")
		return
	case o == nil || o.Sub != claims.Sub:
		deny("the account is gone")
		return
	}
	out := profileClaims(o, strings.Fields(claims.Scope))
	out["sub"] = o.Sub
	writeJSONResp(w, http.StatusOK, out)
}

// --- logout ------------------------------------------------------------------

// handleLogout is RP-initiated logout, and the dashboard's own Sign out. The
// browser's session ends, every app it signed into is told over the back channel,
// and the browser goes to the app's registered post-logout address when one is
// asked for and checks out, else to the provider's own signed-out page.
func (p *IdP) handleLogout(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	target := Prefix + "/logged-out"
	if post := r.Form.Get("post_logout_redirect_uri"); post != "" {
		clientID := r.Form.Get("client_id")
		if hint := r.Form.Get("id_token_hint"); hint != "" {
			var claims struct {
				Aud any `json:"aud"`
			}
			// The hint may be long expired: only its signature and audience matter.
			if p.keys.verify(hint, &claims) == nil {
				if aud, ok := claims.Aud.(string); ok && clientID == "" {
					clientID = aud
				}
			}
		}
		if c := p.client(clientID); c != nil && contains(c.PostLogoutRedirectURIs, post) {
			u, _ := url.Parse(post)
			if st := r.Form.Get("state"); st != "" {
				v := u.Query()
				v.Set("state", st)
				u.RawQuery = v.Encode()
			}
			target = u.String()
		}
	}
	p.endSession(w, r)
	http.Redirect(w, r, target, http.StatusFound)
}

func (p *IdP) handleLoggedOut(w http.ResponseWriter, r *http.Request) {
	p.render(w, http.StatusOK, page{Title: "Signed out", Message: "You are signed out of this box and of the apps you opened from it.", Link: "/", LinkText: "Sign in again"})
}

// --- login -------------------------------------------------------------------

// safeContinue keeps a post-login destination on this origin.
func safeContinue(v string) string {
	if v == "" || !strings.HasPrefix(v, "/") || strings.HasPrefix(v, "//") || strings.ContainsAny(v, "\\\r\n") {
		return "/"
	}
	return v
}

func (p *IdP) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if !p.HasOwner() {
		http.Redirect(w, r, Prefix+"/setup", http.StatusFound)
		return
	}
	p.loginPage(w, r, safeContinue(r.URL.Query().Get("continue")), "", "")
}

func (p *IdP) loginPage(w http.ResponseWriter, r *http.Request, cont, errMsg, app string) {
	if !p.HasOwner() {
		http.Redirect(w, r, Prefix+"/setup", http.StatusFound)
		return
	}
	pg := page{Title: "Sign in", Form: "login", Continue: cont, CSRF: csrfToken(w, r), Error: errMsg, Remember: true}
	if app != "" {
		pg.Message = "to continue to " + app
	}
	status := http.StatusOK
	if errMsg != "" {
		status = http.StatusUnauthorized
	}
	p.render(w, status, pg)
}

func (p *IdP) handleLogin(w http.ResponseWriter, r *http.Request) {
	cont := safeContinue(r.PostFormValue("continue"))
	if !csrfOK(r) {
		p.loginPage(w, r, cont, "The form expired. Please try again.", "")
		return
	}
	key := sourceKey(r)
	if d := p.throttle.wait(key); d > 0 {
		p.loginPage(w, r, cont, fmt.Sprintf("Too many failed attempts. Try again in %s.", roundUp(d)), "")
		return
	}
	if p.throttle.busy() {
		time.Sleep(time.Second)
	}
	if !p.authenticate(r.PostFormValue("username"), r.PostFormValue("password")) {
		p.throttle.fail(key)
		p.loginPage(w, r, cont, "Wrong username or password.", "")
		return
	}
	p.throttle.succeed(key)
	p.signedIn(w, r, r.PostFormValue("remember") != "")
	http.Redirect(w, r, cont, http.StatusSeeOther)
}

// signedIn opens the session, and records the issuer from this origin when the
// box had none yet (no MAISON_PUBLIC_URL): the address the owner signs in at is
// the dashboard's.
func (p *IdP) signedIn(w http.ResponseWriter, r *http.Request, remember bool) {
	p.mu.Lock()
	recorded := p.recordIssuer(r)
	if recorded {
		if err := p.saveState(); err != nil {
			p.st.Issuer = ""
			recorded = false
		}
	}
	ready := recorded && p.st.Owner != nil
	p.mu.Unlock()
	p.newSession(w, r, remember)
	if ready {
		p.fireReady(false)
	}
}

func roundUp(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d seconds", int(d.Seconds())+1)
	}
	return fmt.Sprintf("%d minutes", int(d.Minutes())+1)
}

// --- setup -------------------------------------------------------------------

func (p *IdP) handleSetupPage(w http.ResponseWriter, r *http.Request) {
	if p.HasOwner() {
		http.Redirect(w, r, Prefix+"/login", http.StatusFound)
		return
	}
	p.setupPage(w, r, "", "", http.StatusOK)
}

func (p *IdP) setupPage(w http.ResponseWriter, r *http.Request, username, errMsg string, status int) {
	p.render(w, status, page{Title: "Set up this box", Form: "setup", CSRF: csrfToken(w, r), Error: errMsg, Username: username,
		Message: "Create the account that signs in to this dashboard and to the apps it installs.",
		Warning: p.warning()})
}

func (p *IdP) handleSetup(w http.ResponseWriter, r *http.Request) {
	if p.HasOwner() {
		http.Redirect(w, r, Prefix+"/login", http.StatusSeeOther)
		return
	}
	username := strings.TrimSpace(r.PostFormValue("username"))
	if !csrfOK(r) {
		p.setupPage(w, r, username, "The form expired. Please try again.", http.StatusBadRequest)
		return
	}
	key := sourceKey(r)
	if d := p.throttle.wait(key); d > 0 {
		p.setupPage(w, r, username, fmt.Sprintf("Too many failed attempts. Try again in %s.", roundUp(d)), http.StatusTooManyRequests)
		return
	}
	want := normalizeSetupCode(p.SetupCode())
	got := normalizeSetupCode(r.PostFormValue("setup_code"))
	if want == "" || subtle.ConstantTimeCompare([]byte(want), []byte(got)) != 1 {
		p.throttle.fail(key)
		p.setupPage(w, r, username, "That setup code is not right. It is printed in Maison's log (docker logs), and by: maison auth setup-code", http.StatusUnauthorized)
		return
	}
	pw := r.PostFormValue("password")
	if pw != r.PostFormValue("password2") {
		p.setupPage(w, r, username, "The two passwords differ.", http.StatusBadRequest)
		return
	}
	if err := p.SetOwnerPassword(username, pw); err != nil {
		msg := err.Error()
		if !errors.Is(err, ErrInput) {
			msg = "Could not save the account: " + msg
		}
		p.setupPage(w, r, username, msg, http.StatusBadRequest)
		return
	}
	p.throttle.succeed(key)
	p.signedIn(w, r, true)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// --- account -----------------------------------------------------------------

func (p *IdP) handleAccountPage(w http.ResponseWriter, r *http.Request) {
	if p.Session(r) == nil {
		http.Redirect(w, r, Prefix+"/login?continue="+url.QueryEscape(Prefix+"/account"), http.StatusFound)
		return
	}
	p.accountPage(w, r, "", "", http.StatusOK)
}

func (p *IdP) accountPage(w http.ResponseWriter, r *http.Request, errMsg, done string, status int) {
	o := p.ownerCopy()
	if o == nil {
		http.Redirect(w, r, Prefix+"/setup", http.StatusFound)
		return
	}
	p.render(w, status, page{Title: "Account", Form: "account", CSRF: csrfToken(w, r), Error: errMsg, Done: done,
		Username: o.Username, Name: o.Name, Email: o.Email, Link: "/", LinkText: "Back to the dashboard",
		Warning: p.warning()})
}

func (p *IdP) handleAccount(w http.ResponseWriter, r *http.Request) {
	sess := p.Session(r)
	if sess == nil {
		http.Redirect(w, r, Prefix+"/login?continue="+url.QueryEscape(Prefix+"/account"), http.StatusSeeOther)
		return
	}
	if !csrfOK(r) {
		p.accountPage(w, r, "The form expired. Please try again.", "", http.StatusBadRequest)
		return
	}
	switch r.PostFormValue("action") {
	case "profile":
		if err := p.SetProfile(r.PostFormValue("name"), r.PostFormValue("email")); err != nil {
			p.accountPage(w, r, err.Error(), "", http.StatusBadRequest)
			return
		}
		p.accountPage(w, r, "", "Saved.", http.StatusOK)
	case "password":
		key := sourceKey(r)
		if d := p.throttle.wait(key); d > 0 {
			p.accountPage(w, r, fmt.Sprintf("Too many failed attempts. Try again in %s.", roundUp(d)), "", http.StatusTooManyRequests)
			return
		}
		o := p.ownerCopy()
		if o == nil || !p.authenticate(o.Username, r.PostFormValue("current")) {
			p.throttle.fail(key)
			p.accountPage(w, r, "The current password is not right.", "", http.StatusUnauthorized)
			return
		}
		pw := r.PostFormValue("password")
		if pw != r.PostFormValue("password2") {
			p.accountPage(w, r, "The two new passwords differ.", "", http.StatusBadRequest)
			return
		}
		// Every session ends, this one included; a fresh one replaces it.
		if err := p.SetOwnerPassword("", pw); err != nil {
			p.accountPage(w, r, err.Error(), "", http.StatusBadRequest)
			return
		}
		p.throttle.succeed(key)
		p.newSession(w, r, sess.Remember)
		p.accountPage(w, r, "", "Password changed. Every other browser, and every app, has been signed out.", http.StatusOK)
	default:
		p.accountPage(w, r, "Unknown action.", "", http.StatusBadRequest)
	}
}
