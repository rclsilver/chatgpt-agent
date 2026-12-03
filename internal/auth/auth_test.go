package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	jose "github.com/go-jose/go-jose/v4"
)

const (
	testIssuer   = "https://keycloak.example/realms/home"
	testClientID = "chatgpt-agent"
)

var testKey = mustKey()

func mustKey() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
}

func sign(t *testing.T, key *rsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	jws, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	s, err := jws.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func baseClaims() map[string]any {
	now := time.Now()
	return map[string]any{
		"iss":                testIssuer,
		"aud":                "account",
		"azp":                testClientID,
		"typ":                "Bearer",
		"sub":                "user-1",
		"preferred_username": "thomas",
		"iat":                now.Unix(),
		"exp":                now.Add(5 * time.Minute).Unix(),
	}
}

func testVerifier() *Verifier {
	ks := &oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{testKey.Public()}}
	v, err := NewWithKeySet(testIssuer, testClientID, []string{"thomas", " bob ", " Carol "}, ks)
	if err != nil {
		panic(err)
	}
	return v
}

type result struct {
	code   int
	body   string
	user   string
	called bool
	header http.Header
}

func run(t *testing.T, authz string) result {
	t.Helper()
	var r result
	h := testVerifier().Middleware(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.called = true
		r.user = User(req.Context())
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/people", nil)
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	r.code = rec.Code
	r.body = strings.TrimSpace(rec.Body.String())
	r.header = rec.Header()
	return r
}

func expectUnauthorized(t *testing.T, r result) {
	t.Helper()
	if r.code != http.StatusUnauthorized {
		t.Fatalf("code = %d, want 401", r.code)
	}
	if r.called {
		t.Fatal("next handler called")
	}
	if r.body != `{"error":"unauthorized"}` {
		t.Fatalf("body = %q", r.body)
	}
	if ct := r.header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if wa := r.header.Get("WWW-Authenticate"); !strings.HasPrefix(wa, "Bearer") {
		t.Fatalf("WWW-Authenticate = %q", wa)
	}
}

func TestValidToken(t *testing.T) {
	r := run(t, "Bearer "+sign(t, testKey, baseClaims()))
	if r.code != http.StatusOK || !r.called {
		t.Fatalf("code = %d called = %v body = %s", r.code, r.called, r.body)
	}
	if r.user != "thomas" {
		t.Fatalf("User = %q, want thomas", r.user)
	}
}

func TestAllowedListTrimmed(t *testing.T) {
	c := baseClaims()
	c["preferred_username"] = "bob"
	r := run(t, "Bearer "+sign(t, testKey, c))
	if r.code != http.StatusOK || r.user != "bob" {
		t.Fatalf("code = %d user = %q", r.code, r.user)
	}
}

func TestSchemeCaseInsensitive(t *testing.T) {
	r := run(t, "bearer "+sign(t, testKey, baseClaims()))
	if r.code != http.StatusOK {
		t.Fatalf("code = %d", r.code)
	}
}

func TestExpiredToken(t *testing.T) {
	c := baseClaims()
	c["iat"] = time.Now().Add(-time.Hour).Unix()
	c["exp"] = time.Now().Add(-30 * time.Minute).Unix()
	expectUnauthorized(t, run(t, "Bearer "+sign(t, testKey, c)))
}

func TestOtherClient(t *testing.T) {
	c := baseClaims()
	c["azp"] = "other-client"
	expectUnauthorized(t, run(t, "Bearer "+sign(t, testKey, c)))
}

func TestMissingAzp(t *testing.T) {
	c := baseClaims()
	delete(c, "azp")
	expectUnauthorized(t, run(t, "Bearer "+sign(t, testKey, c)))
}

func TestWrongIssuer(t *testing.T) {
	c := baseClaims()
	c["iss"] = "https://evil.example/realms/home"
	expectUnauthorized(t, run(t, "Bearer "+sign(t, testKey, c)))
}

func TestWrongKey(t *testing.T) {
	expectUnauthorized(t, run(t, "Bearer "+sign(t, mustKey(), baseClaims())))
}

func TestIDTokenRejected(t *testing.T) {
	c := baseClaims()
	c["typ"] = "ID"
	c["aud"] = testClientID
	expectUnauthorized(t, run(t, "Bearer "+sign(t, testKey, c)))
}

func TestRefreshTokenRejected(t *testing.T) {
	c := baseClaims()
	c["typ"] = "Refresh"
	expectUnauthorized(t, run(t, "Bearer "+sign(t, testKey, c)))
}

func TestTypAbsentRejected(t *testing.T) {
	c := baseClaims()
	delete(c, "typ")
	expectUnauthorized(t, run(t, "Bearer "+sign(t, testKey, c)))
}

func TestTypEmptyRejected(t *testing.T) {
	c := baseClaims()
	c["typ"] = ""
	expectUnauthorized(t, run(t, "Bearer "+sign(t, testKey, c)))
}

func TestEmptyClientIDRejected(t *testing.T) {
	ks := &oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{testKey.Public()}}
	for _, id := range []string{"", "  "} {
		if v, err := NewWithKeySet(testIssuer, id, []string{"thomas"}, ks); err == nil || v != nil {
			t.Errorf("NewWithKeySet(clientID %q) = %v, %v; want error", id, v, err)
		}
		// Rejected before any discovery request (the issuer is unreachable).
		if v, err := New(context.Background(), "http://127.0.0.1:1/realms/x", id, []string{"thomas"}); err == nil || v != nil || strings.Contains(err.Error(), "discovery") {
			t.Errorf("New(clientID %q) = %v, %v; want client ID error", id, v, err)
		}
	}
}

func TestUsernameCaseInsensitive(t *testing.T) {
	for _, u := range []string{"Thomas", "THOMAS", "carol", "CAROL"} {
		c := baseClaims()
		c["preferred_username"] = u
		r := run(t, "Bearer "+sign(t, testKey, c))
		if r.code != http.StatusOK || !r.called {
			t.Errorf("%s: code = %d", u, r.code)
		}
	}
}

func TestUserNotAllowed(t *testing.T) {
	c := baseClaims()
	c["preferred_username"] = "alice"
	r := run(t, "Bearer "+sign(t, testKey, c))
	if r.code != http.StatusForbidden || r.called {
		t.Fatalf("code = %d called = %v", r.code, r.called)
	}
	if r.body != `{"error":"forbidden"}` {
		t.Fatalf("body = %q", r.body)
	}
	if ct := r.header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q", ct)
	}
}

func TestMissingUsername(t *testing.T) {
	c := baseClaims()
	delete(c, "preferred_username")
	r := run(t, "Bearer "+sign(t, testKey, c))
	if r.code != http.StatusForbidden || r.called {
		t.Fatalf("code = %d called = %v", r.code, r.called)
	}
}

func TestNoHeader(t *testing.T) {
	expectUnauthorized(t, run(t, ""))
}

func TestMalformedHeader(t *testing.T) {
	for _, h := range []string{"Basic dGhvbWFzOnB3", "Bearer", "Bearer ", "Bearer not-a-jwt"} {
		t.Run(h, func(t *testing.T) { expectUnauthorized(t, run(t, h)) })
	}
}

func TestUserEmptyContext(t *testing.T) {
	if u := User(httptest.NewRequest(http.MethodGet, "/", nil).Context()); u != "" {
		t.Fatalf("User = %q", u)
	}
}
