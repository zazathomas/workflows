package workflow

import (
	forkcontracts "github.com/argoproj/argo-workflows/v4/hack/fork-contracts"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestForkContractExtensions(t *testing.T) {
	for name, wire := range map[string]any{"job-preview": &jobPreview{},
		"job-report":           &runReport{},
		"job-comparison":       &jobComparison{},
		"job-approvals":        &approvalPage{},
		"notification-webhook": &alert{},
		"component-health":     &ComponentHealthReport{}} {
		t.Run(name, func(t *testing.T) { require.NoError(t, forkcontracts.CheckExtension(name, wire)) })
	}
}
