package runnerfleet

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseBrokersWriteToken(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	writeTokenFile := filepath.Join(dir, "write-token")
	primaryToken := strings.Repeat("t", 40)
	writeToken := strings.Repeat("w", 40)
	require.NoError(t, os.WriteFile(tokenFile, []byte(primaryToken+"\n"), 0o600))
	require.NoError(t, os.WriteFile(writeTokenFile, []byte(writeToken+"\n"), 0o600))

	parse := func(t *testing.T, config string) BrokerEndpoint {
		t.Helper()
		eps, err := ParseBrokers(`[{"namespace":"builds","pool":"build","url":"https://broker.example:8443"` + config + `}]`)
		require.NoError(t, err)
		require.Len(t, eps, 1)
		return eps[0]
	}

	t.Run("a write token is kept apart from the primary token", func(t *testing.T) {
		ep := parse(t, `,"mode":"managed","token":"`+primaryToken+`","writeToken":"`+writeToken+`"`)
		assert.Equal(t, primaryToken, ep.Token)
		assert.Equal(t, writeToken, ep.WriteToken)

		ep = parse(t, `,"mode":"managed","token":"`+primaryToken+`","writeTokenFile":"`+writeTokenFile+`"`)
		assert.Equal(t, primaryToken, ep.Token)
		assert.Equal(t, writeToken, ep.WriteToken)
	})

	t.Run("writeTokenFile takes precedence over writeToken, as tokenFile does over token", func(t *testing.T) {
		ep := parse(t, `,"mode":"managed","tokenFile":"`+tokenFile+`","token":"`+strings.Repeat("x", 40)+`","writeTokenFile":"`+writeTokenFile+`","writeToken":"`+strings.Repeat("y", 40)+`"`)
		assert.Equal(t, primaryToken, ep.Token)
		assert.Equal(t, writeToken, ep.WriteToken)
	})

	t.Run("an entry without a write token writes with the read token only while it omits mode", func(t *testing.T) {
		for _, config := range []string{
			`,"token":"` + primaryToken + `"`,
			`,"tokenFile":"` + tokenFile + `"`,
			`,"token":"` + primaryToken + `","writeToken":"  "`,
		} {
			ep := parse(t, config)
			assert.Equal(t, primaryToken, ep.Token, config)
			// The fallback lives in tokenFor, so the endpoint itself records that no write token was set.
			assert.Empty(t, ep.WriteToken, config)
			assert.True(t, ep.OmitsMode(), config)
			token, err := ep.tokenFor(http.MethodPut)
			require.NoError(t, err, config)
			assert.Equal(t, primaryToken, token, config)
		}
	})

	t.Run("a malformed write token is rejected", func(t *testing.T) {
		for _, tc := range []struct{ config, wantErr string }{
			{`,"mode":"managed","writeToken":"short"`, "writeToken must be 32-128 non-whitespace characters"},
			{`,"mode":"managed","writeToken":"` + strings.Repeat("w", 32) + ` has spaces"`, "writeToken must be 32-128 non-whitespace characters"},
			{`,"mode":"managed","writeTokenFile":"` + filepath.Join(dir, "missing") + `"`, "could not read writeTokenFile"},
			// A misspelled key is refused rather than silently ignored.
			{`,"writeToke":"` + writeToken + `"`, "unknown field \"writeToke\""},
		} {
			_, err := ParseBrokers(`[{"namespace":"builds","pool":"build","url":"https://broker.example:8443","token":"` + primaryToken + `"` + tc.config + `}]`)
			require.Error(t, err, tc.config)
			assert.Contains(t, err.Error(), tc.wantErr, tc.config)
		}
	})

	t.Run("the write token alone does not make a configuration", func(t *testing.T) {
		_, err := ParseBrokers(`[{"namespace":"builds","pool":"build","url":"https://broker.example:8443","mode":"managed","writeToken":"` + writeToken + `"}]`)
		require.EqualError(t, err, "runner broker[0]: admin token must be 32-128 non-whitespace characters")
	})
}

func TestParseBrokersModes(t *testing.T) {
	dir := t.TempDir()
	readToken, writeToken := strings.Repeat("r", 40), strings.Repeat("w", 40)
	tokenFile := filepath.Join(dir, "token")
	writeTokenFile := filepath.Join(dir, "write-token")
	require.NoError(t, os.WriteFile(tokenFile, []byte(readToken+"\n"), 0o600))
	require.NoError(t, os.WriteFile(writeTokenFile, []byte(readToken+"\n"), 0o600))

	parse := func(t *testing.T, config string) (BrokerEndpoint, error) {
		t.Helper()
		eps, err := ParseBrokers(`[{"namespace":"builds","pool":"build","url":"https://broker.example:8443","token":"` + readToken + `"` + config + `}]`)
		if err != nil {
			return BrokerEndpoint{}, err
		}
		require.Len(t, eps, 1)
		return eps[0], nil
	}

	t.Run("managed mode needs a write token that differs from the read token", func(t *testing.T) {
		for _, tc := range []struct {
			name, config, wantErr string
		}{
			{"no write token", `,"mode":"managed"`, "managed mode requires a distinct write token: set writeToken or writeTokenFile"},
			{"the same inline token", `,"mode":"managed","writeToken":"` + readToken + `"`, "managed mode requires a writeToken or writeTokenFile that differs from the read token"},
			{"the same token from files", `,"mode":"managed","tokenFile":"` + tokenFile + `","writeTokenFile":"` + writeTokenFile + `"`, "managed mode requires a writeToken or writeTokenFile that differs from the read token"},
		} {
			_, err := parse(t, tc.config)
			require.ErrorContains(t, err, tc.wantErr, tc.name)
		}

		ep, err := parse(t, `,"mode":"managed","writeToken":"`+writeToken+`"`)
		require.NoError(t, err)
		assert.Equal(t, ModeManaged, ep.Mode)
		assert.False(t, ep.ReadOnly())
		assert.False(t, ep.OmitsMode())
	})

	t.Run("read-only mode takes no write token", func(t *testing.T) {
		for _, config := range []string{
			`,"mode":"read-only","writeToken":"` + writeToken + `"`,
			`,"mode":"read-only","writeTokenFile":"` + writeTokenFile + `"`,
		} {
			_, err := parse(t, config)
			require.EqualError(t, err, "runner broker[0]: read-only mode must not set writeToken or writeTokenFile: argo-server never sends a change to this broker", config)
		}

		ep, err := parse(t, `,"mode":"read-only"`)
		require.NoError(t, err)
		assert.Equal(t, ModeReadOnly, ep.Mode)
		assert.Empty(t, ep.WriteToken)
		assert.True(t, ep.ReadOnly())
	})

	t.Run("an unknown mode is refused", func(t *testing.T) {
		for _, mode := range []string{"managed ", "Managed", "legacy", "write"} {
			_, err := parse(t, `,"mode":"`+mode+`"`)
			require.EqualError(t, err, `runner broker[0]: mode must be "read-only" or "managed"; got "`+mode+`"`, mode)
		}
	})

	t.Run("an omitted mode is the legacy handling", func(t *testing.T) {
		ep, err := parse(t, "")
		require.NoError(t, err)
		assert.True(t, ep.OmitsMode())
		assert.False(t, ep.ReadOnly())
		assert.Empty(t, ep.WriteToken)
	})
}

func TestBrokerEndpointTokenFor(t *testing.T) {
	ep := BrokerEndpoint{Mode: ModeManaged, Token: "read", WriteToken: "write"}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		token, err := ep.tokenFor(method)
		require.NoError(t, err)
		assert.Equal(t, "read", token, method)
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		token, err := ep.tokenFor(method)
		require.NoError(t, err)
		assert.Equal(t, "write", token, method)
	}

	// A read-only endpoint answers a change with no token at all, so no request can be built.
	ep = BrokerEndpoint{Mode: ModeReadOnly, Token: "read"}
	token, err := ep.tokenFor(http.MethodGet)
	require.NoError(t, err)
	assert.Equal(t, "read", token)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		_, err := ep.tokenFor(method)
		assert.ErrorIs(t, err, errReadOnly, method)
	}

	// A legacy endpoint built without a write token authorizes writes with the read token.
	ep = BrokerEndpoint{Token: "read"}
	token, err = ep.tokenFor(http.MethodPut)
	require.NoError(t, err)
	assert.Equal(t, "read", token)

	// Managed mode never falls back: without its distinct write token a change is refused.
	ep = BrokerEndpoint{Mode: ModeManaged, Token: "read"}
	_, err = ep.tokenFor(http.MethodPut)
	assert.ErrorIs(t, err, errNoWriteToken)
}

func TestLegacyModeWarningNamesNoSecret(t *testing.T) {
	assert.Contains(t, LegacyModeWarning, `"mode": "read-only"`)
	assert.Contains(t, LegacyModeWarning, `"mode": "managed"`)
	assert.Contains(t, LegacyModeWarning, "deprecated")
	// The warning is a constant: a pool is identified by log fields, never by a token or URL.
	assert.NotContains(t, LegacyModeWarning, "token\":\"")
	assert.Equal(t, []Mode{ModeReadOnly, ModeManaged}, Modes)
}
