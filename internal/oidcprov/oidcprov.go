// Package oidcprov gives an app with native OpenID Connect a client of its own at
// the deployment's identity provider, and the standard variables to use it.
//
// An app asks for one by declaring an `oidc` block (xcomposeapp.OIDC): callback
// paths, post-logout paths, a back-channel logout path and scopes. The deployment
// offers one through the managed `oidc` setting (usersettings.OIDC). When both are
// there, every up of the app calls Ensure, and the app's .env gets
//
//	OIDC_ISSUER_URL      the provider's issuer
//	OIDC_DISCOVERY_URL   its /.well-known/openid-configuration
//	OIDC_CLIENT_ID       the app's client
//	OIDC_CLIENT_SECRET   its secret
//
// Maison knows nothing of the provider beyond standards, so the same code serves
// Keycloak, Zitadel, or a front for Dex:
//
//   - mode dcr registers with RFC 7591 (Dynamic Client Registration) at the
//     setting's registration endpoint, authenticated by its initial access token,
//     and keeps the client current with RFC 7592: a PUT on the client's
//     registration_client_uri, with its registration access token (RAT), whenever
//     the metadata changes — a new domain is a new redirect URI. The RAT the
//     provider returns is kept, since Keycloak and Zitadel rotate it on each PUT.
//     A PUT the provider refuses with 401 or 404 means it lost the client, and a
//     fresh POST follows. Uninstall sends the RFC 7592 DELETE (Delete).
//   - mode manual is for a provider without RFC 7591 (Authentik): only the issuer
//     is written, and the operator registers the client by hand from the redirect
//     URIs Maison shows and types its id and secret into the app's env editor.
//
// What Maison keeps of a registration is in <appDir>/.oidc.json (State, 0600): the
// client id, the registration_client_uri, the RAT and a hash of the metadata last
// sent. The client secret lives in the app's .env, where the app reads it, masked
// and locked in the editor like a declared secret.
package oidcprov

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yundera/maison/internal/brand"
	"github.com/yundera/maison/internal/xcomposeapp"
)

// Modes and back-channel choices, as the managed setting spells them.
const (
	ModeNone   = "none"
	ModeDCR    = "dcr"
	ModeManual = "manual"

	BackchannelInternal = "internal"
	BackchannelPublic   = "public"
	BackchannelOff      = "off"
)

// The variables Maison writes into the app's .env.
const (
	VarIssuer       = "OIDC_ISSUER_URL"
	VarDiscovery    = "OIDC_DISCOVERY_URL"
	VarClientID     = "OIDC_CLIENT_ID"
	VarClientSecret = "OIDC_CLIENT_SECRET"
	// VarInternalIssuer is written only for a provider with an internal address
	// (Provider.InternalIssuer). AppShield and other apps fetch discovery, keys and
	// tokens there while sending the browser to the public issuer, so signing in
	// does not depend on the box reaching its own public address.
	VarInternalIssuer = "OIDC_INTERNAL_ISSUER_URL"
)

// Vars lists them, in a stable order.
var Vars = []string{VarIssuer, VarDiscovery, VarClientID, VarClientSecret}

// StateFile is where a registration is remembered, in the app's folder.
const StateFile = ".oidc.json"

// OffFile is the owner's opt-out, in the app's folder: while it exists the app gets
// no client and no OIDC_* (see IsOff). It lives with the app, so it survives an
// update, a restart and a restore of a backup of the folder; an uninstall takes it
// with the folder, and a fresh install of the same app starts with single sign-on
// on. Its content is informational (when it was written); only its presence counts.
const OffFile = ".oidc-off"

// IsOff reports whether the owner turned single sign-on off for the app in dir.
func IsOff(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, OffFile))
	return err == nil
}

// SetOff writes or removes the app's opt-out (OffFile).
func SetOff(dir string, off bool) error {
	path := filepath.Join(dir, OffFile)
	if !off {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	b := []byte("single sign-on turned off for this app by its owner on " + time.Now().UTC().Format(time.RFC3339) + "\n")
	return os.WriteFile(path, b, 0o644)
}

// Timeout bounds one call to the provider. It runs on an app's up, which must not
// hang on a provider that does not answer.
const Timeout = 15 * time.Second

// maxResponse caps what is read of a provider's answer.
const maxResponse = 64 << 10

// client follows no redirects: a registration endpoint that answers with a login
// page is misconfigured, not a place to send a bearer token.
var client = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport:     localTransport{},
}

// The in-process provider (internal/idp). Requests for its host never touch the
// network: they are handed to its handler here, so nothing on the network can
// register a client, and registering does not depend on Maison reaching itself.
var local struct {
	sync.RWMutex
	host           string
	handler        http.Handler
	internalIssuer string
}

// SetLocal routes requests for host to h, in process. A nil h removes the route.
// internalIssuer is that provider's internal issuer (Provider.InternalIssuer),
// remembered so an app moved to another provider loses it (LocalInternalIssuer).
func SetLocal(host string, h http.Handler, internalIssuer string) {
	local.Lock()
	defer local.Unlock()
	local.host, local.handler, local.internalIssuer = host, h, internalIssuer
}

// LocalInternalIssuer is the in-process provider's internal issuer, "" for none.
func LocalInternalIssuer() string {
	local.RLock()
	defer local.RUnlock()
	return local.internalIssuer
}

type localTransport struct{}

func (localTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	local.RLock()
	host, h := local.host, local.handler
	local.RUnlock()
	if h == nil || req.URL.Host != host {
		return http.DefaultTransport.RoundTrip(req)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

// Provider is the deployment's identity provider, as the managed setting configures
// it right now, with its token resolved from the secret store.
type Provider struct {
	Mode                 string
	RegistrationEndpoint string
	Issuer               string
	Token                string
	Backchannel          string
	// InternalIssuer, when set, is the issuer as apps reach it on the network they
	// share with the provider, written as VarInternalIssuer: Dex on a Yundera box
	// (http://dex:5556, from the oidc setting's internal_issuer), or Maison's own
	// provider (internal/idp), whose public address an app may not be able to dial
	// from inside the box.
	InternalIssuer string
	// Builtin marks Maison's own provider, for what the dashboard shows. It
	// provisions exactly like mode dcr.
	Builtin bool
}

// Enabled reports whether Maison provisions clients at all.
func (p Provider) Enabled() bool { return p.Mode == ModeDCR || p.Mode == ModeManual }

// DiscoveryURL is the issuer's OpenID configuration document.
func (p Provider) DiscoveryURL() string {
	if p.Issuer == "" {
		return ""
	}
	return strings.TrimRight(p.Issuer, "/") + "/.well-known/openid-configuration"
}

// App is what Ensure needs to know about the app.
type App struct {
	// ID is the app's id, sent as client_name.
	ID string
	// URLs are the app's addresses, primary first (APP_URLS).
	URLs []string
	// Host is the name the app's main service is reached at on its networks (its
	// container_name), for an internal back-channel logout URI.
	Host string
	// Hosts are the names every one of the app's services is reached at. When one
	// of them is the app's id, the internal back-channel logout URI uses it.
	Hosts []string
	Spec  *xcomposeapp.OIDC
}

// backchannelHost is where the provider reaches the app for back-channel logout:
// the container named after the app's id when it has one, else its main service.
// The id comes first because it is the only internal host the box's registrar
// accepts (http://<client_id>/…), and because a store app that puts a router in
// front of its AppShield gate names the gate, not the router, after the app: the
// main service is then the router, and its registration would be refused.
func (a App) backchannelHost() string {
	for _, h := range a.Hosts {
		if h != "" && h == a.ID {
			return h
		}
	}
	return a.Host
}

// State is what Maison remembers of a registration.
type State struct {
	// Endpoint is the registration endpoint the client was registered at: one
	// changed in the setting is another provider, where the client does not exist.
	Endpoint                string `json:"registration_endpoint"`
	ClientID                string `json:"client_id"`
	RegistrationClientURI   string `json:"registration_client_uri,omitempty"`
	RegistrationAccessToken string `json:"registration_access_token,omitempty"`
	// MetadataHash is the hash of the metadata last accepted by the provider.
	MetadataHash string `json:"metadata_hash"`
	// SecretHash is the SHA-256 of the client secret the provider issued, so a
	// .env that does not hold it (written by hand, or not written after the state
	// was) is told from one that does. Never the secret itself.
	SecretHash string `json:"client_secret_sha256,omitempty"`
}

func secretHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// Metadata is the RFC 7591 client metadata Maison sends.
type Metadata struct {
	ClientName             string   `json:"client_name"`
	RedirectURIs           []string `json:"redirect_uris"`
	PostLogoutRedirectURIs []string `json:"post_logout_redirect_uris,omitempty"`
	BackchannelLogoutURI   string   `json:"backchannel_logout_uri,omitempty"`
	Scope                  string   `json:"scope,omitempty"`
}

// Hash identifies the metadata, to tell a change from a re-assertion.
func (m Metadata) Hash() string {
	b, _ := json.Marshal(m)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// BuildMetadata derives the client metadata from the app's addresses and its oidc
// block: every callback on every address, the same for post-logout paths, and the
// back-channel logout URI where the provider reaches it.
func BuildMetadata(p Provider, a App) (Metadata, error) {
	if a.Spec == nil {
		return Metadata{}, errors.New("the app declares no oidc block")
	}
	origins := origins(a.URLs)
	if len(origins) == 0 {
		return Metadata{}, errors.New("the app has no address yet (APP_URLS is empty), so there is no redirect URI to register")
	}
	m := Metadata{
		ClientName:             a.ID,
		RedirectURIs:           join(origins, a.Spec.Callbacks),
		PostLogoutRedirectURIs: join(origins, a.Spec.PostLogout),
		Scope:                  strings.Join(a.Spec.ScopeList(), " "),
	}
	if len(m.RedirectURIs) == 0 {
		return Metadata{}, errors.New("the app's oidc block names no callback")
	}
	if path := a.Spec.BackchannelLogout; path != "" {
		switch p.Backchannel {
		case BackchannelInternal:
			if h := a.backchannelHost(); h != "" {
				m.BackchannelLogoutURI = "http://" + h + path
			}
		case BackchannelPublic:
			if u, err := url.Parse(origins[0]); err == nil && u.Host != "" {
				m.BackchannelLogoutURI = "https://" + u.Host + path
			}
		}
	}
	return m, nil
}

// origins normalizes the app's addresses to scheme://host[:port], deduplicated.
func origins(urls []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, raw := range urls {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			continue
		}
		o := u.Scheme + "://" + u.Host
		if !seen[o] {
			seen[o] = true
			out = append(out, o)
		}
	}
	return out
}

func join(origins, paths []string) []string {
	var out []string
	for _, o := range origins {
		for _, p := range paths {
			out = append(out, o+p)
		}
	}
	return out
}

// SplitURLs reads APP_URLS: comma-separated, primary first.
func SplitURLs(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Result is what Ensure settled on.
type Result struct {
	// State is what to persist; nil in manual mode, which keeps none.
	State *State
	// Vars are the variables to write into the app's .env.
	Vars map[string]string
	// RedirectURIs are the redirect URIs registered (dcr, as the provider echoed
	// them) or to register by hand (manual).
	RedirectURIs []string
	// Changed reports a call to the provider that changed the registration.
	Changed bool
}

// Ensure brings the app's client at the provider in line with its metadata, and
// returns the variables the app needs. prev is the remembered registration (nil
// for none) and prevSecret the client secret the app's .env holds.
//
// No call is made when nothing changed: an up is not a reason to bother the
// provider, and a provider that is down must not break an app whose client
// already exists. On error the caller keeps the app's previous variables.
func Ensure(ctx context.Context, p Provider, a App, prev *State, prevSecret string) (Result, error) {
	switch p.Mode {
	case ModeManual:
		m, err := BuildMetadata(p, a)
		if err != nil {
			return Result{}, err
		}
		return Result{
			Vars:         manualVars(p),
			RedirectURIs: m.RedirectURIs,
		}, nil
	case ModeDCR:
	default:
		return Result{}, fmt.Errorf("oidc mode %q provisions nothing", p.Mode)
	}
	m, err := BuildMetadata(p, a)
	if err != nil {
		return Result{}, err
	}
	hash := m.Hash()
	if prev != nil && prev.SecretHash != "" && prevSecret != "" && secretHash(prevSecret) != prev.SecretHash {
		prevSecret = "" // not the secret this client was issued: as good as lost
	}

	var reg *registration
	switch {
	case prev == nil || prev.Endpoint != p.RegistrationEndpoint || prev.ClientID == "":
		reg, err = register(ctx, p, m)
	case prevSecret == "":
		// The .env lost the secret (restored by hand, edited): the provider will
		// not tell it again, so start over — removing the old client first, on a
		// provider that would otherwise keep both.
		_ = Delete(ctx, prev)
		reg, err = register(ctx, p, m)
	case prev.MetadataHash == hash:
		return Result{
			State:        prev,
			Vars:         vars(p, prev.ClientID, prevSecret),
			RedirectURIs: m.RedirectURIs,
		}, nil
	case prev.RegistrationClientURI == "":
		// A provider without RFC 7592 (no management URI): a new registration is the
		// only way to change the metadata.
		reg, err = register(ctx, p, m)
	default:
		reg, err = update(ctx, prev, m)
		var pe *Error
		if errors.As(err, &pe) && (pe.Status == http.StatusUnauthorized || pe.Status == http.StatusNotFound) {
			// The provider lost the client, or its token: register anew.
			reg, err = register(ctx, p, m)
		}
	}
	if err != nil {
		return Result{}, err
	}
	st := &State{
		Endpoint:                p.RegistrationEndpoint,
		ClientID:                reg.ClientID,
		RegistrationClientURI:   reg.RegistrationClientURI,
		RegistrationAccessToken: reg.RegistrationAccessToken,
		MetadataHash:            hash,
	}
	secret := reg.ClientSecret
	if prev != nil && reg.updated {
		// RFC 7592 lets a PUT leave out what did not change.
		if st.ClientID == "" {
			st.ClientID = prev.ClientID
		}
		if st.RegistrationClientURI == "" {
			st.RegistrationClientURI = prev.RegistrationClientURI
		}
		if st.RegistrationAccessToken == "" {
			st.RegistrationAccessToken = prev.RegistrationAccessToken
		}
		if secret == "" {
			secret = prevSecret
		}
	}
	if st.ClientID == "" {
		return Result{}, errors.New("the provider's answer carries no client_id")
	}
	if secret == "" {
		return Result{}, errors.New("the provider's answer carries no client_secret")
	}
	st.SecretHash = secretHash(secret)
	redirects := reg.RedirectURIs
	if len(redirects) == 0 {
		redirects = m.RedirectURIs
	}
	return Result{State: st, Vars: vars(p, st.ClientID, secret), RedirectURIs: redirects, Changed: true}, nil
}

func vars(p Provider, id, secret string) map[string]string {
	v := map[string]string{
		VarIssuer:       p.Issuer,
		VarDiscovery:    p.DiscoveryURL(),
		VarClientID:     id,
		VarClientSecret: secret,
	}
	if p.InternalIssuer != "" {
		v[VarInternalIssuer] = p.InternalIssuer
	}
	return v
}

// manualVars is what mode manual writes: the issuer, never a client.
func manualVars(p Provider) map[string]string {
	v := map[string]string{VarIssuer: p.Issuer, VarDiscovery: p.DiscoveryURL()}
	if p.InternalIssuer != "" {
		v[VarInternalIssuer] = p.InternalIssuer
	}
	return v
}

// Delete removes the client at the provider with RFC 7592, best-effort: a client
// already gone (404), or a token it no longer accepts (401), counts as done. A
// registration with no management URI has nothing to call.
func Delete(ctx context.Context, st *State) error {
	if st == nil || st.RegistrationClientURI == "" {
		return nil
	}
	resp, err := call(ctx, http.MethodDelete, st.RegistrationClientURI, st.RegistrationAccessToken, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponse))
	switch {
	case resp.StatusCode/100 == 2, resp.StatusCode == http.StatusNotFound, resp.StatusCode == http.StatusUnauthorized:
		return nil
	}
	return fmt.Errorf("deleting the OIDC client: the provider answered %s", resp.Status)
}

// Error is a provider's refusal, in the RFC 7591 shape when it sent one.
type Error struct {
	Status      int
	Code        string `json:"error"`
	Description string `json:"error_description"`
	// RetryAfter is the provider's Retry-After, on a 503 while it is not ready.
	RetryAfter string
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("the identity provider answered %d", e.Status)
	if e.Code != "" {
		msg += " " + e.Code
	}
	if e.Description != "" {
		msg += ": " + e.Description
	}
	if e.RetryAfter != "" {
		msg += " (retry after " + e.RetryAfter + "s)"
	}
	return msg
}

// registration is a provider's RFC 7591 / 7592 answer.
type registration struct {
	ClientID                string   `json:"client_id"`
	ClientSecret            string   `json:"client_secret"`
	RegistrationClientURI   string   `json:"registration_client_uri"`
	RegistrationAccessToken string   `json:"registration_access_token"`
	RedirectURIs            []string `json:"redirect_uris"`
	updated                 bool
}

func register(ctx context.Context, p Provider, m Metadata) (*registration, error) {
	body, _ := json.Marshal(m)
	return exchange(ctx, http.MethodPost, p.RegistrationEndpoint, p.Token, body)
}

// update sends RFC 7592's PUT: the full metadata, with the client_id it is for.
func update(ctx context.Context, prev *State, m Metadata) (*registration, error) {
	body, _ := json.Marshal(struct {
		ClientID string `json:"client_id"`
		Metadata
	}{prev.ClientID, m})
	reg, err := exchange(ctx, http.MethodPut, prev.RegistrationClientURI, prev.RegistrationAccessToken, body)
	if reg != nil {
		reg.updated = true
	}
	return reg, err
}

func exchange(ctx context.Context, method, target, token string, body []byte) (*registration, error) {
	resp, err := call(ctx, method, target, token, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if resp.StatusCode/100 != 2 {
		e := &Error{Status: resp.StatusCode, RetryAfter: resp.Header.Get("Retry-After")}
		_ = json.Unmarshal(b, e)
		e.Status = resp.StatusCode
		return nil, e
	}
	var reg registration
	if err := json.Unmarshal(b, &reg); err != nil {
		return nil, fmt.Errorf("the identity provider's answer is not JSON: %w", err)
	}
	return &reg, nil
}

func call(ctx context.Context, method, target, token string, body []byte) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	// The body is read before cancel runs: callers close it within this call's
	// caller, so tie cancel to the body instead of deferring it here.
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", brand.Name+"-OIDC")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	resp.Body = cancelOnClose{resp.Body, cancel}
	return resp, nil
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}

// LoadState reads the app's remembered registration: nil, nil when it has none.
func LoadState(dir string) (*State, error) {
	b, err := os.ReadFile(filepath.Join(dir, StateFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("%s: %w", StateFile, err)
	}
	return &st, nil
}

// SaveState writes the registration, owner-only: it holds the RAT, which can
// change or delete the client.
func SaveState(dir string, st *State) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, StateFile)
	tmp, err := os.CreateTemp(dir, "."+StateFile+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// Probe is the outcome of a live check of one of the provider's URLs, as the SSO
// settings page shows it.
type Probe struct {
	URL string `json:"url"`
	OK  bool   `json:"ok"`
	// Status is the HTTP status the URL answered with; 0 when it did not answer.
	Status int `json:"status,omitempty"`
	// Detail says what went wrong, or what was found.
	Detail string `json:"detail,omitempty"`
}

// CheckDiscovery fetches the issuer's OpenID configuration and checks that it is
// the issuer's: a document naming another issuer is one every app would refuse.
func CheckDiscovery(ctx context.Context, issuer string) Probe {
	p := Probe{URL: Provider{Issuer: issuer}.DiscoveryURL()}
	if p.URL == "" {
		p.Detail = "no issuer is set"
		return p
	}
	resp, err := call(ctx, http.MethodGet, p.URL, "", nil)
	if err != nil {
		p.Detail = err.Error()
		return p
	}
	defer resp.Body.Close()
	p.Status = resp.StatusCode
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if resp.StatusCode != http.StatusOK {
		p.Detail = "answered " + resp.Status
		return p
	}
	var doc struct {
		Issuer                string `json:"issuer"`
		AuthorizationEndpoint string `json:"authorization_endpoint"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		p.Detail = "the answer is not an OpenID configuration (not JSON)"
		return p
	}
	if strings.TrimRight(doc.Issuer, "/") != strings.TrimRight(issuer, "/") {
		p.Detail = fmt.Sprintf("the document names issuer %q", doc.Issuer)
		return p
	}
	if doc.AuthorizationEndpoint == "" {
		p.Detail = "the document has no authorization_endpoint"
		return p
	}
	p.OK = true
	return p
}

// CheckRegistration tells whether the registration endpoint answers, without
// registering anything: a GET, then an OPTIONS, with no token and no body. RFC 7591
// defines only POST there, so a refusal (405, 401, 400) is the endpoint answering.
// A server with no GET route at all answers 404 — the OPTIONS, which a framework
// answers with the route's Allow, tells that from a wrong path. A 404 to both is a
// wrong path, and a 5xx a proxy whose upstream is down: neither is an endpoint a
// POST would reach.
func CheckRegistration(ctx context.Context, endpoint string) Probe {
	p := Probe{URL: endpoint}
	if endpoint == "" {
		p.Detail = "no registration endpoint is set"
		return p
	}
	for _, method := range []string{http.MethodGet, http.MethodOptions} {
		resp, err := call(ctx, method, endpoint, "", nil)
		if err != nil {
			p.Detail = err.Error()
			return p
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponse))
		resp.Body.Close()
		p.Status = resp.StatusCode
		p.Detail = method + " answered " + resp.Status
		p.OK = resp.StatusCode < 500 && resp.StatusCode != http.StatusNotFound
		if resp.StatusCode != http.StatusNotFound {
			break
		}
	}
	return p
}
