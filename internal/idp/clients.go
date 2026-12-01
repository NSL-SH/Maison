package idp

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// Client registration, RFC 7591 / 7592, for internal/oidcprov only.
//
// This handler is NEVER mounted on the network. oidcprov's HTTP client dispatches
// requests for RegistrationHost straight to it (oidcprov.SetLocal), so the same
// code that registers apps at Dex registers them here, and the SSO page's levers
// (off, on, re-sync, rotate, remove) work unchanged.

// regMetadata is the client metadata oidcprov sends.
type regMetadata struct {
	ClientID               string   `json:"client_id,omitempty"`
	ClientName             string   `json:"client_name"`
	RedirectURIs           []string `json:"redirect_uris"`
	PostLogoutRedirectURIs []string `json:"post_logout_redirect_uris,omitempty"`
	BackchannelLogoutURI   string   `json:"backchannel_logout_uri,omitempty"`
	Scope                  string   `json:"scope,omitempty"`
}

type regAnswer struct {
	ClientID                string   `json:"client_id"`
	ClientSecret            string   `json:"client_secret,omitempty"`
	ClientIDIssuedAt        int64    `json:"client_id_issued_at"`
	ClientSecretExpiresAt   int64    `json:"client_secret_expires_at"`
	RegistrationClientURI   string   `json:"registration_client_uri"`
	RegistrationAccessToken string   `json:"registration_access_token,omitempty"`
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	PostLogoutRedirectURIs  []string `json:"post_logout_redirect_uris,omitempty"`
	BackchannelLogoutURI    string   `json:"backchannel_logout_uri,omitempty"`
	Scope                   string   `json:"scope,omitempty"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
}

// RegistrationHandler serves the in-process registration endpoint.
//
// The request arrives with the context of whatever Maison was doing — usually an
// HTTP request of its own (an app's start, the SSO page's off switch), which carries
// chi's routing context. A chi router handed a request that already has one treats
// itself as a sub-router and routes by the OUTER request's remaining path and method
// (a 404, or a 405 for the DELETE inside a POST). So the routing context is cleared
// first: this is a request of its own, not a continuation of that one.
func (p *IdP) RegistrationHandler() http.Handler {
	r := chi.NewRouter()
	r.Post(Prefix+"/register", p.handleRegister)
	r.Get(Prefix+"/register/{id}", p.handleReadClient)
	r.Put(Prefix+"/register/{id}", p.handleUpdateClient)
	r.Delete(Prefix+"/register/{id}", p.handleDeleteClient)
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.ServeHTTP(w, req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, nil)))
	})
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

func regError(w http.ResponseWriter, status int, code, desc string) {
	writeJSONResp(w, status, map[string]string{"error": code, "error_description": desc})
}

func (p *IdP) handleRegister(w http.ResponseWriter, r *http.Request) {
	tok := bearer(r)
	if tok == "" || !equalHash(sha(p.RegistrationToken()), tok) {
		regError(w, http.StatusUnauthorized, "invalid_token", "a valid initial access token is required")
		return
	}
	m, ok := readMetadata(w, r)
	if !ok {
		return
	}
	c := &Client{ID: "maison-" + randomHex(8), Created: time.Now().UTC()}
	secret, rat := randomToken(), randomToken()
	c.SecretHash, c.RATHash = sha(secret), sha(rat)
	apply(c, m)
	p.mu.Lock()
	p.st.Clients[c.ID] = c
	err := p.saveState()
	p.mu.Unlock()
	if err != nil {
		regError(w, http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	writeJSONResp(w, http.StatusCreated, answer(c, secret, rat))
}

// clientFor authenticates a RFC 7592 call: the client named in the path, with its
// registration access token.
func (p *IdP) clientFor(w http.ResponseWriter, r *http.Request) *Client {
	id := chi.URLParam(r, "id")
	tok := bearer(r)
	p.mu.Lock()
	c := p.st.Clients[id]
	p.mu.Unlock()
	if c == nil || tok == "" || !equalHash(c.RATHash, tok) {
		// The same answer for an unknown client and a wrong token, as RFC 7592 asks.
		regError(w, http.StatusUnauthorized, "invalid_token", "unknown client or registration access token")
		return nil
	}
	return c
}

func (p *IdP) handleReadClient(w http.ResponseWriter, r *http.Request) {
	if c := p.clientFor(w, r); c != nil {
		writeJSONResp(w, http.StatusOK, answer(c, "", ""))
	}
}

func (p *IdP) handleUpdateClient(w http.ResponseWriter, r *http.Request) {
	c := p.clientFor(w, r)
	if c == nil {
		return
	}
	m, ok := readMetadata(w, r)
	if !ok {
		return
	}
	if m.ClientID != "" && m.ClientID != c.ID {
		regError(w, http.StatusBadRequest, "invalid_client_metadata", "client_id does not match")
		return
	}
	p.mu.Lock()
	apply(c, m)
	err := p.saveState()
	p.mu.Unlock()
	if err != nil {
		regError(w, http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	// The secret and the RAT stay as they are: oidcprov keeps the ones it has.
	writeJSONResp(w, http.StatusOK, answer(c, "", ""))
}

func (p *IdP) handleDeleteClient(w http.ResponseWriter, r *http.Request) {
	c := p.clientFor(w, r)
	if c == nil {
		return
	}
	p.mu.Lock()
	delete(p.st.Clients, c.ID)
	err := p.saveState()
	p.mu.Unlock()
	if err != nil {
		regError(w, http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func readMetadata(w http.ResponseWriter, r *http.Request) (regMetadata, bool) {
	var m regMetadata
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&m); err != nil {
		regError(w, http.StatusBadRequest, "invalid_client_metadata", "the body is not JSON")
		return m, false
	}
	if len(m.RedirectURIs) == 0 {
		regError(w, http.StatusBadRequest, "invalid_redirect_uri", "at least one redirect_uri is required")
		return m, false
	}
	for _, u := range append(append([]string{}, m.RedirectURIs...), m.PostLogoutRedirectURIs...) {
		if !absoluteHTTP(u) {
			regError(w, http.StatusBadRequest, "invalid_redirect_uri", u+" is not an absolute http(s) URL")
			return m, false
		}
	}
	if m.BackchannelLogoutURI != "" && !absoluteHTTP(m.BackchannelLogoutURI) {
		regError(w, http.StatusBadRequest, "invalid_client_metadata", "backchannel_logout_uri is not an absolute http(s) URL")
		return m, false
	}
	return m, true
}

func absoluteHTTP(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.Fragment == ""
}

func apply(c *Client, m regMetadata) {
	c.Name = m.ClientName
	c.RedirectURIs = m.RedirectURIs
	c.PostLogoutRedirectURIs = m.PostLogoutRedirectURIs
	c.BackchannelLogoutURI = m.BackchannelLogoutURI
	c.Scope = m.Scope
}

func answer(c *Client, secret, rat string) regAnswer {
	return regAnswer{
		ClientID:                c.ID,
		ClientSecret:            secret,
		ClientIDIssuedAt:        c.Created.Unix(),
		RegistrationClientURI:   RegistrationEndpoint + "/" + c.ID,
		RegistrationAccessToken: rat,
		ClientName:              c.Name,
		RedirectURIs:            c.RedirectURIs,
		PostLogoutRedirectURIs:  c.PostLogoutRedirectURIs,
		BackchannelLogoutURI:    c.BackchannelLogoutURI,
		Scope:                   c.Scope,
		TokenEndpointAuthMethod: "client_secret_basic",
		GrantTypes:              []string{"authorization_code"},
		ResponseTypes:           []string{"code"},
	}
}

// client returns a copy of a registered client, or nil.
func (p *IdP) client(id string) *Client {
	p.mu.Lock()
	defer p.mu.Unlock()
	c := p.st.Clients[id]
	if c == nil {
		return nil
	}
	cp := *c
	return &cp
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// --- back-channel logout -----------------------------------------------------

const backchannelEvent = "http://schemas.openid.net/event/backchannel-logout"

// backchannel tells every app the ended sessions signed into that they are over
// (OpenID Connect Back-Channel Logout 1.0), in the background and best-effort: an
// app that does not answer keeps its own session until it expires, which is what
// happens without the feature at all.
func (p *IdP) backchannel(ended []*Session) {
	type target struct {
		uri, clientID, sid, sub string
	}
	var targets []target
	p.mu.Lock()
	iss := p.st.Issuer
	for _, s := range ended {
		for _, id := range s.Clients {
			if c := p.st.Clients[id]; c != nil && c.BackchannelLogoutURI != "" {
				targets = append(targets, target{c.BackchannelLogoutURI, c.ID, s.SID, s.Sub})
			}
		}
	}
	p.mu.Unlock()
	if len(targets) == 0 || iss == "" {
		return
	}
	go func() {
		for _, t := range targets {
			now := time.Now()
			tok, err := p.keys.sign("logout+jwt", map[string]any{
				"iss":    iss,
				"aud":    t.clientID,
				"iat":    now.Unix(),
				"exp":    now.Add(2 * time.Minute).Unix(),
				"jti":    randomHex(16),
				"sid":    t.sid,
				"sub":    t.sub,
				"events": map[string]any{backchannelEvent: map[string]any{}},
			})
			if err != nil {
				log.Printf("idp: back-channel logout for %s: %v", t.clientID, err)
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			form := url.Values{"logout_token": {tok}}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.uri, strings.NewReader(form.Encode()))
			if err != nil {
				cancel()
				continue
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			resp, err := p.httpc.Do(req)
			if err != nil {
				log.Printf("idp: back-channel logout for %s (%s): %v", t.clientID, t.uri, err)
			} else {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
				resp.Body.Close()
				if resp.StatusCode/100 != 2 {
					log.Printf("idp: back-channel logout for %s (%s): %s", t.clientID, t.uri, resp.Status)
				}
			}
			cancel()
		}
	}()
}

func writeJSONResp(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
