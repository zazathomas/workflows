package runnerfleet

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	rbacv1 "k8s.io/api/rbac/v1"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

// fleetRBACFile is the example Roles that docs/runner-broker.md points operators at, relative to
// this package.
const fleetRBACFile = "../../deploy/runner-broker/fleet-rbac.yaml"

// readFleetRBAC decodes the example file into its Roles and RoleBindings.
func readFleetRBAC(t *testing.T) ([]*rbacv1.Role, []*rbacv1.RoleBinding) {
	t.Helper()
	raw, err := os.ReadFile(fleetRBACFile)
	require.NoError(t, err)
	var roles []*rbacv1.Role
	var bindings []*rbacv1.RoleBinding
	reader := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(raw)))
	for {
		document, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		var kind struct {
			Kind string `json:"kind"`
		}
		require.NoError(t, yaml.Unmarshal(document, &kind))
		switch kind.Kind {
		case "Role":
			role := &rbacv1.Role{}
			require.NoError(t, yaml.Unmarshal(document, role))
			roles = append(roles, role)
		case "RoleBinding":
			binding := &rbacv1.RoleBinding{}
			require.NoError(t, yaml.Unmarshal(document, binding))
			bindings = append(bindings, binding)
		default:
			t.Fatalf("unexpected %q document in %s", kind.Kind, fleetRBACFile)
		}
	}
	require.NotEmpty(t, roles)
	require.NotEmpty(t, bindings)
	return roles, bindings
}

// roleAllows reports whether a Role grants the action, the way the Kubernetes RBAC authorizer
// matches a rule: every list holds the value or `*`, and a rule restricted to resource names
// does not apply to the whole resource.
func roleAllows(role *rbacv1.Role, verb, group, resource string) bool {
	for _, rule := range role.Rules {
		if len(rule.ResourceNames) == 0 && lists(rule.APIGroups, group) && lists(rule.Resources, resource) && lists(rule.Verbs, verb) {
			return true
		}
	}
	return false
}

func lists(values []string, value string) bool {
	return slices.Contains(values, "*") || slices.Contains(values, value)
}

// TestFleetRBACRoleMatrix covers the role matrix the example file documents: each Role grants
// its own fleet actions and denies the others, and none grants an operation outside the fleet.
func TestFleetRBACRoleMatrix(t *testing.T) {
	roles, bindings := readFleetRBAC(t)

	type action struct{ verb, resource string }
	actions := []action{
		{"get", resourceRunnerPools},
		{"update", resourceRunnerPools},
		{"get", resourceRunnerCredentials},
		{"update", resourceRunnerCredentials},
		{"update", resourceRunnerEnrollments},
	}
	// allowed[role] is the row of the matrix printed at the top of the example file, one entry
	// per action.
	allowed := map[string][]bool{
		"runner-fleet-viewer":            {true, false, false, false, false},
		"runner-fleet-operator":          {true, true, false, false, false},
		"runner-fleet-credential-reader": {true, false, true, false, false},
		"runner-fleet-credential-writer": {true, false, true, true, false},
		"runner-fleet-enroller":          {true, false, false, false, true},
	}
	// Operations no fleet Role grants, whichever of its own actions it allows.
	unrelated := []action{
		{"get", "secrets"}, {"update", "secrets"}, {"create", "secrets"}, {"delete", "secrets"},
		{"get", "workflowtasksets"}, {"update", "workflowtasksets"}, {"patch", "workflowtasksets/status"},
		{"create", "workflowtaskresults"}, {"create", "workflows"}, {"get", "workflows"}, {"delete", "workflowtemplates"},
		{"get", "pods"}, {"create", "pods"}, {"get", "pods/log"}, {"create", "pods/exec"},
	}

	seen := map[string]bool{}
	for _, role := range roles {
		want, known := allowed[role.Name]
		require.True(t, known, "role %s is not in the documented matrix", role.Name)
		seen[role.Name] = true
		assert.Equal(t, "builds", role.Namespace, "role %s is namespaced", role.Name)

		for i, action := range actions {
			assert.Equal(t, want[i], roleAllows(role, action.verb, "argoproj.io", action.resource),
				"role %s, %s %s", role.Name, action.verb, action.resource)
		}
		// Task sets and workflows are resources of the argoproj.io group; the rest are core resources.
		groups := map[string]string{
			"workflowtasksets": "argoproj.io", "workflowtasksets/status": "argoproj.io",
			"workflowtaskresults": "argoproj.io", "workflows": "argoproj.io", "workflowtemplates": "argoproj.io",
		}
		for _, operation := range unrelated {
			assert.False(t, roleAllows(role, operation.verb, groups[operation.resource], operation.resource),
				"role %s grants %s %s", role.Name, operation.verb, operation.resource)
		}
		assert.False(t, roleAllows(role, "*", "*", "*"), "role %s grants a wildcard", role.Name)

		// Every rule stays inside the virtual runner resources, so a new rule cannot grant
		// something else without this test noticing.
		for _, rule := range role.Rules {
			assert.Equal(t, []string{"argoproj.io"}, rule.APIGroups, "role %s", role.Name)
			for _, resource := range rule.Resources {
				assert.Contains(t, []string{resourceRunnerPools, resourceRunnerCredentials, resourceRunnerEnrollments}, resource, "role %s", role.Name)
			}
			for _, verb := range rule.Verbs {
				assert.Contains(t, []string{"get", "update"}, verb, "role %s", role.Name)
			}
			assert.Empty(t, rule.ResourceNames, "role %s", role.Name)
			assert.Empty(t, rule.NonResourceURLs, "role %s", role.Name)
		}
	}
	assert.Len(t, seen, len(allowed), "every documented role exists in %s", fleetRBACFile)

	// Each RoleBinding binds one of the Roles, in the same namespace, to someone.
	namespaces := map[string]string{}
	for _, role := range roles {
		namespaces[role.Name] = role.Namespace
	}
	bound := map[string]bool{}
	for _, binding := range bindings {
		require.Equal(t, "Role", binding.RoleRef.Kind)
		require.Equal(t, "rbac.authorization.k8s.io", binding.RoleRef.APIGroup)
		require.Contains(t, namespaces, binding.RoleRef.Name, "binding %s refers to a Role of the example file", binding.Name)
		assert.Equal(t, namespaces[binding.RoleRef.Name], binding.Namespace, "binding %s is in its Role's namespace", binding.Name)
		assert.NotEmpty(t, binding.Subjects, "binding %s names who receives the Role", binding.Name)
		bound[binding.RoleRef.Name] = true
	}
	for name := range allowed {
		assert.True(t, bound[name], "role %s has a RoleBinding", name)
	}
}
