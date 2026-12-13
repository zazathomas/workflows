package broker

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	forkcontracts "github.com/argoproj/argo-workflows/v4/hack/fork-contracts"
	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

type pluginCall struct {
	path, auth string
	in         submission
	decodeErr  error
}

// TestForkContractRunnerPlugin pins the executor plugin surface: agent-token
// auth, strict runner template decoding, broker forwarding and outcome
// translation, with neither token leaking into a response.
func TestForkContractRunnerPlugin(t *testing.T) {
	doc, err := forkcontracts.Load("runner-plugin")
	require.NoError(t, err)

	const argoToken = "argo-secret"
	brokerToken := strings.Repeat("b", 40)
	argoTokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(argoTokenFile, []byte(argoToken+"\n"), 0o600))

	var (
		mu    sync.Mutex
		calls []pluginCall
	)
	brokerServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := pluginCall{path: r.URL.Path, auth: r.Header.Get("Authorization")}
		call.decodeErr = json.NewDecoder(r.Body).Decode(&call.in)
		mu.Lock()
		calls = append(calls, call)
		mu.Unlock()
		if call.decodeErr != nil {
			http.Error(w, "invalid submission", http.StatusBadRequest)
			return
		}
		if call.in.Node == "other" {
			http.Error(w, "node must be the workflow name or a child of it", http.StatusBadRequest)
			return
		}
		reply(w, http.StatusOK, outcome{Result: &api.Result{
			Phase: api.PhaseSucceeded, Message: "done",
			OutputParameters: []api.OutputParameter{{Name: "digest", Value: "sha256:abc"}},
		}})
	}))
	t.Cleanup(brokerServer.Close)
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: brokerServer.Certificate().Raw}))

	plugin, err := NewPlugin(brokerServer.URL, brokerToken, argoTokenFile, "builds", "build", ca)
	require.NoError(t, err)
	for _, tc := range doc.Cases {
		if tc.Name == "unknown-path" {
			continue
		}
		require.Equal(t, PluginPath, tc.Target, "case %s must target the production plugin route", tc.Name)
	}

	for _, tc := range doc.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			request := httptest.NewRequest(tc.Method, tc.Target, strings.NewReader(tc.Body))
			if tc.Auth == "argo" {
				request.Header.Set("Authorization", "Bearer "+argoToken)
			} else {
				request.Header.Set("Authorization", "Bearer wrong")
			}
			recorder := httptest.NewRecorder()
			plugin.ServeHTTP(recorder, request)

			observation := forkcontracts.Observation{Status: recorder.Code, Header: recorder.Header(), Body: recorder.Body.Bytes()}
			require.NoError(t, tc.Check(observation))
			require.NoError(t, forkcontracts.CheckExcluded(observation.Body, doc.ExcludedSensitive))
		})
	}

	mu.Lock()
	captured := append([]pluginCall(nil), calls...)
	mu.Unlock()
	require.NotEmpty(t, captured)
	var forwarded *submission
	for i := range captured {
		assert.Equal(t, SubmitPath, captured[i].path)
		assert.Equal(t, "Bearer "+brokerToken, captured[i].auth)
		require.NoError(t, captured[i].decodeErr)
		if captured[i].in.Node == "workflow.remote" {
			forwarded = &captured[i].in
		}
	}
	require.NotNil(t, forwarded, "the broker must receive the successful remote step")

	success, err := doc.Case("runner-success")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, success.Status)
	wire, err := forkcontracts.WireNamed(doc.Requests, "broker-submission")
	require.NoError(t, err)
	raw, err := json.Marshal(forwarded)
	require.NoError(t, err)
	require.NoError(t, forkcontracts.CheckWire([]byte(wire.JSON), raw))
	require.NoError(t, forkcontracts.CheckFields(raw, wire.Fields))
	require.NoError(t, forkcontracts.CheckExcluded(raw, wire.ExcludedSensitive))
}
