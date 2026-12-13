package forkcontracts_test

import (
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	forkcontracts "github.com/argoproj/argo-workflows/v4/hack/fork-contracts"
)

// TestForkContractServerRouteRegistrations checks the production mux in
// server/apiserver/argoserver.go, so a fixture that names an absolute path
// cannot pass while the server stops mounting it. The parameter, run-view and
// run-action handlers ignore r.URL.Path, so only the registration proves they
// are reachable at the documented route.
func TestForkContractServerRouteRegistrations(t *testing.T) {
	raw, err := os.ReadFile("../../server/apiserver/argoserver.go")
	require.NoError(t, err)
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "argoserver.go", raw, 0)
	require.NoError(t, err)

	var registrations []string
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || (selector.Sel.Name != "Handle" && selector.Sel.Name != "HandleFunc") {
			return true
		}
		receiver, ok := selector.X.(*ast.Ident)
		if !ok || receiver.Name != "mux" || len(call.Args) == 0 {
			return true
		}
		var rendered strings.Builder
		require.NoError(t, format.Node(&rendered, fset, call.Args[0]))
		registrations = append(registrations, rendered.String())
		return true
	})

	for _, registered := range []string{
		`"/api/v1/extensions/parameter-options"`,
		`"/api/v1/extensions/run-view"`,
		`"/api/v1/extensions/run-action-policy"`,
		`"/api/v1/extensions/jobs/"`,
		`workflow.ComponentHealthPath`,
		`runnerfleet.PathPrefix`,
		`runnerfleet.PathPrefix + "/"`,
	} {
		assert.Contains(t, registrations, registered, "argoserver.go no longer registers %s", registered)
	}

	for surface, mount := range map[string]string{
		"parameter-options": "/api/v1/extensions/parameter-options",
		"run-view-summary":  "/api/v1/extensions/run-view",
		"run-action-policy": "/api/v1/extensions/run-action-policy",
	} {
		doc, err := forkcontracts.Load(surface)
		require.NoError(t, err)
		for _, tc := range doc.Cases {
			path, _, _ := strings.Cut(tc.Target, "?")
			assert.Equal(t, mount, path, "%s case %s must target the mounted route", surface, tc.Name)
		}
	}

	fleet, err := forkcontracts.Load("runner-fleet")
	require.NoError(t, err)
	for _, tc := range fleet.Cases {
		assert.True(t, strings.HasPrefix(tc.Target, "/api/v1/extensions/runner-fleet"),
			"runner-fleet case %s targets %s outside the mounted prefix", tc.Name, tc.Target)
	}
}
