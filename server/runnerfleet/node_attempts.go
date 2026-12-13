package runnerfleet

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/argoproj/argo-workflows/v4/runner/broker"
)

// The caller has read and hydrated the workflow using its Kubernetes credentials.
// Never forward arbitrary query strings, job IDs or audit filters to the broker.
func serveNodeAttempts(w http.ResponseWriter, ctx context.Context, ep BrokerEndpoint, uid, node string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	q := url.Values{"workflowUID": {uid}, "node": {node}}
	req, err := ep.adminRequest(ctx, http.MethodGet, ep.BaseURL+broker.AdminPathPrefix+"attempts?"+q.Encode(), nil)
	if err == nil {
		res, e := ep.Client.Do(req)
		if e == nil {
			defer func() { _ = res.Body.Close() }()
			var history broker.NodeHistory
			if res.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(res.Body, 128<<10)).Decode(&history) == nil && history.Attempts != nil && len(history.Attempts) <= 50 {
				writeJSON(w, http.StatusOK, history)
				return
			}
		}
	}
	writeJSONError(w, http.StatusBadGateway, "remote attempt history unavailable")
}
