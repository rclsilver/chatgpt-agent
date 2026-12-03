// Package auth verifies Keycloak bearer tokens on API requests.
package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
)

// Verifier checks Keycloak access tokens and restricts access to a list of
// users (preferred_username).
type Verifier struct {
	verifier *oidc.IDTokenVerifier
	clientID string
	allowed  map[string]struct{}
}

type ctxKey struct{}

// New builds a Verifier using OIDC discovery on issuer. clientID must not be
// empty: it is compared with the token's azp claim.
func New(ctx context.Context, issuer, clientID string, allowed []string) (*Verifier, error) {
	if err := checkClientID(clientID); err != nil {
		return nil, err
	}
	provider, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, fmt.Errorf("oidc discovery: %w", err)
	}
	// Keycloak access tokens carry aud "account" (or none); the client is
	// checked through azp instead.
	v := provider.Verifier(&oidc.Config{SkipClientIDCheck: true})
	return newVerifier(v, clientID, allowed), nil
}

// NewWithKeySet builds a Verifier with a fixed key set (tests).
func NewWithKeySet(issuer, clientID string, allowed []string, ks oidc.KeySet) (*Verifier, error) {
	if err := checkClientID(clientID); err != nil {
		return nil, err
	}
	v := oidc.NewVerifier(issuer, ks, &oidc.Config{SkipClientIDCheck: true})
	return newVerifier(v, clientID, allowed), nil
}

func checkClientID(id string) error {
	if strings.TrimSpace(id) == "" {
		return errors.New("auth: empty OIDC client ID")
	}
	return nil
}

// newVerifier normalizes allowed usernames (trimmed, lowercased): Keycloak
// usernames are case-insensitive.
func newVerifier(v *oidc.IDTokenVerifier, clientID string, allowed []string) *Verifier {
	set := make(map[string]struct{}, len(allowed))
	for _, u := range allowed {
		if u = strings.ToLower(strings.TrimSpace(u)); u != "" {
			set[u] = struct{}{}
		}
	}
	return &Verifier{verifier: v, clientID: clientID, allowed: set}
}

type claims struct {
	AZP      string `json:"azp"`
	Typ      string `json:"typ"`
	Username string `json:"preferred_username"`
}

// Middleware rejects requests without a valid bearer token (401) or from a
// user not in the allowed list (403). The token itself is never logged.
func (v *Verifier) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, ok := bearer(r.Header.Get("Authorization"))
		if !ok {
			unauthorized(w)
			return
		}
		tok, err := v.verifier.Verify(r.Context(), raw)
		if err != nil {
			unauthorized(w)
			return
		}
		var c claims
		if err := tok.Claims(&c); err != nil {
			unauthorized(w)
			return
		}
		if c.AZP != v.clientID {
			unauthorized(w)
			return
		}
		// Keycloak sets typ on its tokens: only access tokens are accepted.
		// An absent typ is rejected too.
		if c.Typ != "Bearer" {
			unauthorized(w)
			return
		}
		user := strings.ToLower(c.Username)
		if _, ok := v.allowed[user]; !ok || user == "" {
			writeError(w, http.StatusForbidden, "forbidden")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, user)))
	})
}

// User returns the authenticated preferred_username (lowercased), or "" if none.
func User(ctx context.Context) string {
	u, _ := ctx.Value(ctxKey{}).(string)
	return u
}

func bearer(h string) (string, bool) {
	scheme, token, ok := strings.Cut(h, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeError(w, http.StatusUnauthorized, "unauthorized")
}

func writeError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	fmt.Fprintf(w, "{\"error\":%q}\n", msg)
}
