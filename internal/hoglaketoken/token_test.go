/*
Copyright 2026 TomBurdge.

Licensed under the MIT License. See LICENSE in the project root.
*/

package hoglaketoken

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
)

type contractVectors struct {
	JWKS            json.RawMessage `json:"jwks"`
	TestPrivateKeyD string          `json:"test_private_key_d"`
	Vectors         []struct {
		Name   string         `json:"name"`
		Token  string         `json:"token"`
		Header map[string]any `json:"header"`
		Claims map[string]any `json:"claims"`
	} `json:"vectors"`
}

func loadVectors(t *testing.T) (contractVectors, jose.JSONWebKeySet) {
	t.Helper()
	data, err := os.ReadFile("../../third_party/hoglake/contract-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v contractVectors
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	var jwks jose.JSONWebKeySet
	if err := json.Unmarshal(v.JWKS, &jwks); err != nil {
		t.Fatal(err)
	}
	return v, jwks
}

// vectorKey builds the contract vectors' test key in hoglake's key format, without a kid.
func vectorKey(t *testing.T) *SigningKey {
	t.Helper()
	v, _ := loadVectors(t)
	var raw struct {
		Keys []struct {
			X string `json:"x"`
			Y string `json:"y"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(v.JWKS, &raw); err != nil {
		t.Fatal(err)
	}
	jwk, err := json.Marshal(map[string]string{
		"kty": "EC", "crv": "P-256", "d": v.TestPrivateKeyD, "x": raw.Keys[0].X, "y": raw.Keys[0].Y,
	})
	if err != nil {
		t.Fatal(err)
	}
	key, err := DecodeKey(base64.RawURLEncoding.EncodeToString(jwk))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// jsonRoundTrip compares values as they travel on the wire.
func jsonRoundTrip(t *testing.T, v any) map[string]any {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func decodeSegment(t *testing.T, seg string) map[string]any {
	t.Helper()
	data, err := base64.RawURLEncoding.DecodeString(seg)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestKeyIDMatchesVectors(t *testing.T) {
	if got := vectorKey(t).KeyID(); got != "cc10b5ab649c34a4" {
		t.Fatalf("KeyID() = %q, want cc10b5ab649c34a4", got)
	}
}

func TestSignMatchesOperatorProvisioner(t *testing.T) {
	v, jwks := loadVectors(t)
	var claims, header map[string]any
	for _, vec := range v.Vectors {
		if vec.Name == "operator_provisioner" {
			claims, header = vec.Claims, vec.Header
		}
	}
	if claims == nil {
		t.Fatal("no operator_provisioner vector")
	}

	token, err := vectorKey(t).Sign(claims)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d parts", len(parts))
	}
	if got := decodeSegment(t, parts[0]); !reflect.DeepEqual(got, header) {
		t.Errorf("header = %v, want %v", got, header)
	}
	if got := decodeSegment(t, parts[1]); !reflect.DeepEqual(got, jsonRoundTrip(t, claims)) {
		t.Errorf("claims = %v, want %v", got, claims)
	}
	jws, err := jose.ParseSignedCompact(token, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jws.Verify(jwks.Keys[0].Key); err != nil {
		t.Fatalf("signature does not verify with the vector's public key: %v", err)
	}
}

func TestEncodeDecodeRoundTrip(t *testing.T) {
	key, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	encoded := key.Encode()
	if strings.Contains(encoded, "=") {
		t.Errorf("Encode() = %q has padding", encoded)
	}
	decoded, err := DecodeKey(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.KeyID() != key.KeyID() {
		t.Errorf("KeyID after round trip = %q, want %q", decoded.KeyID(), key.KeyID())
	}
	jwk := decodeSegment(t, encoded)
	keys := make([]string, 0, len(jwk))
	for k := range jwk {
		keys = append(keys, k)
	}
	if len(jwk) != 6 || jwk["kty"] != "EC" || jwk["crv"] != "P-256" || jwk["kid"] != key.KeyID() ||
		jwk["d"] == nil || jwk["x"] == nil || jwk["y"] == nil {
		t.Errorf("encoded JWK = %v (keys %v), want exactly kty EC, crv P-256, kid, d, x, y", jwk, keys)
	}
}

func TestCatalogOperatorClaims(t *testing.T) {
	const jti = "00000000-0000-4000-8000-000000000001"
	got := CatalogOperatorClaims("demo", time.Unix(1767225600, 0), jti)
	want := map[string]any{
		"iss": "hoglake", "aud": []any{"hoglake", "hoglite"}, "sub": "hoglake-operator", "jti": jti,
		"ten": "operator", "org": "local", "cat": map[string]any{"demo": []any{"admin"}}, "cli": "hoglake-operator",
		"iat": 1767225600.0, "nbf": 1767225600.0, "exp": 1767225900.0,
	}
	if g := jsonRoundTrip(t, got); !reflect.DeepEqual(g, want) {
		t.Fatalf("claims = %v, want %v", g, want)
	}
}
