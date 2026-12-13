package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/argoproj/argo-workflows/v4/runner/broker"
)

const (
	identityModeEnv      = "BROKER_IDENTITY_MODE"
	identityIssuerEnv    = "BROKER_IDENTITY_ISSUER"
	identityAudienceEnv  = "BROKER_IDENTITY_AUDIENCE"
	identityKeyFileEnv   = "BROKER_IDENTITY_KEY_FILE"
	identityTokenFileEnv = "BROKER_IDENTITY_TOKEN_FILE"
	identityTimeoutEnv   = "BROKER_IDENTITY_TIMEOUT"
)

// identityConfigFromEnv builds the opt-in external verifier configuration.
// The default and an explicit "off" keep the legacy behaviour and ignore the
// other identity variables, so rolling back is a single setting. "required"
// reads every setting now and fails before the broker opens its listener when
// one is missing or the key file is unusable, rather than serving unverified
// submissions.
func identityConfigFromEnv() (*broker.IdentityConfig, string, error) {
	mode := strings.ToLower(strings.TrimSpace(os.Getenv(identityModeEnv)))
	switch mode {
	case "", broker.IdentityModeOff:
		return nil, "", nil
	case broker.IdentityModeRequired:
	default:
		return nil, "", fmt.Errorf("invalid %s %q: use %q or %q", identityModeEnv, mode, broker.IdentityModeOff, broker.IdentityModeRequired)
	}
	issuer := strings.TrimSpace(os.Getenv(identityIssuerEnv))
	audience := strings.TrimSpace(os.Getenv(identityAudienceEnv))
	keyFile := strings.TrimSpace(os.Getenv(identityKeyFileEnv))
	if issuer == "" || audience == "" || keyFile == "" {
		return nil, "", fmt.Errorf("%s=%s needs %s, %s and %s", identityModeEnv, broker.IdentityModeRequired, identityIssuerEnv, identityAudienceEnv, identityKeyFileEnv)
	}
	keys, err := readIdentityKeys(keyFile)
	if err != nil {
		return nil, "", err
	}
	token := ""
	if path := strings.TrimSpace(os.Getenv(identityTokenFileEnv)); path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, "", errors.New("could not read " + identityTokenFileEnv)
		}
		token = strings.TrimSpace(string(raw))
		if token == "" {
			return nil, "", errors.New(identityTokenFileEnv + " is empty")
		}
	}
	timeout := time.Duration(0)
	if value := strings.TrimSpace(os.Getenv(identityTimeoutEnv)); value != "" {
		timeout, err = time.ParseDuration(value)
		if err != nil {
			return nil, "", errors.New("invalid " + identityTimeoutEnv + ": must be a duration such as 2s")
		}
	}
	return &broker.IdentityConfig{Issuer: issuer, Audience: audience, Keys: keys, Token: token, Timeout: timeout}, keyFile, nil
}

// readIdentityKeys reads one pinned-key file. Errors name the file, line or
// key ID, never the key material.
func readIdentityKeys(path string) (*broker.IdentityKeys, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("could not read " + identityKeyFileEnv)
	}
	return broker.ParseIdentityKeys(string(raw))
}
