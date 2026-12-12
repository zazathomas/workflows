package apiserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/server/auth"
	"github.com/argoproj/argo-workflows/v4/server/types"
	"github.com/argoproj/argo-workflows/v4/server/workflow"
)

// TestComponentHealthExtensionRequiresAuthentication keeps the diagnostics
// behind the server's caller authentication, like the other extension routes.
func TestComponentHealthExtensionRequiresAuthentication(t *testing.T) {
	gatekeeper, err := auth.NewGatekeeper(auth.Modes{auth.Client: true}, &types.Clients{}, nil, nil, nil, "", "", true, nil, time.Minute)
	require.NoError(t, err)

	checker := workflow.NewComponentHealthChecker(time.Second, time.Minute)
	checker.Register("workflow-cache", func(context.Context) workflow.Health {
		return workflow.Healthy("cache is current")
	})
	handler := (&argoServer{gatekeeper: gatekeeper}).authenticatedHandler(checker)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, workflow.ComponentHealthPath, nil))

	assert.Equal(t, http.StatusUnauthorized, recorder.Code)
	assert.NotContains(t, recorder.Body.String(), "workflow-cache")
}
