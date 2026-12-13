package parameter

import (
	forkcontracts "github.com/argoproj/argo-workflows/v4/hack/fork-contracts"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestForkContractExtensions(t *testing.T) {
	for name, wire := range map[string]any{"parameter-contract": &map[string]Rule{}} {
		t.Run(name, func(t *testing.T) { require.NoError(t, forkcontracts.CheckExtension(name, wire)) })
	}
}
