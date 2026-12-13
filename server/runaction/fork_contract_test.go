package runaction

import (
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	forkcontracts "github.com/argoproj/argo-workflows/v4/hack/fork-contracts"
)

// TestForkContractRunActionPolicy pins the Run Actions policy surface: the
// route, method handling and allowedHosts wire shape.
func TestForkContractRunActionPolicy(t *testing.T) {
	doc, err := forkcontracts.Load("run-action-policy")
	require.NoError(t, err)
	handler := NewPolicyHandler([]string{"github.com", "login.example.com"})

	for _, tc := range doc.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), tc.Method, tc.Target, nil))
			require.NoError(t, tc.Check(forkcontracts.Observation{Status: rec.Code, Header: rec.Header(), Body: rec.Body.Bytes()}))
			require.NoError(t, forkcontracts.CheckExcluded(rec.Body.Bytes(), doc.ExcludedSensitive))
		})
	}
}
