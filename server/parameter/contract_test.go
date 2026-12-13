package parameter

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/stretchr/testify/require"
)

func TestParameterContractParity(t *testing.T) {
	raw, err := os.ReadFile("../../ui/src/shared/parameter-contract-cases.json")
	require.NoError(t, err)
	var cases []struct {
		Name    string
		Rules   json.RawMessage
		Answers []string
		Valid   bool
	}
	require.NoError(t, json.Unmarshal(raw, &cases))
	require.NotEmpty(t, cases)
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			var values []wfv1.Parameter
			for _, s := range tc.Answers {
				name, v, ok := strings.Cut(s, "=")
				require.True(t, ok)
				values = append(values, wfv1.Parameter{Name: name, Value: wfv1.AnyStringPtr(v)})
			}
			err := ValidateContract(map[string]string{ContractAnnotation: string(tc.Rules)}, []wfv1.Parameter{{Name: "parent"}, {Name: "x"}}, values)
			require.Equal(t, tc.Valid, err == nil, "%v", err)
		})
	}
}
