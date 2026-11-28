package gateauth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"testing"
	"time"
)

var (
	key = []byte("0123456789abcdef0123456789abcdef")
	t0  = time.Unix(1_800_000_000, 0)
)

// mint signs claims the way AppShield's identity.MintAssertion does.
func mint(t *testing.T, alg string, secret []byte, c map[string]any) string {
	t.Helper()
	enc := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(b)
	}
	in := enc(map[string]string{"alg": alg, "typ": "JWT"}) + "." + enc(c)
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(in))
	return in + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func good() map[string]any {
	return map[string]any{
		"method": "oidc", "user": "alice", "email": "a@example.com", "groups": []string{"admins"},
		"iss": "appshield", "aud": "maison", "sub": "alice",
		"iat": t0.Unix(), "exp": t0.Unix() + 60,
	}
}

func with(k string, v any) map[string]any {
	c := good()
	if v == nil {
		delete(c, k)
	} else {
		c[k] = v
	}
	return c
}

func TestVerify(t *testing.T) {
	id, err := Verify(mint(t, "HS256", key, good()), key, "maison", t0)
	if err != nil {
		t.Fatalf("a valid assertion was refused: %v", err)
	}
	if id.User != "alice" || id.Method != "oidc" || len(id.Groups) != 1 {
		t.Errorf("identity = %+v", id)
	}

	for _, c := range []struct {
		name string
		tok  string
		key  []byte
		want error
	}{
		{"no key configured", mint(t, "HS256", key, good()), nil, ErrNoSecret},
		{"no assertion", "", key, ErrMissing},
		{"not a JWT", "abc.def", key, ErrMalformed},
		{"alg none", mint(t, "none", key, good()), key, ErrMalformed},
		{"another key", mint(t, "HS256", []byte("another key entirely, 32 bytes!!"), good()), key, ErrSignature},
		{"another gate's audience", mint(t, "HS256", key, with("aud", "auth-console")), key, ErrClaims},
		{"another issuer", mint(t, "HS256", key, with("iss", "someone")), key, ErrClaims},
		{"no method", mint(t, "HS256", key, with("method", nil)), key, ErrClaims},
		{"expired", mint(t, "HS256", key, with("exp", t0.Unix()-10)), key, ErrClaims},
		{"no expiry", mint(t, "HS256", key, with("exp", nil)), key, ErrClaims},
		{"issued in the future", mint(t, "HS256", key, with("iat", t0.Unix()+60)), key, ErrClaims},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Verify(c.tok, c.key, "maison", t0); !errors.Is(err, c.want) {
				t.Errorf("err = %v, want %v", err, c.want)
			}
		})
	}

	// Within the leeway either side: the gate and Maison share a host clock, give or
	// take a second boundary.
	if _, err := Verify(mint(t, "HS256", key, with("exp", t0.Unix()-3)), key, "maison", t0); err != nil {
		t.Errorf("3 s past exp, inside the leeway: %v", err)
	}
	// A tampered payload under the original signature.
	tok := mint(t, "HS256", key, good())
	forged := mint(t, "HS256", key, with("user", "mallory"))
	if _, err := Verify(forged[:len(forged)-43]+tok[len(tok)-43:], key, "maison", t0); !errors.Is(err, ErrSignature) {
		t.Errorf("a payload swapped under another signature: err = %v", err)
	}
}

func TestVerifierIdentify(t *testing.T) {
	v := Verifier{Secret: key, Audience: "maison", Now: func() time.Time { return t0 }}
	if !v.Enabled() || (Verifier{}).Enabled() {
		t.Fatal("Enabled must follow the key")
	}
	r := httptest.NewRequest("GET", "/api/apps", nil)
	r.Header.Set(Header, " "+mint(t, "HS256", key, good())+" ")
	if _, err := v.Identify(r); err != nil {
		t.Errorf("Identify: %v", err)
	}
	r.Header.Del(Header)
	r.Header.Set("Remote-User", "admin")
	if _, err := v.Identify(r); !errors.Is(err, ErrMissing) {
		t.Errorf("a forward-auth header alone: err = %v, want ErrMissing", err)
	}
}
