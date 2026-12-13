package broker

import (
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	forkcontracts "github.com/argoproj/argo-workflows/v4/hack/fork-contracts"
)

// TestForkContractBrokerAdmin pins the broker admin surface: bearer auth,
// scope-gated routes, method and validation statuses, and snapshots that
// never carry a token or a credential value.
func TestForkContractBrokerAdmin(t *testing.T) {
	doc, err := forkcontracts.Load("broker-admin")
	require.NoError(t, err)

	pluginToken := strings.Repeat("p", 40)
	legacyToken := strings.Repeat("a", 40)
	readerToken := strings.Repeat("r", 40)
	writerToken := strings.Repeat("w", 40)
	base := Config{Namespace: "builds", Pool: "build", PluginToken: pluginToken, Concurrency: 4}

	disabled, err := NewServer(&sql.DB{}, base)
	require.NoError(t, err)

	legacyConfig := base
	legacyConfig.Admin = mustAdmin(t, AdminConfig{Token: legacyToken})
	legacy, err := NewServer(&sql.DB{}, legacyConfig)
	require.NoError(t, err)

	scopedConfig := base
	scopedConfig.Admin = mustAdmin(t, AdminConfig{TokensFile: testTokens(t,
		AdminTokenEntry{Token: readerToken, Scopes: []Scope{ScopeFleetRead, ScopeLogsRead, ScopeCredentialsRead}},
		AdminTokenEntry{Token: writerToken, Scopes: []Scope{ScopeFleetWrite, ScopeCredentialsWrite, ScopeTokensWrite}},
	)})
	scopedConfig.CredentialKeys = testKeyring(t, "k7", 7)
	scoped, err := NewServer(&sql.DB{}, scopedConfig)
	require.NoError(t, err)

	serverFor := func(setup string) *Server {
		switch setup {
		case "disabled":
			return disabled
		case "scoped":
			return scoped
		case "legacy":
			return legacy
		}
		t.Fatalf("unknown setup %q", setup)
		return nil
	}
	tokenFor := func(auth string) string {
		switch auth {
		case "reader":
			return readerToken
		case "writer":
			return writerToken
		case "legacy":
			return legacyToken
		case "wrong":
			return strings.Repeat("x", 40)
		case "none", "":
			return ""
		}
		t.Fatalf("unknown auth %q", auth)
		return ""
	}

	for _, tc := range doc.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			require.True(t, strings.HasPrefix(tc.Target, AdminPathPrefix), "%s targets %s, want the production admin prefix %s", tc.Name, tc.Target, AdminPathPrefix)
			request := httptest.NewRequest(tc.Method, tc.Target, strings.NewReader(tc.Body))
			if token := tokenFor(tc.Auth); token != "" {
				request.Header.Set("Authorization", "Bearer "+token)
			}
			recorder := httptest.NewRecorder()
			serverFor(tc.Setup).ServeHTTP(recorder, request)

			observation := forkcontracts.Observation{Status: recorder.Code, Header: recorder.Header(), Body: recorder.Body.Bytes()}
			require.NoError(t, tc.Check(observation))
			require.NoError(t, forkcontracts.CheckExcluded(observation.Body, doc.ExcludedSensitive))
		})
	}

	fixed := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	workerID := "r-11111111111111111111111111111111"
	responses := map[string]any{
		"fleet-snapshot": FleetSnapshot{
			Namespace: "builds", Pool: "build", Concurrency: 4,
			Health:     PoolHealth{Status: "healthy", EnrolledWorkers: 1, OnlineWorkers: 1, Concurrency: 4, EffectiveCapacity: 4},
			Workers:    []WorkerStatus{},
			ActiveJobs: []ActiveJob{},
			ServerTime: fixed,
		},
		"log-chunk":       LogChunkResponse{Data: "中\n", Raw: []byte("中\n"), Offset: 0, NextOffset: 4, WorkerID: workerID},
		"credential-list": CredentialList{Credentials: []CredentialMetadata{}},
		"drain-request":   DrainRequest{Draining: boolPtr(true)},
	}
	for _, wire := range doc.Responses {
		t.Run("response/"+wire.Name, func(t *testing.T) {
			value, ok := responses[wire.Name]
			require.True(t, ok, "fixture response %q has no implementation value", wire.Name)
			raw, err := json.Marshal(value)
			require.NoError(t, err)
			require.NoError(t, forkcontracts.CheckWire([]byte(wire.JSON), raw))
			require.NoError(t, forkcontracts.CheckFields(raw, wire.Fields))
			require.NoError(t, forkcontracts.CheckExcluded(raw, wire.ExcludedSensitive))
		})
	}

	for _, wire := range doc.Requests {
		t.Run("request/"+wire.Name, func(t *testing.T) {
			var request DrainRequest
			require.NoError(t, json.Unmarshal([]byte(wire.JSON), &request))
			raw, err := json.Marshal(request)
			require.NoError(t, err)
			require.NoError(t, forkcontracts.CheckWire([]byte(wire.JSON), raw))
			require.NoError(t, forkcontracts.CheckFields(raw, wire.Fields))
			require.NoError(t, forkcontracts.CheckExcluded(raw, wire.ExcludedSensitive))
		})
	}
}

func boolPtr(value bool) *bool { return &value }
