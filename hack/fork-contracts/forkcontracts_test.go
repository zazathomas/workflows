package forkcontracts_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	forkcontracts "github.com/argoproj/argo-workflows/v4/hack/fork-contracts"
)

func TestForkContractFixturesMatchBaseline(t *testing.T) {
	require.NoError(t, forkcontracts.VerifyFixtures())

	expected := []string{
		"broker-admin",
		"parameter-options",
		"run-action-policy",
		"run-view-summary",
		"runner-fleet",
		"runner-plugin",
		"runner-worker",
	}
	require.Equal(t, expected, forkcontracts.Surfaces())
	for _, surface := range expected {
		doc, err := forkcontracts.Load(surface)
		require.NoError(t, err)
		assert.Equal(t, surface, doc.Surface)
		assert.Equal(t, forkcontracts.CurrentVersion, doc.Version)
		assert.NotEmpty(t, doc.Summary)
		digest, err := forkcontracts.Baseline(surface)
		require.NoError(t, err)
		assert.Len(t, digest, 64)
	}
}

// TestForkContractDetectsSilentRewrite is the negative drift test: rewriting a
// value in a pinned v1 fixture must fail the baseline digest and the wire
// comparison, so a contract change cannot pass without a deliberate version
// transition (see docs/fork-contracts.md).
func TestForkContractDetectsSilentRewrite(t *testing.T) {
	raw, err := forkcontracts.Raw("parameter-options")
	require.NoError(t, err)
	baseline, err := forkcontracts.Baseline("parameter-options")
	require.NoError(t, err)

	rewritten := strings.Replace(string(raw), `Staging`, `staging`, 1)
	require.NotEqual(t, string(raw), rewritten, "the fixture must contain the pinned value")
	assert.NotEqual(t, baseline, forkcontracts.Digest([]byte(rewritten)))

	doc, err := forkcontracts.Load("parameter-options")
	require.NoError(t, err)
	tc, err := doc.Case("configmap-options")
	require.NoError(t, err)
	mutated := strings.Replace(tc.Response, `"Staging"`, `"staging"`, 1)
	assert.Error(t, forkcontracts.CheckWire([]byte(tc.Response), []byte(mutated)))

	// A renamed field is drift even when the values are unchanged.
	renamed := strings.Replace(tc.Response, `"label"`, `"title"`, 1)
	assert.Error(t, forkcontracts.CheckWire([]byte(tc.Response), []byte(renamed)))

	// A type change is caught by the field assertions.
	typeDrift, err := json.Marshal(map[string]any{"allowedHosts": "github.com"})
	require.NoError(t, err)
	assert.Error(t, forkcontracts.CheckFields(typeDrift, []forkcontracts.Field{{Path: "allowedHosts", Type: "array"}}))
}

func TestForkContractSensitiveExclusionsDetectLeak(t *testing.T) {
	assert.NoError(t, forkcontracts.CheckExcluded([]byte(`{"items":[]}`), []string{"token"}))
	assert.Error(t, forkcontracts.CheckExcluded([]byte(`{"joinToken":"ajt_secret"}`), []string{"\"joinToken\""}))
	assert.Error(t, forkcontracts.CheckExcluded([]byte(`value=server-token`), []string{"server-token"}))
}

func TestForkContractCanonicalJSONIsStable(t *testing.T) {
	canonical, err := forkcontracts.CanonicalJSON([]byte(`{"b":[1,2],"a":1}`))
	require.NoError(t, err)
	assert.Equal(t, `{"a":1,"b":[1,2]}`, string(canonical))

	_, err = forkcontracts.CanonicalJSON([]byte(`{"a":1} {"b":2}`))
	require.Error(t, err)
}
