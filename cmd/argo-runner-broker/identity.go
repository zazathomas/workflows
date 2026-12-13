package main

import (
	"errors"
	"fmt"
	"io"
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
	// maxIdentityTokenFileBytes bounds one read of the issuer bearer file.
	maxIdentityTokenFileBytes = 4096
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
	tokenFile := strings.TrimSpace(os.Getenv(identityTokenFileEnv))
	if tokenFile != "" {
		// Validate the credential at startup, then re-read it on every issuer
		// exchange so an external rotation needs no broker restart.
		if _, err := readIdentityToken(tokenFile); err != nil {
			return nil, "", err
		}
	}
	timeout := time.Duration(0)
	if value := strings.TrimSpace(os.Getenv(identityTimeoutEnv)); value != "" {
		timeout, err = time.ParseDuration(value)
		if err != nil {
			return nil, "", errors.New("invalid " + identityTimeoutEnv + ": must be a duration such as 2s")
		}
	}
	return &broker.IdentityConfig{Issuer: issuer, Audience: audience, Keys: keys, TokenFile: tokenFile, Timeout: timeout}, keyFile, nil
}

// readIdentityToken reads one bounded bearer credential. It is called at
// startup and by the verifier on every exchange, so a replaced file takes
// effect without a restart. Errors never echo the value.
func readIdentityToken(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", errors.New("could not read " + identityTokenFileEnv)
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxIdentityTokenFileBytes+1))
	if err != nil || len(raw) > maxIdentityTokenFileBytes {
		return "", errors.New(identityTokenFileEnv + " is unreadable or larger than 4096 bytes")
	}
	token := strings.TrimSpace(string(raw))
	if token == "" || strings.ContainsFunc(token, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", errors.New(identityTokenFileEnv + " is empty or contains control characters")
	}
	return token, nil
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
