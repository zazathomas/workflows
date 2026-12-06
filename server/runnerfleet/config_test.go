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
		ep := parse(t, `,"token":"`+primaryToken+`","writeToken":"`+writeToken+`"`)
		assert.Equal(t, primaryToken, ep.Token)
		assert.Equal(t, writeToken, ep.WriteToken)

		ep = parse(t, `,"token":"`+primaryToken+`","writeTokenFile":"`+writeTokenFile+`"`)
		assert.Equal(t, primaryToken, ep.Token)
		assert.Equal(t, writeToken, ep.WriteToken)
	})

	t.Run("writeTokenFile takes precedence over writeToken, as tokenFile does over token", func(t *testing.T) {
		ep := parse(t, `,"tokenFile":"`+tokenFile+`","token":"`+strings.Repeat("x", 40)+`","writeTokenFile":"`+writeTokenFile+`","writeToken":"`+strings.Repeat("y", 40)+`"`)
		assert.Equal(t, primaryToken, ep.Token)
		assert.Equal(t, writeToken, ep.WriteToken)
	})

	t.Run("the primary token authorizes writes when no write token is configured", func(t *testing.T) {
		for _, config := range []string{
			`,"token":"` + primaryToken + `"`,
			`,"tokenFile":"` + tokenFile + `"`,
			`,"token":"` + primaryToken + `","writeToken":"  "`,
		} {
			ep := parse(t, config)
			assert.Equal(t, primaryToken, ep.Token, config)
			assert.Equal(t, primaryToken, ep.WriteToken, config)
		}
	})

	t.Run("a malformed write token is rejected", func(t *testing.T) {
		for _, tc := range []struct{ config, wantErr string }{
			{`,"writeToken":"short"`, "writeToken must be 32-128 non-whitespace characters"},
			{`,"writeToken":"` + strings.Repeat("w", 32) + ` has spaces"`, "writeToken must be 32-128 non-whitespace characters"},
			{`,"writeTokenFile":"` + filepath.Join(dir, "missing") + `"`, "could not read writeTokenFile"},
			// A misspelled key is refused rather than silently ignored.
			{`,"writeToke":"` + writeToken + `"`, "unknown field \"writeToke\""},
		} {
			_, err := ParseBrokers(`[{"namespace":"builds","pool":"build","url":"https://broker.example:8443","token":"` + primaryToken + `"` + tc.config + `}]`)
			require.Error(t, err, tc.config)
			assert.Contains(t, err.Error(), tc.wantErr, tc.config)
		}
	})

	t.Run("the write token alone does not make a configuration", func(t *testing.T) {
		_, err := ParseBrokers(`[{"namespace":"builds","pool":"build","url":"https://broker.example:8443","writeToken":"` + writeToken + `"}]`)
		require.EqualError(t, err, "runner broker[0]: admin token must be 32-128 non-whitespace characters")
	})
}

func TestBrokerEndpointTokenFor(t *testing.T) {
	ep := BrokerEndpoint{Token: "read", WriteToken: "write"}
	assert.Equal(t, "read", ep.tokenFor(http.MethodGet))
	assert.Equal(t, "read", ep.tokenFor(http.MethodHead))
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		assert.Equal(t, "write", ep.tokenFor(method), method)
	}

	// An endpoint built without a write token authorizes writes with the primary token.
	ep = BrokerEndpoint{Token: "read"}
	assert.Equal(t, "read", ep.tokenFor(http.MethodPut))
}
