/*
Copyright 2026 TomBurdge.

Licensed under the MIT License. See LICENSE in the project root.
*/

// Package hoglaketoken holds hoglake's local signing key and signs the
// operator's tokens, in the formats hoglake's LocalSigningKey and
// LocalIssuer use.
package hoglaketoken

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
)

// TokenTTL is how long an operator token is valid.
const TokenTTL = 300 * time.Second

// SigningKey is a P-256 private key with hoglake's key ID.
type SigningKey struct {
	priv *ecdsa.PrivateKey
	kid  string
}

// GenerateKey makes a new P-256 key, as `hoglake token keygen` does.
func GenerateKey() (*SigningKey, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	return newKey(priv, "")
}

// DecodeKey reads HOGLAKE_AUTH_SIGNING_KEY's format: the base64url (unpadded)
// encoding of a private P-256 JWK with kty, crv, d, x, y and an optional kid.
// The error never echoes the value.
func DecodeKey(value string) (*SigningKey, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(value))
	if err != nil {
		return nil, errors.New("signing key is not base64url")
	}
	var jwk jose.JSONWebKey
	if err := json.Unmarshal(raw, &jwk); err != nil {
		return nil, errors.New("signing key is not a JWK")
	}
	priv, ok := jwk.Key.(*ecdsa.PrivateKey)
	if !ok || priv.Curve != elliptic.P256() {
		return nil, errors.New("signing key is not a private P-256 key")
	}
	return newKey(priv, jwk.KeyID)
}

func newKey(priv *ecdsa.PrivateKey, kid string) (*SigningKey, error) {
	if kid == "" {
		// RFC 7638 thumbprint of the public key, first 8 bytes, hex: hoglake's default kid.
		pub := jose.JSONWebKey{Key: &priv.PublicKey}
		sum, err := pub.Thumbprint(crypto.SHA256)
		if err != nil {
			return nil, err
		}
		kid = hex.EncodeToString(sum[:8])
	}
	return &SigningKey{priv: priv, kid: kid}, nil
}

// Encode returns the key in HOGLAKE_AUTH_SIGNING_KEY's format, with its kid.
func (k *SigningKey) Encode() string {
	raw, err := json.Marshal(jose.JSONWebKey{Key: k.priv, KeyID: k.kid})
	if err != nil {
		panic(fmt.Sprintf("marshal a valid P-256 key: %v", err)) // a key built by this package always marshals
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// KeyID is the key's kid.
func (k *SigningKey) KeyID() string { return k.kid }

// Sign returns a compact ES256 JWS of claims with header {"alg":"ES256","kid":…,"typ":"JWT"}.
func (k *SigningKey) Sign(claims map[string]any) (string, error) {
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.ES256, Key: jose.JSONWebKey{Key: k.priv, KeyID: k.kid}},
		(&jose.SignerOptions{}).WithType("JWT"),
	)
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	jws, err := signer.Sign(payload)
	if err != nil {
		return "", err
	}
	return jws.CompactSerialize()
}

// Verify checks token's ES256 signature against this key and returns its
// claims. It does not check times or audience.
func (k *SigningKey) Verify(token string) (map[string]any, error) {
	jws, err := jose.ParseSignedCompact(token, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return nil, err
	}
	payload, err := jws.Verify(&k.priv.PublicKey)
	if err != nil {
		return nil, err
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, err
	}
	return claims, nil
}

// CatalogOperatorClaims are the claims of an operator token bound to one
// catalog, as hoglake's LocalIssuer.operatorClaims builds them for
// `token mint --operator --catalog <catalog>`, valid for TokenTTL from now.
func CatalogOperatorClaims(catalog string, now time.Time, jti string) map[string]any {
	iat := now.Unix()
	return map[string]any{
		"iss": "hoglake",
		"aud": []string{"hoglake", "hoglite"},
		"sub": "hoglake-operator",
		"jti": jti,
		"ten": "operator",
		"org": "local",
		"cat": map[string][]string{catalog: {"admin"}},
		"cli": "hoglake-operator",
		"iat": iat,
		"nbf": iat,
		"exp": iat + int64(TokenTTL/time.Second),
	}
}
