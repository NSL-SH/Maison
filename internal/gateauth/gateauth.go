// Package gateauth verifies the identity assertion the authenticating gate in front
// of Maison signs.
//
// Maison authenticates no one: the gate (AppShield on a Yundera box) is the
// boundary. But it is not the only thing that can reach Maison's port. Every app
// container shares Maison's network, so a forward-auth header such as Remote-User
// proves nothing: any of them can send one, or send none and simply be answered.
// What the gate alone can produce is the HS256 X-AppShield-Assertion it signs with
// the secret it shares with Maison, and that is what this package checks.
//
// Verified by hand, as AppShield mints it (its internal/identity) and as
// auth-console and mesh-console verify it: one algorithm, one key. A JOSE library
// would be the largest dependency in the binary for forty lines of code.
package gateauth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

// Header carries the assertion. AppShield strips any client-supplied copy on every
// route, bypasses included, before it sets its own.
const Header = "X-AppShield-Assertion"

const (
	issuer = "appshield"
	// leeway absorbs clock skew between the gate and this container. They run on
	// the same host, so it only needs to cover a second boundary.
	leeway = 5 * time.Second
)

// Identity is who the gate let in.
type Identity struct {
	User   string
	Email  string
	Name   string
	Groups []string
	// Method is how they signed in: oidc, password, or oauth (a machine client of
	// the gate's OAuth broker).
	Method string
}

var (
	ErrNoSecret  = errors.New("assertion secret not configured")
	ErrMissing   = errors.New("no assertion")
	ErrMalformed = errors.New("malformed assertion")
	ErrSignature = errors.New("bad assertion signature")
	ErrClaims    = errors.New("assertion claims rejected")
)

type claims struct {
	Method string   `json:"method"`
	User   string   `json:"user"`
	Email  string   `json:"email"`
	Name   string   `json:"name"`
	Groups []string `json:"groups"`
	Iss    string   `json:"iss"`
	Aud    string   `json:"aud"`
	Sub    string   `json:"sub"`
	Iat    int64    `json:"iat"`
	Exp    int64    `json:"exp"`
}

// Verify checks tok and returns the identity it carries. Every check is
// load-bearing: the alg pin stops an "alg":"none" downgrade, iss/aud stop an
// assertion minted for another gate that shares the key from being replayed here,
// and exp bounds a leaked assertion to the gate's TTL (60 s by default).
func Verify(tok string, secret []byte, audience string, now time.Time) (Identity, error) {
	if len(secret) == 0 {
		return Identity{}, ErrNoSecret
	}
	if tok == "" {
		return Identity{}, ErrMissing
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return Identity{}, ErrMalformed
	}
	var hdr struct {
		Alg string `json:"alg"`
	}
	if err := decodeSegment(parts[0], &hdr); err != nil || hdr.Alg != "HS256" {
		return Identity{}, ErrMalformed
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return Identity{}, ErrMalformed
	}
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal(sig, m.Sum(nil)) {
		return Identity{}, ErrSignature
	}
	var c claims
	if err := decodeSegment(parts[1], &c); err != nil {
		return Identity{}, ErrMalformed
	}
	if c.Iss != issuer || c.Aud != audience || c.Method == "" {
		return Identity{}, ErrClaims
	}
	if c.Exp == 0 || now.After(time.Unix(c.Exp, 0).Add(leeway)) {
		return Identity{}, ErrClaims
	}
	if c.Iat != 0 && time.Unix(c.Iat, 0).After(now.Add(leeway)) {
		return Identity{}, ErrClaims
	}
	user := c.User
	if user == "" {
		user = c.Sub
	}
	return Identity{User: user, Email: c.Email, Name: c.Name, Groups: c.Groups, Method: c.Method}, nil
}

func decodeSegment(seg string, v any) error {
	raw, err := base64.RawURLEncoding.DecodeString(seg)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

// Verifier checks requests against one gate's key and audience.
type Verifier struct {
	Secret   []byte
	Audience string
	Now      func() time.Time // nil: time.Now
}

// Enabled reports whether a key is configured. Without one there is nothing to
// check against, and the caller decides what that means (Maison: trust the
// network, as before the key existed).
func (v Verifier) Enabled() bool { return len(v.Secret) > 0 }

// Identify verifies the request's assertion.
func (v Verifier) Identify(r *http.Request) (Identity, error) {
	now := time.Now
	if v.Now != nil {
		now = v.Now
	}
	return Verify(strings.TrimSpace(r.Header.Get(Header)), v.Secret, v.Audience, now())
}
