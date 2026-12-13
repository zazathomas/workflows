package main

import (
	"crypto/ed25519"
	"database/sql"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/argoproj/argo-workflows/v4/runner/broker"
)

func clearIdentityEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{identityModeEnv, identityIssuerEnv, identityAudienceEnv, identityKeyFileEnv, identityTokenFileEnv, identityTimeoutEnv} {
		t.Setenv(name, "")
	}
}

func writeTestFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestIdentityConfigFromEnv covers the opt-in switch: the default and an
// explicit "off" keep the legacy behaviour, while "required" fails before the
// broker serves anything when a setting is missing or unusable.
func TestIdentityConfigFromEnv(t *testing.T) {
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	keyLine := "k1:" + base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
	keyFile := writeTestFile(t, "identity-keys", "# rotation\n"+keyLine+"\n")
	tokenFile := writeTestFile(t, "identity-token", "issuer-token\n")

	t.Run("legacy default", func(t *testing.T) {
		clearIdentityEnv(t)
		cfg, file, err := identityConfigFromEnv()
		if err != nil || cfg != nil || file != "" {
			t.Fatalf("config = %+v, file = %q, err = %v", cfg, file, err)
		}
	})
	t.Run("explicit off ignores identity variables", func(t *testing.T) {
		clearIdentityEnv(t)
		t.Setenv(identityModeEnv, "off")
		t.Setenv(identityIssuerEnv, "https://issuer.example/assert")
		t.Setenv(identityKeyFileEnv, keyFile)
		cfg, _, err := identityConfigFromEnv()
		if err != nil || cfg != nil {
			t.Fatalf("config = %+v, err = %v", cfg, err)
		}
	})
	t.Run("required", func(t *testing.T) {
		clearIdentityEnv(t)
		t.Setenv(identityModeEnv, "required")
		t.Setenv(identityIssuerEnv, "https://issuer.example/assert")
		t.Setenv(identityAudienceEnv, "runner-broker")
		t.Setenv(identityKeyFileEnv, keyFile)
		t.Setenv(identityTokenFileEnv, tokenFile)
		t.Setenv(identityTimeoutEnv, "1500ms")
		cfg, file, err := identityConfigFromEnv()
		if err != nil {
			t.Fatal(err)
		}
		if file != keyFile || cfg.Issuer != "https://issuer.example/assert" || cfg.Audience != "runner-broker" || cfg.TokenFile != tokenFile || cfg.Timeout != 1500*time.Millisecond {
			t.Fatalf("config = %+v, file = %q", cfg, file)
		}
		if ids := cfg.Keys.IDs(); len(ids) != 1 || ids[0] != "k1" {
			t.Fatalf("keys = %v", ids)
		}
	})
	for name, tc := range map[string]struct {
		setup func(*testing.T)
		want  string
	}{
		"unknown mode": {
			setup: func(t *testing.T) { t.Setenv(identityModeEnv, "sometimes") },
			want:  identityModeEnv,
		},
		"missing settings": {
			setup: func(t *testing.T) {
				t.Setenv(identityModeEnv, "required")
				t.Setenv(identityIssuerEnv, "https://issuer.example/assert")
			},
			want: identityKeyFileEnv,
		},
		"unreadable key file": {
			setup: func(t *testing.T) {
				t.Setenv(identityModeEnv, "required")
				t.Setenv(identityIssuerEnv, "https://issuer.example/assert")
				t.Setenv(identityAudienceEnv, "runner-broker")
				t.Setenv(identityKeyFileEnv, filepath.Join(t.TempDir(), "absent"))
			},
			want: identityKeyFileEnv,
		},
		"empty key file": {
			setup: func(t *testing.T) {
				t.Setenv(identityModeEnv, "required")
				t.Setenv(identityIssuerEnv, "https://issuer.example/assert")
				t.Setenv(identityAudienceEnv, "runner-broker")
				t.Setenv(identityKeyFileEnv, writeTestFile(t, "empty", "\n"))
			},
			want: "names no keys",
		},
		"unreadable token file": {
			setup: func(t *testing.T) {
				t.Setenv(identityModeEnv, "required")
				t.Setenv(identityIssuerEnv, "https://issuer.example/assert")
				t.Setenv(identityAudienceEnv, "runner-broker")
				t.Setenv(identityKeyFileEnv, keyFile)
				t.Setenv(identityTokenFileEnv, filepath.Join(t.TempDir(), "absent"))
			},
			want: identityTokenFileEnv,
		},
		"empty token file": {
			setup: func(t *testing.T) {
				t.Setenv(identityModeEnv, "required")
				t.Setenv(identityIssuerEnv, "https://issuer.example/assert")
				t.Setenv(identityAudienceEnv, "runner-broker")
				t.Setenv(identityKeyFileEnv, keyFile)
				t.Setenv(identityTokenFileEnv, writeTestFile(t, "empty-token", "\n"))
			},
			want: "empty",
		},
		"bad timeout": {
			setup: func(t *testing.T) {
				t.Setenv(identityModeEnv, "required")
				t.Setenv(identityIssuerEnv, "https://issuer.example/assert")
				t.Setenv(identityAudienceEnv, "runner-broker")
				t.Setenv(identityKeyFileEnv, keyFile)
				t.Setenv(identityTimeoutEnv, "soon")
			},
			want: identityTimeoutEnv,
		},
	} {
		t.Run(name, func(t *testing.T) {
			clearIdentityEnv(t)
			tc.setup(t)
			_, _, err := identityConfigFromEnv()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to mention %q", err, tc.want)
			}
			if strings.Contains(err.Error(), keyLine) {
				t.Fatalf("error echoes key material: %v", err)
			}
		})
	}
}

// TestReloaderIdentityKeys rotates the pinned keys under SIGHUP and keeps the
// current keys when the new file is invalid.
func TestReloaderIdentityKeys(t *testing.T) {
	_, first, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, second, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	k1 := "k1:" + base64.StdEncoding.EncodeToString(first.Public().(ed25519.PublicKey))
	k2 := "k2:" + base64.StdEncoding.EncodeToString(second.Public().(ed25519.PublicKey))
	keys, err := broker.ParseIdentityKeys(k1)
	if err != nil {
		t.Fatal(err)
	}
	b, err := broker.NewServer(&sql.DB{}, broker.Config{
		Namespace: "builds", Pool: "build", PluginToken: strings.Repeat("p", 40), Concurrency: 4,
		Identity: &broker.IdentityConfig{Issuer: "https://issuer.example/assert", Audience: "runner-broker", Keys: keys},
	})
	if err != nil {
		t.Fatal(err)
	}
	keyFile := writeTestFile(t, "identity-keys", k1)
	r := reloader{broker: b, identityKeyFile: keyFile}
	if err := r.reload(t.Context()); err != nil {
		t.Fatalf("unchanged keys: %v", err)
	}
	// Overlapping rotation, then a malformed file that keeps the last good keys.
	if err := os.WriteFile(keyFile, []byte(k2+"\n"+k1+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.reload(t.Context()); err != nil {
		t.Fatalf("rotated keys: %v", err)
	}
	if err := os.WriteFile(keyFile, []byte("k2:short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = r.reload(t.Context())
	if err == nil || !strings.Contains(err.Error(), "identity keys unchanged") {
		t.Fatalf("error = %v", err)
	}
	if strings.Contains(err.Error(), k2) {
		t.Fatalf("error echoes key material: %v", err)
	}
}
