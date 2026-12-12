package runnerfleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	typedauth "k8s.io/client-go/kubernetes/typed/authorization/v1"

	"github.com/argoproj/argo-workflows/v4/runner/broker"
	"github.com/argoproj/argo-workflows/v4/server/auth"
	"github.com/argoproj/argo-workflows/v4/util/logging"
)

// permit returns a check that answers ok to every fleet action.
func permit(ok bool) canFunc {
	return func(context.Context, string, string, string) (bool, error) { return ok, nil }
}

// holding returns a check that allows the listed fleet actions, each written "verb resource",
// in every namespace and denies the rest.
func holding(actions ...string) canFunc {
	granted := map[string]bool{}
	for _, action := range actions {
		granted[action] = true
	}
	return func(_ context.Context, verb, resource, _ string) (bool, error) {
		return granted[verb+" "+resource], nil
	}
}

// failingCheck returns a check that cannot reach the API server for any fleet action.
func failingCheck() canFunc {
	return func(context.Context, string, string, string) (bool, error) {
		return false, errors.New("api server unavailable")
	}
}

// fleetGrant is one fleet action a caller holds on a virtual runner resource in one namespace.
type fleetGrant struct{ verb, resource, namespace string }

// everyFleetGrant lists all five fleet actions in namespace.
func everyFleetGrant(namespace string) []fleetGrant {
	return []fleetGrant{
		{"get", resourceRunnerPools, namespace},
		{"update", resourceRunnerPools, namespace},
		{"get", resourceRunnerCredentials, namespace},
		{"update", resourceRunnerCredentials, namespace},
		{"update", resourceRunnerEnrollments, namespace},
	}
}

// reviewLog records the SelfSubjectAccessReviews a fake API server received, each as
// "verb group/resource namespace name=...".
type reviewLog struct {
	mu      sync.Mutex
	reviews []string
}

func (l *reviewLog) record(attrs *authorizationv1.ResourceAttributes) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reviews = append(l.reviews, fmt.Sprintf("%s %s/%s %s name=%q", attrs.Verb, attrs.Group, attrs.Resource, attrs.Namespace, attrs.Name))
}

func (l *reviewLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.reviews)
}

// apiServer stands in for the API server the gatekeeper puts in a request context. It answers the
// SelfSubjectAccessReviews argo-server sends for a caller's fleet permissions, allowing exactly
// the granted actions in the argoproj.io group. It embeds a nil kubernetes.Interface: the handler
// asks it for nothing else, and a call to anything else fails the test.
type apiServer struct {
	kubernetes.Interface
	held    map[fleetGrant]bool
	reviews *reviewLog
}

// AuthorizationV1 returns a client that answers self-reviews itself, the one kind of authorization
// review a fleet action sends.
func (a *apiServer) AuthorizationV1() typedauth.AuthorizationV1Interface {
	return reviewsClient{AuthorizationV1Interface: nil, api: a}
}

// reviewsClient leaves the other three kinds of authorization review, which a fleet action never
// sends, to a nil embedded client, so a test fails at once if one is ever asked for.
type reviewsClient struct {
	typedauth.AuthorizationV1Interface
	api *apiServer
}

func (c reviewsClient) SelfSubjectAccessReviews() typedauth.SelfSubjectAccessReviewInterface {
	return selfReviews{c.api}
}

// selfReviews answers a review from what the caller holds, and records what it was asked.
type selfReviews struct{ api *apiServer }

func (s selfReviews) Create(_ context.Context, review *authorizationv1.SelfSubjectAccessReview, _ metav1.CreateOptions) (*authorizationv1.SelfSubjectAccessReview, error) {
	attrs := review.Spec.ResourceAttributes
	s.api.reviews.record(attrs)
	allowed := attrs.Group == "argoproj.io" && s.api.held[fleetGrant{attrs.Verb, attrs.Resource, attrs.Namespace}]
	return &authorizationv1.SelfSubjectAccessReview{
		Status: authorizationv1.SubjectAccessReviewStatus{Allowed: allowed},
	}, nil
}

// newCaller returns a request context that carries a caller's fleet permissions the way the
// gatekeeper does, with an API server that answers the reviews for them. The handler's default
// check runs against it, so a test covers the SelfSubjectAccessReviews argo-server really sends.
func newCaller(t *testing.T, granted ...fleetGrant) (context.Context, *reviewLog) {
	t.Helper()
	held := map[fleetGrant]bool{}
	for _, grant := range granted {
		held[grant] = true
	}
	api := &apiServer{held: held, reviews: &reviewLog{}}
	return context.WithValue(logging.TestContext(t.Context()), auth.KubeKey, api), api.reviews
}

// fleetBroker starts a broker that answers every fleet request with its pool name and counts
// the requests.
func newFleetBroker(t *testing.T, namespace, pool string, requests *atomic.Int32) BrokerEndpoint {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(broker.FleetSnapshot{Namespace: namespace, Pool: pool, Health: broker.PoolHealth{Status: "healthy"}})
	}))
	t.Cleanup(srv.Close)
	return BrokerEndpoint{
		Namespace:  namespace,
		Pool:       pool,
		BaseURL:    srv.URL,
		Mode:       ModeManaged,
		Token:      strings.Repeat("a", 40),
		WriteToken: strings.Repeat("b", 40),
		Client:     srv.Client(),
	}
}

// listFleet sends one fleet request as the caller in ctx and decodes the reply.
func listFleet(t *testing.T, h *Handler, ctx context.Context, target string) (int, FleetResponse) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil))
	var resp FleetResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp), rec.Body.String())
	return rec.Code, resp
}

// TestFleetPermissionsFollowTheCaller covers the fleet listing: a caller sees only pools in
// namespaces they may view, the permissions of one caller never reach another through the
// snapshot cache, and the cache itself keeps no permissions.
func TestFleetPermissionsFollowTheCaller(t *testing.T) {
	var buildAsks, gpuAsks, otherAsks atomic.Int32
	h := NewHandler([]BrokerEndpoint{
		newFleetBroker(t, "builds", "build", &buildAsks),
		newFleetBroker(t, "builds", "gpu", &gpuAsks),
		newFleetBroker(t, "other-ns", "build", &otherAsks),
	}, "", nil)
	poolsOf := func(resp FleetResponse) []string {
		pools := make([]string, 0, len(resp.Pools))
		for _, pool := range resp.Pools {
			pools = append(pools, pool.Namespace+"/"+pool.Pool)
		}
		return pools
	}

	t.Run("a caller sees only pools in namespaces they may view", func(t *testing.T) {
		ctx, reviews := newCaller(t, everyFleetGrant("other-ns")...)
		status, resp := listFleet(t, h, ctx, PathPrefix)
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, []string{"other-ns/build"}, poolsOf(resp))
		assert.Equal(t, int32(0), buildAsks.Load(), "a hidden pool is not asked for")
		assert.Equal(t, int32(0), gpuAsks.Load(), "a hidden pool is not asked for")

		// A filter for a namespace the caller may not view names no pool and tells them nothing.
		status, _ = listFleet(t, h, ctx, PathPrefix+"?namespace=builds")
		assert.Equal(t, http.StatusForbidden, status)

		// A direct request is reviewed in the namespace of its path, so a grant elsewhere
		// does not open it.
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, PathPrefix+"/pools/builds/build/credentials", nil))
		assert.Equal(t, http.StatusForbidden, rec.Code)
		assert.Equal(t, "operator permission required (get runnercredentials)", errorMessageOf(t, rec))

		assert.Equal(t, []string{
			`get argoproj.io/runnerpools builds name=""`,
			`get argoproj.io/runnerpools other-ns name=""`,
			`update argoproj.io/runnerpools other-ns name=""`,
			`get argoproj.io/runnercredentials other-ns name=""`,
			`update argoproj.io/runnercredentials other-ns name=""`,
			`update argoproj.io/runnerenrollments other-ns name=""`,
			`get argoproj.io/runnerpools builds name=""`,
			`get argoproj.io/runnercredentials builds name=""`,
		}, reviews.all())
	})

	t.Run("permissions are decided per caller and kept out of the shared snapshot", func(t *testing.T) {
		alice, aliceReviews := newCaller(t, everyFleetGrant("builds")...)
		status, resp := listFleet(t, h, alice, PathPrefix+"?namespace=builds")
		require.Equal(t, http.StatusOK, status)
		require.Len(t, resp.Pools, 2)
		for _, pool := range resp.Pools {
			assert.Equal(t, Permissions{ManageWorkers: true, ReadCredentials: true, WriteCredentials: true, ManageEnrollment: true}, pool.Permissions, pool.Pool)
		}
		// Two pools share one namespace, so each action was reviewed once.
		assert.Len(t, aliceReviews.all(), 5)
		assert.Equal(t, int32(1), buildAsks.Load())
		assert.Equal(t, int32(1), gpuAsks.Load())

		// Bob may only view. He is served the snapshots Alice's request fetched, with his own
		// permissions.
		bob, bobReviews := newCaller(t, fleetGrant{"get", resourceRunnerPools, "builds"})
		status, resp = listFleet(t, h, bob, PathPrefix+"?namespace=builds")
		require.Equal(t, http.StatusOK, status)
		require.Len(t, resp.Pools, 2)
		for _, pool := range resp.Pools {
			assert.Equal(t, Permissions{}, pool.Permissions, pool.Pool)
		}
		assert.Equal(t, []string{
			`get argoproj.io/runnerpools builds name=""`,
			`update argoproj.io/runnerpools builds name=""`,
			`get argoproj.io/runnercredentials builds name=""`,
			`update argoproj.io/runnercredentials builds name=""`,
			`update argoproj.io/runnerenrollments builds name=""`,
		}, bobReviews.all(), "a viewer is asked about each action once, to learn what the page may offer")
		assert.Equal(t, int32(1), buildAsks.Load(), "the snapshot was not fetched again")
		assert.Equal(t, int32(1), gpuAsks.Load(), "the snapshot was not fetched again")

		// The cache keeps the snapshots without anyone's permissions.
		h.fleetCacheMu.RLock()
		cachedBuild, cachedGPU := h.fleetCache["builds/build"], h.fleetCache["builds/gpu"]
		h.fleetCacheMu.RUnlock()
		assert.Equal(t, Permissions{}, cachedBuild.snap.Permissions)
		assert.Equal(t, Permissions{}, cachedGPU.snap.Permissions)

		// Carol holds no fleet permission: she sees no pool, and the warm cache shows her nothing.
		carol, _ := newCaller(t)
		status, _ = listFleet(t, h, carol, PathPrefix+"?namespace=builds")
		assert.Equal(t, http.StatusForbidden, status)
		assert.Equal(t, int32(1), buildAsks.Load())
	})
}

// TestFleetActionsFollowTheCaller sends each fleet request to the handler as the holder of each
// example Role, so every direct request is enforced on its own: the five Roles reach the broker
// for their own actions only, and a Role in one namespace opens nothing in another.
func TestFleetActionsFollowTheCaller(t *testing.T) {
	const adminToken, writeToken = "admin-token-00000000000000000000000000", "write-token-00000000000000000000000000"
	workerID := "r-" + strings.Repeat("1", 32)
	view := fleetGrant{"get", resourceRunnerPools, "builds"}
	manageWorkers := fleetGrant{"update", resourceRunnerPools, "builds"}
	readCredentials := fleetGrant{"get", resourceRunnerCredentials, "builds"}
	writeCredentials := fleetGrant{"update", resourceRunnerCredentials, "builds"}
	enroll := fleetGrant{"update", resourceRunnerEnrollments, "builds"}
	// The Roles of deploy/runner-broker/fleet-rbac.yaml, as the grants they give in builds and the
	// permissions the fleet reply then reports for the pool.
	roles := []struct {
		name    string
		grants  []fleetGrant
		allowed Permissions
	}{
		{"runner-fleet-viewer", []fleetGrant{view}, Permissions{}},
		{"runner-fleet-operator", []fleetGrant{view, manageWorkers}, Permissions{ManageWorkers: true}},
		{"runner-fleet-credential-reader", []fleetGrant{view, readCredentials}, Permissions{ReadCredentials: true}},
		{"runner-fleet-credential-writer", []fleetGrant{view, readCredentials, writeCredentials}, Permissions{ReadCredentials: true, WriteCredentials: true}},
		{"runner-fleet-enroller", []fleetGrant{view, enroll}, Permissions{ManageEnrollment: true}},
	}
	changes := []struct {
		method, verb, resource string
	}{
		{http.MethodPost, "update", resourceRunnerPools},
		{http.MethodPost, "update", resourceRunnerPools},
		{http.MethodGet, "get", resourceRunnerCredentials},
		{http.MethodPut, "update", resourceRunnerCredentials},
		{http.MethodDelete, "update", resourceRunnerCredentials},
	}
	// request sends one fleet request as the caller in ctx.
	request := func(t *testing.T, h *Handler, ctx context.Context, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, method, PathPrefix+path, strings.NewReader(body)))
		return rec
	}
	var (
		drain       = "/pools/builds/build/workers/" + workerID + "/drain"
		revoke      = "/pools/builds/build/workers/" + workerID + "/revoke"
		credentials = "/pools/builds/build/credentials"
	)
	paths := []string{drain, revoke, credentials, credentials + "/regcred", credentials + "/regcred"}
	statuses := []int{http.StatusOK, http.StatusOK, http.StatusOK, http.StatusOK, http.StatusNoContent}
	bodies := []string{``, ``, ``, `{}`, ``}

	for _, role := range roles {
		t.Run(role.name+" reaches the broker for its own actions only", func(t *testing.T) {
			srv, calls := newTokenBroker(t, http.StatusForbidden, adminToken, writeToken)
			ep := BrokerEndpoint{Namespace: "builds", Pool: "build", BaseURL: srv.URL, Mode: ModeManaged, Token: adminToken, WriteToken: writeToken, Client: srv.Client()}
			h := NewHandler([]BrokerEndpoint{ep}, "", nil)
			ctx, _ := newCaller(t, role.grants...)
			reached := []string{}
			for i, change := range changes {
				rec := request(t, h, ctx, change.method, paths[i], bodies[i])
				if slices.Contains(role.grants, fleetGrant{change.verb, change.resource, "builds"}) {
					assert.Equal(t, statuses[i], rec.Code, change.method+" "+paths[i])
					reached = append(reached, change.method+" "+broker.AdminPathPrefix+strings.TrimPrefix(paths[i], "/pools/builds/build/"))
				} else {
					assert.Equal(t, http.StatusForbidden, rec.Code, change.method+" "+paths[i])
					assert.Equal(t, "operator permission required ("+change.verb+" "+change.resource+")", errorMessageOf(t, rec), change.method+" "+paths[i])
				}
			}
			assert.Equal(t, reached, methodPaths(calls()))

			// The fleet reply reports exactly the permissions of the Role for the pool.
			status, resp := listFleet(t, h, ctx, PathPrefix)
			require.Equal(t, http.StatusOK, status)
			require.Len(t, resp.Pools, 1)
			assert.Equal(t, role.allowed, resp.Pools[0].Permissions)
		})
	}

	t.Run("a Role in one namespace opens nothing in another", func(t *testing.T) {
		srv, calls := newTokenBroker(t, http.StatusForbidden, adminToken, writeToken)
		ep := BrokerEndpoint{Namespace: "builds", Pool: "build", BaseURL: srv.URL, Mode: ModeManaged, Token: adminToken, WriteToken: writeToken, Client: srv.Client()}
		h := NewHandler([]BrokerEndpoint{ep}, "", nil)
		ctx, reviews := newCaller(t, everyFleetGrant("other-ns")...)
		for i, change := range changes {
			rec := request(t, h, ctx, change.method, paths[i], bodies[i])
			assert.Equal(t, http.StatusForbidden, rec.Code, change.method+" "+paths[i])
			assert.Equal(t, "operator permission required ("+change.verb+" "+change.resource+")", errorMessageOf(t, rec), change.method+" "+paths[i])
		}
		assert.Empty(t, calls())
		// Each review named builds, the namespace of the request path.
		assert.Equal(t, []string{
			`update argoproj.io/runnerpools builds name=""`,
			`update argoproj.io/runnerpools builds name=""`,
			`get argoproj.io/runnercredentials builds name=""`,
			`update argoproj.io/runnercredentials builds name=""`,
			`update argoproj.io/runnercredentials builds name=""`,
		}, reviews.all())
	})

	t.Run("an operator learns which pools this server does not serve", func(t *testing.T) {
		srv, calls := newTokenBroker(t, http.StatusForbidden, adminToken, writeToken)
		ep := BrokerEndpoint{Namespace: "builds", Pool: "build", BaseURL: srv.URL, Mode: ModeManaged, Token: adminToken, WriteToken: writeToken, Client: srv.Client()}
		h := NewHandler([]BrokerEndpoint{ep}, "", nil)
		ctx, _ := newCaller(t, manageWorkers)
		rec := request(t, h, ctx, http.MethodPost, "/pools/builds/other/workers/"+workerID+"/drain", "")
		assert.Equal(t, http.StatusNotFound, rec.Code)
		assert.Empty(t, calls())
	})
}

// TestBrokerModes covers what each mode lets argo-server send: a read-only broker receives no
// change whatever the caller may do, and a managed broker without its distinct write token
// sends none either.
func TestBrokerModes(t *testing.T) {
	const readToken, writeToken = "read-token-00000000000000000000000000", "write-token-0000000000000000000000000"
	workerID := "r-" + strings.Repeat("1", 32)
	changes := []struct{ method, target string }{
		{http.MethodPost, PathPrefix + "/pools/builds/build/workers/" + workerID + "/drain"},
		{http.MethodPost, PathPrefix + "/pools/builds/build/workers/" + workerID + "/revoke"},
		{http.MethodPut, PathPrefix + "/pools/builds/build/credentials/regcred"},
		{http.MethodDelete, PathPrefix + "/pools/builds/build/credentials/regcred"},
	}
	// send sends one request as a caller who holds every fleet action in builds.
	send := func(t *testing.T, h *Handler, method, target string) *httptest.ResponseRecorder {
		t.Helper()
		ctx, _ := newCaller(t, everyFleetGrant("builds")...)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, method, target, strings.NewReader(`{}`)))
		return rec
	}

	t.Run("read-only sends the broker no change, whatever the caller may do", func(t *testing.T) {
		srv, calls := newTokenBroker(t, http.StatusForbidden, readToken)
		ep := BrokerEndpoint{Namespace: "builds", Pool: "build", BaseURL: srv.URL, Mode: ModeReadOnly, Token: readToken, Client: srv.Client()}
		h := NewHandler([]BrokerEndpoint{ep}, "", nil)

		for _, change := range changes {
			rec := send(t, h, change.method, change.target)
			assert.Equal(t, http.StatusForbidden, rec.Code, change.method+" "+change.target)
			assert.Equal(t, "this server is configured read-only for this runner broker", errorMessageOf(t, rec), change.method+" "+change.target)
		}
		// Reads are unaffected: the caller sees the pool and its credential metadata, and the
		// reply reports no management permission.
		ctx, _ := newCaller(t, everyFleetGrant("builds")...)
		status, resp := listFleet(t, h, ctx, PathPrefix)
		require.Equal(t, http.StatusOK, status)
		require.Len(t, resp.Pools, 1)
		assert.Equal(t, Permissions{ReadCredentials: true}, resp.Pools[0].Permissions)
		rec := send(t, h, http.MethodGet, PathPrefix+"/pools/builds/build/credentials")
		assert.Equal(t, http.StatusOK, rec.Code)

		assert.Equal(t, []string{
			"GET " + broker.AdminPathPrefix + "fleet",
			"GET " + broker.AdminPathPrefix + "credentials",
		}, methodPaths(calls()), "only reads left argo-server")
	})

	t.Run("a managed broker without its write token sends no change", func(t *testing.T) {
		// Only a hand-built endpoint can be in this state: ParseBrokers refuses managed mode
		// without a distinct write token.
		srv, calls := newTokenBroker(t, http.StatusForbidden, readToken)
		ep := BrokerEndpoint{Namespace: "builds", Pool: "build", BaseURL: srv.URL, Mode: ModeManaged, Token: readToken, Client: srv.Client()}
		h := NewHandler([]BrokerEndpoint{ep}, "", nil)
		rec := send(t, h, changes[0].method, changes[0].target)
		assert.Equal(t, http.StatusInternalServerError, rec.Code)
		assert.Equal(t, "this server has no write token configured for this runner broker", errorMessageOf(t, rec))
		assert.Empty(t, calls())
	})

	t.Run("read-only mode still streams remote step logs", func(t *testing.T) {
		b := newLogBroker("read-only stream\n", 64, 0)
		srv := httptest.NewTLSServer(b)
		t.Cleanup(srv.Close)
		ep := BrokerEndpoint{Namespace: "builds", Pool: "build", BaseURL: srv.URL, Mode: ModeReadOnly, Token: strings.Repeat("a", 40), Client: srv.Client()}
		h := NewHandler([]BrokerEndpoint{ep}, "", nil, WithPollInterval(5*time.Millisecond, 5*time.Millisecond))
		rec := streamRemoteLogs(t, h, remoteLogWorkflow())
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"content":"read-only stream"`)
	})
}
