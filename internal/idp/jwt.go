package idp

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strings"
)

// RS256 by hand, as gateauth does HS256: one algorithm, one key, our own tokens.
// A JOSE library would be the largest dependency in the binary for this.

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

type signer struct {
	key *rsa.PrivateKey
	kid string
}

// loadOrCreateKey reads the PKCS#8 RSA key at path, or generates and writes one.
func loadOrCreateKey(path string) (*signer, error) {
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		block, _ := pem.Decode(b)
		if block == nil {
			return nil, errors.New("not PEM")
		}
		k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, err
		}
		rk, ok := k.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("not an RSA key")
		}
		return newSigner(rk), nil
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(rk)
	if err != nil {
		return nil, err
	}
	if err := writeFile0600(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})); err != nil {
		return nil, err
	}
	return newSigner(rk), nil
}

func newSigner(k *rsa.PrivateKey) *signer {
	sum := sha256.Sum256(k.PublicKey.N.Bytes())
	return &signer{key: k, kid: fmt.Sprintf("%x", sum[:8])}
}

// sign returns the compact JWS of claims. typ is the header's typ (JWT, at+jwt,
// logout+jwt).
func (s *signer) sign(typ string, claims any) (string, error) {
	hb, err := json.Marshal(map[string]string{"alg": "RS256", "typ": typ, "kid": s.kid})
	if err != nil {
		return "", err
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	in := b64(hb) + "." + b64(cb)
	sum := sha256.Sum256([]byte(in))
	sig, err := rsa.SignPKCS1v15(rand.Reader, s.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return in + "." + b64(sig), nil
}

// verify checks a token this provider signed and decodes its claims into out. It
// checks the signature only: expiry and audience are the caller's.
func (s *signer) verify(tok string, out any) error {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return errors.New("malformed token")
	}
	hb, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return errors.New("malformed header")
	}
	var h struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if json.Unmarshal(hb, &h) != nil || h.Alg != "RS256" || (h.Kid != "" && h.Kid != s.kid) {
		return errors.New("not one of this provider's tokens")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return errors.New("malformed signature")
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(&s.key.PublicKey, crypto.SHA256, sum[:], sig) != nil {
		return errors.New("bad signature")
	}
	cb, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return errors.New("malformed claims")
	}
	return json.Unmarshal(cb, out)
}

// jwks is the public key set.
func (s *signer) jwks() map[string]any {
	pub := s.key.PublicKey
	return map[string]any{"keys": []map[string]string{{
		"kty": "RSA",
		"use": "sig",
		"alg": "RS256",
		"kid": s.kid,
		"n":   b64(pub.N.Bytes()),
		"e":   b64(big.NewInt(int64(pub.E)).Bytes()),
	}}}
}

// s256 is the PKCE S256 transform of a verifier.
func s256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return b64(sum[:])
}
