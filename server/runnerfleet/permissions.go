package runnerfleet

import "context"

// Virtual resources in the argoproj.io group name the five fleet actions. No CRD defines them
// and no object of them exists: argo-server asks the API server about them with a
// namespace-scoped SelfSubjectAccessReview, so a Role in the pool's namespace grants exactly
// the actions its rules list and nothing else. A fleet Role therefore never needs `update` on
// `workflowtasksets` or on Secrets.
const (
	// resourceRunnerPools covers the pool itself: `get` shows the pool on the Runner Fleet page
	// and `update` drains, resumes, and revokes its workers. The broker's scopes fleet:read and
	// fleet:write correspond to the two verbs.
	resourceRunnerPools = "runnerpools"
	// resourceRunnerCredentials covers the credentials stored for the pool: `get` lists them and
	// reads one credential's metadata, and `update` creates, replaces, or deletes one. The
	// broker's scopes credentials:read and credentials:write correspond to the two verbs.
	resourceRunnerCredentials = "runnercredentials"
	// resourceRunnerEnrollments covers enrollment: `update` marks a caller who may manage the
	// pool's join tokens. The review is advisory. argo-server sends no request to the broker's
	// token routes in any mode, whatever scopes the tokens in its configuration carry, so the
	// permission changes nothing argo-server does: minting and revoking join tokens stay at the
	// broker's admin API under its tokens:write scope.
	resourceRunnerEnrollments = "runnerenrollments"
)

// Permissions says what the caller may do to one pool. argo-server computes them for the caller
// of each response, from that caller's Kubernetes permissions and the mode of the pool's
// broker entry, and never stores them with the snapshot that every caller shares. They decide
// which controls the UI offers; each request is checked again when it arrives.
type Permissions struct {
	// ManageWorkers lets the caller drain, resume, and revoke the pool's workers.
	ManageWorkers bool `json:"manageWorkers"`
	// ReadCredentials lets the caller list the pool's credentials and read their metadata.
	ReadCredentials bool `json:"readCredentials"`
	// WriteCredentials lets the caller create, replace, and delete the pool's credentials.
	WriteCredentials bool `json:"writeCredentials"`
	// ManageEnrollment reports that the caller holds `update` on runnerenrollments. It is
	// advisory: argo-server offers no request that mints or revokes a join token in any mode,
	// whatever scopes its configured tokens carry, so an operator who holds this permission
	// mints at the broker's admin API.
	ManageEnrollment bool `json:"manageEnrollment"`
}

// fleetGrants is what the API server told argo-server that one caller may do in one namespace.
type fleetGrants struct {
	view             bool
	manageWorkers    bool
	readCredentials  bool
	writeCredentials bool
	manageEnrollment bool
}

// canFunc runs one namespace-scoped SelfSubjectAccessReview for a virtual runner resource.
type canFunc func(ctx context.Context, verb, resource, namespace string) (bool, error)

// grantsIn asks the API server what the caller may do in namespace. A caller who may not view
// the namespace's pools is asked nothing else about it.
func (h *Handler) grantsIn(ctx context.Context, namespace string) (fleetGrants, error) {
	g := fleetGrants{}
	var err error
	if g.view, err = h.can(ctx, "get", resourceRunnerPools, namespace); err != nil || !g.view {
		return g, err
	}
	if g.manageWorkers, err = h.can(ctx, "update", resourceRunnerPools, namespace); err != nil {
		return g, err
	}
	if g.readCredentials, err = h.can(ctx, "get", resourceRunnerCredentials, namespace); err != nil {
		return g, err
	}
	if g.writeCredentials, err = h.can(ctx, "update", resourceRunnerCredentials, namespace); err != nil {
		return g, err
	}
	g.manageEnrollment, err = h.can(ctx, "update", resourceRunnerEnrollments, namespace)
	return g, err
}

// permissions narrows the caller's grants to what this server does with the pool. A broker in
// read-only mode reports no management permission, because argo-server then sends it no change
// whatever the caller may do; reading credential metadata stays allowed.
func (g fleetGrants) permissions(ep BrokerEndpoint) Permissions {
	managed := !ep.ReadOnly()
	return Permissions{
		ManageWorkers:    g.manageWorkers && managed,
		ReadCredentials:  g.readCredentials,
		WriteCredentials: g.writeCredentials && managed,
		ManageEnrollment: g.manageEnrollment && managed,
	}
}
