// Package config loads the service configuration from environment variables.
package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Config is the service configuration.
type Config struct {
	Listen           string
	PublicURL        string
	DataDir          string
	ImmichURL        string
	ImmichAPIKey     string
	OIDCIssuer       string
	OIDCClientID     string
	OIDCAllowedUsers []string
	CartMax          int
	UploadTTL        time.Duration
}

// Load builds a Config from getenv (usually os.Getenv).
func Load(getenv func(string) string) (Config, error) {
	get := func(name, def string) string {
		if v := strings.TrimSpace(getenv(name)); v != "" {
			return v
		}
		return def
	}

	c := Config{
		Listen:       get("LISTEN", ":8080"),
		PublicURL:    strings.TrimRight(get("PUBLIC_URL", ""), "/"),
		DataDir:      get("DATA_DIR", "/data"),
		ImmichURL:    strings.TrimRight(get("IMMICH_URL", ""), "/"),
		ImmichAPIKey: get("IMMICH_API_KEY", ""),
		OIDCIssuer:   get("OIDC_ISSUER", ""),
		OIDCClientID: get("OIDC_CLIENT_ID", "chatgpt-agent"),
	}

	for _, u := range strings.Split(get("OIDC_ALLOWED_USERS", ""), ",") {
		if u = strings.TrimSpace(u); u != "" {
			c.OIDCAllowedUsers = append(c.OIDCAllowedUsers, u)
		}
	}

	var missing []string
	for _, r := range []struct {
		name string
		ok   bool
	}{
		{"PUBLIC_URL", c.PublicURL != ""},
		{"IMMICH_URL", c.ImmichURL != ""},
		{"IMMICH_API_KEY", c.ImmichAPIKey != ""},
		{"OIDC_ISSUER", c.OIDCIssuer != ""},
		{"OIDC_ALLOWED_USERS", len(c.OIDCAllowedUsers) > 0},
	} {
		if !r.ok {
			missing = append(missing, r.name)
		}
	}
	if len(missing) > 0 {
		return Config{}, fmt.Errorf("missing required environment variables: %s", strings.Join(missing, ", "))
	}

	cartMax, err := strconv.Atoi(get("CART_MAX", "10"))
	if err != nil || cartMax < 1 {
		return Config{}, fmt.Errorf("CART_MAX must be a positive integer")
	}
	c.CartMax = cartMax

	ttl, err := time.ParseDuration(get("UPLOAD_TTL", "10m"))
	if err != nil || ttl <= 0 {
		return Config{}, fmt.Errorf("UPLOAD_TTL must be a positive duration (e.g. 10m)")
	}
	c.UploadTTL = ttl

	return c, nil
}
