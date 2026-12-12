package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"

	"github.com/argoproj/argo-workflows/v4/persist/sqldb"
	workflowpkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/workflow"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	wffake "github.com/argoproj/argo-workflows/v4/pkg/client/clientset/versioned/fake"
	"github.com/argoproj/argo-workflows/v4/server/clusterworkflowtemplate"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
	"github.com/argoproj/argo-workflows/v4/server/workflowtemplate"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
)

type pageOffloadRecord struct {
	namespace string
	pair      sqldb.UUIDVersion
	nodes     wfv1.Nodes
}

type pageOffloadRequest struct {
	namespace string
	pairs     []sqldb.UUIDVersion
}

// pageOffloadRepo stands in for the SQL repository. It answers the bulk reader exactly, records
// every requested pair and every decoded record, and fails the test if the namespace-wide List is
// used.
type pageOffloadRepo struct {
	mu       sync.Mutex
	records  []pageOffloadRecord
	requests []pageOffloadRequest
	decoded  []sqldb.UUIDVersion
	lists    int
}

var _ sqldb.OffloadNodeStatusBulkReader = (*pageOffloadRepo)(nil)

func (r *pageOffloadRepo) IsEnabled() bool { return true }

func (r *pageOffloadRepo) List(context.Context, string) (map[sqldb.UUIDVersion]wfv1.Nodes, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lists++
	return nil, fmt.Errorf("the namespace-wide offload List must not be used for a page")
}

func (r *pageOffloadRepo) ListByUIDVersions(_ context.Context, namespace string, versions []sqldb.UUIDVersion) (map[sqldb.UUIDVersion]wfv1.Nodes, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, pageOffloadRequest{namespace: namespace, pairs: slices.Clone(versions)})
	wanted := make(map[sqldb.UUIDVersion]bool, len(versions))
	for _, version := range versions {
		wanted[version] = true
	}
	nodes := make(map[sqldb.UUIDVersion]wfv1.Nodes)
	for _, record := range r.records {
		if record.namespace == namespace && wanted[record.pair] {
			nodes[record.pair] = record.nodes
			r.decoded = append(r.decoded, record.pair)
		}
	}
	return nodes, nil
}

func (r *pageOffloadRepo) Get(context.Context, string, string) (wfv1.Nodes, error) {
	return nil, sqldb.ErrOffloadNotSupported
}

func (r *pageOffloadRepo) Save(context.Context, string, string, wfv1.Nodes) (string, error) {
	return "", sqldb.ErrOffloadNotSupported
}

func (r *pageOffloadRepo) Delete(context.Context, string, string) error {
	return sqldb.ErrOffloadNotSupported
}

func (r *pageOffloadRepo) ListOldOffloads(context.Context, string) (map[string][]string, error) {
	return nil, sqldb.ErrOffloadNotSupported
}

func offloadedPageWorkflow(name, namespace, uid, version string) *wfv1.Workflow {
	return &wfv1.Workflow{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, UID: k8stypes.UID(uid)},
		Status:     wfv1.WorkflowStatus{OffloadNodeStatusVersion: version},
	}
}

// TestHydrateOffloadPage checks that a page reads exactly its own offloaded workflows: another
// version of the same uid, another workflow of the namespace, and the same pair in another
// namespace are not read, and a pair without a record keeps its workflow and offload version.
func TestHydrateOffloadPage(t *testing.T) {
	repo := &pageOffloadRepo{records: []pageOffloadRecord{
		{namespace: "team-00", pair: sqldb.UUIDVersion{UID: "uid-a", Version: "v2"}, nodes: wfv1.Nodes{"a": {ID: "a"}}},
		{namespace: "team-00", pair: sqldb.UUIDVersion{UID: "uid-a", Version: "v1"}, nodes: wfv1.Nodes{"older": {ID: "older"}}},
		{namespace: "team-00", pair: sqldb.UUIDVersion{UID: "uid-b", Version: "v2"}, nodes: wfv1.Nodes{"b": {ID: "b"}}},
		{namespace: "team-00", pair: sqldb.UUIDVersion{UID: "uid-unrelated", Version: "v1"}, nodes: wfv1.Nodes{"unrelated": {ID: "unrelated"}}},
		{namespace: "team-01", pair: sqldb.UUIDVersion{UID: "uid-c", Version: "v3"}, nodes: wfv1.Nodes{"wrong-namespace": {ID: "wrong-namespace"}}},
		{namespace: "team-00", pair: sqldb.UUIDVersion{UID: "uid-d", Version: "v1"}, nodes: wfv1.Nodes{"team-00": {ID: "team-00"}}},
		{namespace: "team-01", pair: sqldb.UUIDVersion{UID: "uid-d", Version: "v1"}, nodes: wfv1.Nodes{"team-01": {ID: "team-01"}}},
	}}
	server := &workflowServer{offloadNodeStatusRepo: repo}
	inline := &wfv1.Workflow{
		ObjectMeta: metav1.ObjectMeta{Name: "inline", Namespace: "team-00", UID: k8stypes.UID("uid-inline")},
		Status:     wfv1.WorkflowStatus{Nodes: wfv1.Nodes{"inline": {ID: "inline"}}},
	}
	wfs := wfv1.Workflows{
		*offloadedPageWorkflow("a", "team-00", "uid-a", "v2"),
		*offloadedPageWorkflow("b", "team-00", "uid-b", "v2"),
		*offloadedPageWorkflow("c", "team-00", "uid-c", "v3"),
		*offloadedPageWorkflow("d0", "team-00", "uid-d", "v1"),
		*offloadedPageWorkflow("d1", "team-01", "uid-d", "v1"),
		*inline,
	}

	require.NoError(t, server.hydrateOffloadPage(baselineCaller(t, wffake.NewClientset()), wfs))

	assert.Equal(t, wfv1.Nodes{"a": {ID: "a"}}, wfs[0].Status.Nodes)
	assert.Equal(t, wfv1.Nodes{"b": {ID: "b"}}, wfs[1].Status.Nodes)
	// The record of uid-c at team-01 must not hydrate the team-00 workflow of the same pair.
	assert.Nil(t, wfs[2].Status.Nodes)
	assert.Equal(t, "v3", wfs[2].Status.OffloadNodeStatusVersion)
	assert.Equal(t, wfv1.Nodes{"team-00": {ID: "team-00"}}, wfs[3].Status.Nodes)
	assert.Equal(t, wfv1.Nodes{"team-01": {ID: "team-01"}}, wfs[4].Status.Nodes)
	assert.Equal(t, wfv1.Nodes{"inline": {ID: "inline"}}, wfs[5].Status.Nodes)

	require.Len(t, repo.requests, 2)
	slices.SortFunc(repo.requests, func(a, b pageOffloadRequest) int { return strings.Compare(a.namespace, b.namespace) })
	assert.Equal(t, "team-00", repo.requests[0].namespace)
	assert.ElementsMatch(t, []sqldb.UUIDVersion{{UID: "uid-a", Version: "v2"}, {UID: "uid-b", Version: "v2"}, {UID: "uid-c", Version: "v3"}, {UID: "uid-d", Version: "v1"}}, repo.requests[0].pairs)
	assert.Equal(t, "team-01", repo.requests[1].namespace)
	assert.Equal(t, []sqldb.UUIDVersion{{UID: "uid-d", Version: "v1"}}, repo.requests[1].pairs)
	// Only the records the page holds are decoded: not the older uid-a version, not the unrelated
	// workflow, and not the wrong-namespace uid-c record.
	assert.ElementsMatch(t, []sqldb.UUIDVersion{{UID: "uid-a", Version: "v2"}, {UID: "uid-b", Version: "v2"}, {UID: "uid-d", Version: "v1"}, {UID: "uid-d", Version: "v1"}}, repo.decoded)
	assert.Zero(t, repo.lists)
}

// TestHydrateOffloadPageReadsNothing checks that a page without offloaded workflows, or without
// workflows at all, makes no offload read.
func TestHydrateOffloadPageReadsNothing(t *testing.T) {
	repo := &pageOffloadRepo{}
	server := &workflowServer{offloadNodeStatusRepo: repo}
	ctx := baselineCaller(t, wffake.NewClientset())
	require.NoError(t, server.hydrateOffloadPage(ctx, nil))
	require.NoError(t, server.hydrateOffloadPage(ctx, wfv1.Workflows{{
		ObjectMeta: metav1.ObjectMeta{Name: "inline", Namespace: "team-00"},
		Status:     wfv1.WorkflowStatus{Nodes: wfv1.Nodes{"inline": {ID: "inline"}}},
	}}))
	assert.Empty(t, repo.requests)
	assert.Zero(t, repo.lists)
}

// newOffloadPageServer serves a store holding workflows with a page offload repository.
func newOffloadPageServer(t *testing.T, repo sqldb.OffloadNodeStatusRepo, workflows ...*wfv1.Workflow) (*workflowServer, context.Context) {
	t.Helper()
	instanceID := instanceid.NewService("page-instanceid")
	wfStore, err := store.NewSQLiteStore(instanceID)
	require.NoError(t, err)
	t.Cleanup(func() { _ = wfStore.Close() })
	for _, wf := range workflows {
		labels := wf.GetLabels()
		if labels == nil {
			labels = map[string]string{}
			wf.SetLabels(labels)
		}
		labels[common.LabelKeyControllerInstanceID] = "page-instanceid"
		require.NoError(t, wfStore.Add(wf))
	}
	wfClient := wffake.NewClientset()
	ctx := baselineCaller(t, wfClient)
	server := NewServer(ctx, instanceID, repo, newBaselineArchive(), wfClient, wfStore, wfStore,
		workflowtemplate.NewClientStore(), clusterworkflowtemplate.NewClientStore(), nil, nil, nil).(*workflowServer)
	return server, ctx
}

// TestListWorkflowsHydratesOnlyThePageOffloads checks the list request itself: nodes excluded from
// the fields read nothing, a full page reads its own offloads once, and a page of inline workflows
// reads none.
func TestListWorkflowsHydratesOnlyThePageOffloads(t *testing.T) {
	repo := &pageOffloadRepo{records: []pageOffloadRecord{
		{namespace: "team-00", pair: sqldb.UUIDVersion{UID: "uid-a", Version: "v2"}, nodes: wfv1.Nodes{"a": {ID: "a"}}},
		{namespace: "team-00", pair: sqldb.UUIDVersion{UID: "uid-b", Version: "v2"}, nodes: wfv1.Nodes{"b": {ID: "b"}}},
	}}
	server, ctx := newOffloadPageServer(t, repo,
		offloadedPageWorkflow("a", "team-00", "uid-a", "v2"),
		offloadedPageWorkflow("b", "team-00", "uid-b", "v2"),
		offloadedPageWorkflow("missing", "team-00", "uid-missing", "v1"),
	)

	t.Run("excluded nodes read no offloads", func(t *testing.T) {
		list, err := server.ListWorkflows(ctx, &workflowpkg.WorkflowListRequest{
			Namespace: "team-00",
			Fields:    "metadata,items.metadata,items.status.phase,items.id",
		})
		require.NoError(t, err)
		require.Len(t, list.Items, 3)
		assert.Empty(t, repo.requests)
		assert.Zero(t, repo.lists)
	})

	t.Run("a full page reads its pairs once", func(t *testing.T) {
		list, err := server.ListWorkflows(ctx, &workflowpkg.WorkflowListRequest{Namespace: "team-00"})
		require.NoError(t, err)
		require.Len(t, list.Items, 3)
		require.Len(t, repo.requests, 1)
		assert.Equal(t, "team-00", repo.requests[0].namespace)
		assert.ElementsMatch(t, []sqldb.UUIDVersion{
			{UID: "uid-a", Version: "v2"},
			{UID: "uid-b", Version: "v2"},
			{UID: "uid-missing", Version: "v1"},
		}, repo.requests[0].pairs)
		for _, item := range list.Items {
			switch item.Name {
			case "a":
				assert.Equal(t, wfv1.Nodes{"a": {ID: "a"}}, item.Status.Nodes)
			case "b":
				assert.Equal(t, wfv1.Nodes{"b": {ID: "b"}}, item.Status.Nodes)
			case "missing":
				assert.Nil(t, item.Status.Nodes)
				assert.Equal(t, "v1", item.Status.OffloadNodeStatusVersion)
			}
		}
	})

	t.Run("inline workflows read no offloads", func(t *testing.T) {
		inlineRepo := &pageOffloadRepo{}
		inlineServer, inlineCtx := newOffloadPageServer(t, inlineRepo, &wfv1.Workflow{
			ObjectMeta: metav1.ObjectMeta{Name: "inline", Namespace: "team-00", UID: k8stypes.UID("uid-inline")},
			Status:     wfv1.WorkflowStatus{Nodes: wfv1.Nodes{"inline": {ID: "inline"}}},
		})
		list, err := inlineServer.ListWorkflows(inlineCtx, &workflowpkg.WorkflowListRequest{Namespace: "team-00"})
		require.NoError(t, err)
		require.Len(t, list.Items, 1)
		assert.Empty(t, inlineRepo.requests)
		assert.Zero(t, inlineRepo.lists)
	})
}
