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

func TestParameterContractEdgeCases(t *testing.T) {
	defaults := []wfv1.Parameter{{Name: "parent"}, {Name: "x"}, {Name: "y"}}
	cases := []struct {
		name    string
		rules   string
		values  []wfv1.Parameter
		valid   bool
		errText string
	}{
		{name: "empty enum allows empty value", rules: `{"x":{"enum":[]}}`, valid: true},
		{name: "empty enum rejects nonempty value", rules: `{"x":{"enum":[]}}`, values: []wfv1.Parameter{{Name: "x", Value: wfv1.AnyStringPtr("a")}}},
		{name: "empty choices array allows empty value", rules: `{"x":{"dependsOn":"parent","choices":{"dev":[]}}}`, values: []wfv1.Parameter{{Name: "parent", Value: wfv1.AnyStringPtr("dev")}}, valid: true},
		{name: "empty choices array rejects nonempty value", rules: `{"x":{"dependsOn":"parent","choices":{"dev":[]}}}`, values: []wfv1.Parameter{{Name: "parent", Value: wfv1.AnyStringPtr("dev")}, {Name: "x", Value: wfv1.AnyStringPtr("a")}}, errText: "select a permitted value"},
		{name: "self dependency rejected", rules: `{"x":{"dependsOn":"x","choices":{"a":["b"]}}}`},
		{name: "two node dependency cycle rejected", rules: `{"x":{"dependsOn":"y","choices":{"a":["b"]}},"y":{"dependsOn":"x","choices":{"b":["a"]}}}`},
		{name: "undeclared dependsOn rejected", rules: `{"x":{"dependsOn":"missing","choices":{"a":["b"]}}}`},
		{name: "dependsOn without choices rejected", rules: `{"x":{"dependsOn":"parent"}}`},
		{name: "choices without dependsOn rejected", rules: `{"x":{"choices":{"a":["b"]}}}`},
		{name: "type must be a string", rules: `{"x":{"type":5}}`},
		{name: "type must not be empty", rules: `{"x":{"type":""}}`},
		{name: "type null rejected", rules: `{"x":{"type":null}}`},
		{name: "unknown type rejected", rules: `{"x":{"type":"number"}}`},
		{name: "type omitted is allowed", rules: `{"x":{}}`, valid: true},
		{name: "required must be boolean", rules: `{"x":{"required":"true"}}`},
		{name: "enum must be string list", rules: `{"x":{"enum":"a"}}`},
		{name: "enum entries must be strings", rules: `{"x":{"enum":[1]}}`},
		{name: "enum null rejected", rules: `{"x":{"enum":null}}`},
		{name: "reference requires nonempty enum", rules: `{"x":{"type":"reference","enum":[]}}`},
		{name: "reference with enum accepted", rules: `{"x":{"type":"reference","enum":["a"]}}`, valid: true},
		{name: "choices values must be string lists", rules: `{"x":{"dependsOn":"parent","choices":{"a":[1]}}}`},
		{name: "choices value null rejected", rules: `{"x":{"dependsOn":"parent","choices":{"a":null}}}`},
		{name: "undeclared rule rejected", rules: `{"missing":{"type":"string"}}`},
		{name: "unknown field rejected", rules: `{"x":{"extra":true}}`},
		{name: "rule null rejected", rules: `{"x":null}`},
		{name: "top-level array rejected", rules: `[]`},
		{name: "top-level null rejected", rules: `null`},
		{name: "invalid json rejected", rules: `{`},
		{name: "validation error never echoes value", rules: `{"x":{"enum":["a"]}}`, values: []wfv1.Parameter{{Name: "x", Value: wfv1.AnyStringPtr("secret-submitted-value")}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateContract(map[string]string{ContractAnnotation: tc.rules}, defaults, tc.values)
			require.Equal(t, tc.valid, err == nil, "%v", err)
			if tc.errText != "" {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.errText)
			}
			if tc.name == "validation error never echoes value" {
				require.Error(t, err)
				require.NotContains(t, err.Error(), "secret-submitted-value")
			}
		})
	}
	t.Run("missing annotation is unconstrained", func(t *testing.T) {
		require.NoError(t, ValidateContract(map[string]string{}, defaults, nil))
	})
}
