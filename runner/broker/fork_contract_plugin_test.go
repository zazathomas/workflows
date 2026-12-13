package broker

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	forkcontracts "github.com/argoproj/argo-workflows/v4/hack/fork-contracts"
	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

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

	var forwarded submission
	brokerServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, SubmitPath, r.URL.Path)
		require.Equal(t, "Bearer "+brokerToken, r.Header.Get("Authorization"))
		var in submission
		require.NoError(t, json.NewDecoder(r.Body).Decode(&in))
		if in.Node == "other" {
			http.Error(w, "node must be the workflow name or a child of it", http.StatusBadRequest)
			return
		}
		forwarded = in
		reply(w, http.StatusOK, outcome{Result: &api.Result{
			Phase: api.PhaseSucceeded, Message: "done",
			OutputParameters: []api.OutputParameter{{Name: "digest", Value: "sha256:abc"}},
		}})
	}))
	t.Cleanup(brokerServer.Close)
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: brokerServer.Certificate().Raw}))
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caFile, []byte(strings.Repeat(ca, 1+200000/len(ca))), 0o600))
	t.Setenv("BROKER_CA_FILE", caFile)

	plugin, err := NewPlugin(brokerServer.URL, brokerToken, argoTokenFile, "builds", "build")
	require.NoError(t, err)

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
