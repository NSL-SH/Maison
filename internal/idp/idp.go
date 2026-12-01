// Package idp is Maison's own, deliberately small OpenID Connect provider: the
// sign-in of a standalone box, one that has no mesh template, no Yundera and no
// identity provider of its owner's.
//
// It knows ONE account, the owner, with a password. It speaks the authorization-
// code flow (PKCE accepted), signs RS256 ID and access tokens, ends sessions with
// RP-initiated and back-channel logout, and that is all. Several users, MFA,
// groups, mail resets and refresh tokens are an external provider's job (Dex via
// the mesh template, or Keycloak, Authentik, … through the oidc setting). See
// docs/standalone-oidc-study.md for the reasoning.
//
// It serves two audiences:
//
//   - Browsers, on the dashboard's own origin under /oidc (Handler): discovery,
//     keys, authorize, token, userinfo, logout, and the setup, login and account
//     pages. The dashboard itself is signed into with the same session (Session),
//     so one sign-in covers Maison and every app.
//   - Maison's own client provisioning (internal/oidcprov), through RFC 7591 / 7592
//     dynamic client registration served IN PROCESS ONLY (RegistrationHandler, on
//     the RegistrationHost name oidcprov dispatches without a network). Nothing on
//     the network can register a client.
//
// State lives in ${STATE_DIR}/idp, every file 0600: state.json (issuer, owner,
// clients), sessions.json (hashed session ids) and signing.key (RSA-2048, PKCS#8).
package idp

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// RegistrationHost is the host name of the in-process registration endpoint. It
// resolves nowhere: oidcprov hands requests for it to RegistrationHandler directly.
const RegistrationHost = "maison-idp.internal"

// RegistrationEndpoint is the URL oidcprov registers clients at.
const RegistrationEndpoint = "http://" + RegistrationHost + "/oidc/register"

// Prefix is where the provider is mounted on the dashboard origin; the issuer is
// the dashboard's origin followed by it.
const Prefix = "/oidc"

// Lifetimes.
const (
	codeTTL         = 60 * time.Second
	tokenTTL        = 10 * time.Minute
	rememberTTL     = 30 * 24 * time.Hour // sliding, "Remember me" ticked
	browserTTL      = 12 * time.Hour      // sliding, unticked (and a browser-session cookie)
	sessionMaxAge   = 90 * 24 * time.Hour // absolute, whatever the sliding window says
	lastSeenPersist = 10 * time.Minute
)

// Config is what the provider needs from the server.
type Config struct {
	// Dir holds the provider's state (${STATE_DIR}/idp).
	Dir string
	// PublicURL, when set (MAISON_PUBLIC_URL), is the dashboard's origin the issuer
	// is derived from the first time one is needed. Unset, the origin the owner
	// first signs in at is used. Either way the issuer is then recorded and never
	// re-derived: AppShield and most relying parties refuse an issuer that moves.
	PublicURL string
	// InternalURL is where apps reach Maison over the network they share with it
	// (MAISON_INTERNAL_URL, default http://<hostname>:8080), written into apps as
	// OIDC_INTERNAL_ISSUER_URL so their back channel does not hairpin through the
	// public address.
	InternalURL string
	// OnReady runs (in its own goroutine) when the provider becomes able to serve
	// apps: an owner exists and the issuer is known. The server re-syncs every app
	// that asks for single sign-on, which registers their clients here.
	OnReady func()
	// Warning, when set, returns a risk the setup and account pages state (the
	// ports-mode shared cookie), "" for none.
	Warning func() string
}

// Owner is the one account.
type Owner struct {
	Username string    `json:"username"`
	Hash     string    `json:"password_bcrypt"`
	Sub      string    `json:"sub"`
	Name     string    `json:"name,omitempty"`
	Email    string    `json:"email,omitempty"`
	Changed  time.Time `json:"password_changed"`
}

// Client is a relying party registered by oidcprov.
type Client struct {
	ID                     string    `json:"client_id"`
	SecretHash             string    `json:"client_secret_sha256"`
	RATHash                string    `json:"registration_access_token_sha256"`
	Name                   string    `json:"client_name"`
	RedirectURIs           []string  `json:"redirect_uris"`
	PostLogoutRedirectURIs []string  `json:"post_logout_redirect_uris,omitempty"`
	BackchannelLogoutURI   string    `json:"backchannel_logout_uri,omitempty"`
	Scope                  string    `json:"scope,omitempty"`
	Created                time.Time `json:"created"`
}

type state struct {
	Issuer string `json:"issuer,omitempty"`
	Owner  *Owner `json:"owner,omitempty"`
	// RegistrationToken is the initial access token oidcprov presents. It never
	// leaves the process; it is checked all the same.
	RegistrationToken string             `json:"registration_token"`
	Clients           map[string]*Client `json:"clients"`
}

// Session is a browser's sign-in. Only the hash of its cookie value is kept.
type Session struct {
	IDHash   string    `json:"id_sha256"`
	SID      string    `json:"sid"`
	Sub      string    `json:"sub"`
	AuthTime time.Time `json:"auth_time"`
	Created  time.Time `json:"created"`
	LastSeen time.Time `json:"last_seen"`
	Remember bool      `json:"remember"`
	// Clients are the relying parties this session signed into, the ones a logout
	// sends a back-channel logout token to.
	Clients []string `json:"clients,omitempty"`
}

func (s *Session) expired(now time.Time) bool {
	ttl := browserTTL
	if s.Remember {
		ttl = rememberTTL
	}
	return now.Sub(s.LastSeen) > ttl || now.Sub(s.Created) > sessionMaxAge
}

// authCode is an authorization code waiting for its token request.
type authCode struct {
	ClientID    string
	RedirectURI string
	Scope       []string
	Nonce       string
	Challenge   string
	SID         string
	Sub         string
	AuthTime    time.Time
	Expires     time.Time
}

// IdP is the provider.
type IdP struct {
	cfg  Config
	keys *signer

	mu        sync.Mutex
	st        state
	sessions  map[string]*Session // by IDHash
	codes     map[string]*authCode
	setupCode string
	persisted time.Time // when sessions.json was last written

	throttle *throttle
	httpc    *http.Client // back-channel logout
}

// New loads (or creates) the provider's state in cfg.Dir.
func New(cfg Config) (*IdP, error) {
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, err
	}
	keys, err := loadOrCreateKey(filepath.Join(cfg.Dir, "signing.key"))
	if err != nil {
		return nil, fmt.Errorf("signing key: %w", err)
	}
	p := &IdP{
		cfg:      cfg,
		keys:     keys,
		sessions: map[string]*Session{},
		codes:    map[string]*authCode{},
		throttle: newThrottle(),
		httpc: &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	if err := readJSON(p.statePath(), &p.st); err != nil {
		return nil, err
	}
	if p.st.Clients == nil {
		p.st.Clients = map[string]*Client{}
	}
	dirty := false
	if p.st.RegistrationToken == "" {
		p.st.RegistrationToken = randomHex(32)
		dirty = true
	}
	if p.st.Issuer == "" && cfg.PublicURL != "" {
		if iss, err := issuerFrom(cfg.PublicURL); err == nil {
			p.st.Issuer = iss
			dirty = true
		} else {
			log.Printf("idp: MAISON_PUBLIC_URL: %v (ignored)", err)
		}
	}
	if dirty {
		if err := p.saveState(); err != nil {
			return nil, err
		}
	}
	var sessions []*Session
	if err := readJSON(p.sessionsPath(), &sessions); err != nil {
		log.Printf("idp: %v — every browser signs in again", err)
	}
	now := time.Now()
	for _, s := range sessions {
		if s != nil && s.IDHash != "" && !s.expired(now) {
			p.sessions[s.IDHash] = s
		}
	}
	if p.st.Owner == nil {
		p.setupCode = newSetupCode()
		log.Printf("idp: no owner yet — open the dashboard to create one, with setup code %s (also: maison auth setup-code)", p.setupCode)
	}
	if p.st.Issuer != "" {
		log.Printf("idp: built-in sign-in, issuer %s", p.st.Issuer)
	}
	return p, nil
}

func (p *IdP) statePath() string    { return filepath.Join(p.cfg.Dir, "state.json") }
func (p *IdP) sessionsPath() string { return filepath.Join(p.cfg.Dir, "sessions.json") }

// saveState writes state.json; p.mu held (or not yet shared).
func (p *IdP) saveState() error { return writeJSON0600(p.statePath(), p.st) }

// saveSessions writes sessions.json; p.mu held.
func (p *IdP) saveSessions() {
	list := make([]*Session, 0, len(p.sessions))
	for _, s := range p.sessions {
		list = append(list, s)
	}
	if err := writeJSON0600(p.sessionsPath(), list); err != nil {
		log.Printf("idp: saving sessions: %v", err)
	}
	p.persisted = time.Now()
}

// SetHooks sets Config.OnReady and Config.Warning, which need the server built
// around the provider. Call before serving.
func (p *IdP) SetHooks(onReady func(), warning func() string) {
	p.cfg.OnReady, p.cfg.Warning = onReady, warning
}

// Ready reports whether apps can be given clients here: an owner exists and the
// issuer is known.
func (p *IdP) Ready() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.st.Owner != nil && p.st.Issuer != ""
}

// HasOwner reports whether the owner account exists.
func (p *IdP) HasOwner() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.st.Owner != nil
}

// Issuer is the recorded issuer, "" until the first sign-in records it.
func (p *IdP) Issuer() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.st.Issuer
}

// InternalIssuer is the issuer as apps reach it on the shared network, "" when no
// internal address is configured.
func (p *IdP) InternalIssuer() string {
	if p.cfg.InternalURL == "" {
		return ""
	}
	return strings.TrimRight(p.cfg.InternalURL, "/") + Prefix
}

// RegistrationToken is the bearer token oidcprov registers with.
func (p *IdP) RegistrationToken() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.st.RegistrationToken
}

// SetupCode is the code the setup page asks for, "" once the owner exists.
func (p *IdP) SetupCode() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.setupCode
}

// Status is the provider as `maison auth status` prints it.
type Status struct {
	Issuer         string `json:"issuer,omitempty"`
	InternalIssuer string `json:"internal_issuer,omitempty"`
	Owner          string `json:"owner,omitempty"`
	SetupPending   bool   `json:"setup_pending"`
	Sessions       int    `json:"sessions"`
	Clients        int    `json:"clients"`
}

// Status reports the provider's state, without a secret.
func (p *IdP) Status() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := Status{Issuer: p.st.Issuer, InternalIssuer: p.InternalIssuer(), SetupPending: p.st.Owner == nil,
		Sessions: len(p.sessions), Clients: len(p.st.Clients)}
	if p.st.Owner != nil {
		st.Owner = p.st.Owner.Username
	}
	return st
}

// SetIssuer changes the issuer (`maison auth issuer`): url is the dashboard's
// origin. Every app keeps its client but must be brought up again to read the new
// OIDC_ISSUER_URL, and every app's own session ends at its next check.
func (p *IdP) SetIssuer(origin string) (string, error) {
	iss, err := issuerFrom(origin)
	if err != nil {
		return "", err
	}
	p.mu.Lock()
	wasReady := p.st.Owner != nil && p.st.Issuer != ""
	p.st.Issuer = iss
	err = p.saveState()
	ready := p.st.Owner != nil
	p.mu.Unlock()
	if err != nil {
		return "", err
	}
	if ready {
		p.fireReady(wasReady)
	}
	return iss, nil
}

// recordIssuer sets the issuer from the origin a request came in at, if none is
// recorded yet. p.mu held. Reports whether it was set.
func (p *IdP) recordIssuer(r *http.Request) bool {
	if p.st.Issuer != "" {
		return false
	}
	iss, err := issuerFrom(requestOrigin(r))
	if err != nil {
		return false
	}
	p.st.Issuer = iss
	if strings.HasPrefix(iss, "http://") {
		log.Printf("idp: the issuer %s is plain http — most apps refuse a provider that is not https", iss)
	} else {
		log.Printf("idp: issuer recorded as %s", iss)
	}
	return true
}

func (p *IdP) fireReady(already bool) {
	if already || p.cfg.OnReady == nil {
		return
	}
	go p.cfg.OnReady()
}

// issuerFrom turns a dashboard origin into the issuer: scheme://host[:port]/oidc.
func issuerFrom(origin string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(origin))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("%q is not an http(s) origin", origin)
	}
	return u.Scheme + "://" + strings.ToLower(u.Host) + Prefix, nil
}

// requestOrigin is the origin the browser used: the proxy's X-Forwarded-Proto
// decides the scheme (Maison itself listens in plain http behind it).
func requestOrigin(r *http.Request) string {
	return scheme(r) + "://" + r.Host
}

func scheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	if p := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]); strings.EqualFold(p, "https") {
		return "https"
	}
	return "http"
}

// --- small helpers -----------------------------------------------------------

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on a working system
	}
	return b
}

func randomHex(n int) string { return hex.EncodeToString(randomBytes(n)) }

func randomToken() string { return b64(randomBytes(32)) }

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func equalHash(hash, value string) bool {
	return hash != "" && subtle.ConstantTimeCompare([]byte(hash), []byte(sha(value))) == 1
}

const setupAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

func newSetupCode() string {
	b := randomBytes(8)
	out := make([]byte, 0, 9)
	for i, c := range b {
		if i == 4 {
			out = append(out, '-')
		}
		out = append(out, setupAlphabet[int(c)%len(setupAlphabet)])
	}
	return string(out)
}

func normalizeSetupCode(s string) string {
	s = strings.ToUpper(s)
	return strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' {
			return -1
		}
		return r
	}, s)
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return nil
}

func writeJSON0600(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFile0600(path, append(b, '\n'))
}

func writeFile0600(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
