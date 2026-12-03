package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func required() map[string]string {
	return map[string]string{
		"PUBLIC_URL":         "https://chatgpt-agent.example.net",
		"IMMICH_URL":         "http://immich:2283",
		"IMMICH_API_KEY":     "secret",
		"OIDC_ISSUER":        "https://sso.example.net/realms/home",
		"OIDC_ALLOWED_USERS": "thomas",
	}
}

func getenv(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadDefaults(t *testing.T) {
	c, err := Load(getenv(required()))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.Listen != ":8080" {
		t.Errorf("Listen = %q, want :8080", c.Listen)
	}
	if c.DataDir != "/data" {
		t.Errorf("DataDir = %q, want /data", c.DataDir)
	}
	if c.CartMax != 10 {
		t.Errorf("CartMax = %d, want 10", c.CartMax)
	}
	if c.UploadTTL != 10*time.Minute {
		t.Errorf("UploadTTL = %v, want 10m", c.UploadTTL)
	}
	if c.OIDCClientID != "chatgpt-agent" {
		t.Errorf("OIDCClientID = %q, want chatgpt-agent", c.OIDCClientID)
	}
}

func TestLoadMissingRequired(t *testing.T) {
	for _, name := range []string{"PUBLIC_URL", "IMMICH_URL", "IMMICH_API_KEY", "OIDC_ISSUER", "OIDC_ALLOWED_USERS"} {
		t.Run(name, func(t *testing.T) {
			env := required()
			env[name] = ""
			_, err := Load(getenv(env))
			if err == nil {
				t.Fatalf("expected error when %s is empty", name)
			}
			if !strings.Contains(err.Error(), name) {
				t.Errorf("error %q does not mention %s", err, name)
			}
		})
	}
}

func TestLoadAllowedUsers(t *testing.T) {
	env := required()
	env["OIDC_ALLOWED_USERS"] = "thomas, alice"
	c, err := Load(getenv(env))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := []string{"thomas", "alice"}; !reflect.DeepEqual(c.OIDCAllowedUsers, want) {
		t.Errorf("OIDCAllowedUsers = %q, want %q", c.OIDCAllowedUsers, want)
	}
}

func TestLoadOverrides(t *testing.T) {
	env := required()
	env["LISTEN"] = ":9000"
	env["CART_MAX"] = "5"
	env["UPLOAD_TTL"] = "2m"
	c, err := Load(getenv(env))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.Listen != ":9000" || c.CartMax != 5 || c.UploadTTL != 2*time.Minute {
		t.Errorf("overrides not applied: %+v", c)
	}
}

func TestLoadInvalidValues(t *testing.T) {
	for name, val := range map[string]string{"CART_MAX": "zero", "UPLOAD_TTL": "soon"} {
		t.Run(name, func(t *testing.T) {
			env := required()
			env[name] = val
			_, err := Load(getenv(env))
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("expected error mentioning %s, got %v", name, err)
			}
		})
	}
}

func TestLoadInvalidURLs(t *testing.T) {
	for _, name := range []string{"PUBLIC_URL", "IMMICH_URL"} {
		for _, val := range []string{"immich:2283", "/relative/path", "ftp://host", "https://", "not a url"} {
			t.Run(name+"="+val, func(t *testing.T) {
				env := required()
				env[name] = val
				_, err := Load(getenv(env))
				if err == nil || !strings.Contains(err.Error(), name) {
					t.Errorf("expected error mentioning %s for %q, got %v", name, val, err)
				}
			})
		}
	}
}
