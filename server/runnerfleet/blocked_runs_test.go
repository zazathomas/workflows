package runnerfleet

import (
	"fmt"
	"github.com/stretchr/testify/require"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBlockedRunsObserverScope(t *testing.T) {
	h := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/admin/fleet" {
			t.Error("expected a fleet read")
		}
		fmt.Fprint(w, `{"namespace":"team","pool":"linux","activeJobs":[{"namespace":"team","workflowName":"run","workflowUID":"uid","state":"queued","schedulingReason":"pool-full"},{"namespace":"team","workflowName":"healthy","workflowUID":"uid2","state":"running"},{"namespace":"other","workflowName":"outside","workflowUID":"uid3","state":"queued","schedulingReason":"busy"}]}`)
	}))
	defer h.Close()
	ep := BrokerEndpoint{Namespace: "team", Pool: "linux", BaseURL: h.URL, Client: h.Client(), Token: "reader"}
	got, err := ep.BlockedRuns(t.Context())
	require.NoError(t, err)
	require.Equal(t, map[string]string{"run": "uid"}, got)
	ep.Pool = "other"
	_, err = ep.BlockedRuns(t.Context())
	require.Error(t, err)
}
