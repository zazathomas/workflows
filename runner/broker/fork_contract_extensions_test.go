package broker

import (
	forkcontracts "github.com/argoproj/argo-workflows/v4/hack/fork-contracts"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestForkContractExtensions(t *testing.T) {
	for name, wire := range map[string]any{"runner-attempts": &NodeHistory{},
		"runner-retry":     &retryRequest{},
		"identity-request": &identityRequest{},
		"identity-claims":  &identityClaims{},
		"broker-health":    &ComponentHealthReport{}} {
		t.Run(name, func(t *testing.T) { require.NoError(t, forkcontracts.CheckExtension(name, wire)) })
	}
}
