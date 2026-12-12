package workflow

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"

	"github.com/argoproj/argo-workflows/v4/persist/sqldb"
	"github.com/argoproj/argo-workflows/v4/persist/sqldb/mocks"
	workflowpkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/workflow"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	v1alpha "github.com/argoproj/argo-workflows/v4/pkg/client/clientset/versioned/fake"
	"github.com/argoproj/argo-workflows/v4/server/clusterworkflowtemplate"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
	"github.com/argoproj/argo-workflows/v4/server/workflowtemplate"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
)

const projectionInstanceID = "projection-instanceid"

func TestCompactListFieldsSupported(t *testing.T) {
	for _, supported := range []string{
		"items.status.phase",
		"items.status.phase,items.status.startedAt,items.status.finishedAt",
		"metadata,items.metadata.name,items.metadata.creationTimestamp,items.status.finishedAt",
		"items.metadata.labels",
		"items.metadata.labels.app",
		"metadata,items.status.phase",
	} {
		assert.True(t, compactListFieldsSupported(supported), "%q should be served from a compact projection", supported)
	}
	for _, unsupported := range []string{
		"",
		"-items.status.nodes",
		"items",
		"items.spec",
		"items.spec.entrypoint,items.status.phase",
		"items.metadata",
		"items.metadata.annotations",
		"items.status",
		"items.status.nodes",
		"items.metadata.name,items.status.message",
	} {
		assert.False(t, compactListFieldsSupported(unsupported), "%q must use the full workflow rows", unsupported)
	}
}

// countingProjector is a SQLite store that records which read served each list page.
type countingProjector struct {
	*store.SQLiteStore
	projections atomic.Int64
	fullLists   atomic.Int64
}

func (s *countingProjector) ListWorkflowProjections(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (wfv1.Workflows, error) {
	s.projections.Add(1)
	return s.SQLiteStore.ListWorkflowProjections(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
}

func (s *countingProjector) ListWorkflows(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (*wfv1.WorkflowList, error) {
	s.fullLists.Add(1)
	return s.SQLiteStore.ListWorkflows(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
}

// fullOnlyStore is the same store without a compact read: it exposes no WorkflowProjector, so every
// list through it decodes the stored workflows exactly as before.
type fullOnlyStore struct {
	store.WorkflowStore
	inner *store.SQLiteStore
}

func (s *fullOnlyStore) ListWorkflows(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (*wfv1.WorkflowList, error) {
	return s.inner.ListWorkflows(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
}

func (s *fullOnlyStore) CountWorkflows(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (int64, error) {
	return s.inner.CountWorkflows(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
}

func (s *fullOnlyStore) WorkflowsByUID(ctx context.Context, uids []k8stypes.UID) (wfv1.Workflows, error) {
	return s.inner.WorkflowsByUID(ctx, uids)
}

// projectionFixture holds live workflows in two namespaces, with equal and missing start times and
// fields only the stored JSON carries.
func projectionFixture(t *testing.T) []*wfv1.Workflow {
	t.Helper()
	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	makeWorkflow := func(uid, namespace string, started metav1.Time, phase wfv1.WorkflowPhase) *wfv1.Workflow {
		return &wfv1.Workflow{
			ObjectMeta: metav1.ObjectMeta{
				UID:               k8stypes.UID(uid),
				Name:              "run-" + uid,
				Namespace:         namespace,
				ResourceVersion:   "rv-" + uid,
				CreationTimestamp: started,
				Labels: map[string]string{
					common.LabelKeyControllerInstanceID: projectionInstanceID,
					common.LabelKeyWorkflowTemplate:     "template-" + uid,
					"app":                               "parity",
				},
				Annotations: map[string]string{
					"workflows.argoproj.io/title": "title-" + uid,
					"not-projected":               "annotation-" + uid,
				},
			},
			Spec: wfv1.WorkflowSpec{Entrypoint: "entry-" + uid},
			Status: wfv1.WorkflowStatus{
				Phase:     phase,
				StartedAt: started,
				Nodes:     wfv1.Nodes{"node": {ID: "node-" + uid}},
			},
		}
	}
	started := func(offset time.Duration) metav1.Time {
		if offset == 0 {
			return metav1.Time{}
		}
		return metav1.NewTime(base.Add(offset))
	}
	a := makeWorkflow("uid-a", "team-00", started(0), wfv1.WorkflowRunning)
	b := makeWorkflow("uid-b", "team-00", started(0), wfv1.WorkflowSucceeded)
	b.Status.FinishedAt = metav1.NewTime(base.Add(time.Hour))
	d := makeWorkflow("uid-d", "team-00", started(-2*time.Hour), wfv1.WorkflowFailed)
	d.Status.FinishedAt = metav1.NewTime(base.Add(-time.Hour))
	missing := makeWorkflow("uid-c", "team-00", metav1.Time{}, wfv1.WorkflowPending)
	other := makeWorkflow("uid-e", "team-01", started(-time.Hour), wfv1.WorkflowRunning)
	return []*wfv1.Workflow{a, b, missing, d, other}
}

// newProjectionServers builds two servers over the same fixture: one that may serve supported masks
// from the store's compact read, and one that cannot, so the full read is the reference.
func newProjectionServers(t *testing.T, archive sqldb.WorkflowArchive) (projected, full *workflowServer, counting *countingProjector, ctx context.Context) {
	t.Helper()
	instanceIDService := instanceid.NewService(projectionInstanceID)
	inner, err := store.NewSQLiteStore(instanceIDService)
	require.NoError(t, err)
	t.Cleanup(func() { _ = inner.Close() })
	for _, wf := range projectionFixture(t) {
		require.NoError(t, inner.Add(wf))
	}
	counting = &countingProjector{SQLiteStore: inner}
	wfClient := v1alpha.NewClientset()
	ctx = baselineCaller(t, wfClient)
	noNodes := &pageOffloadRepo{}
	namespaceAll := metav1.NamespaceAll
	newFor := func(lister store.WorkflowLister, wfStore store.WorkflowStore) *workflowServer {
		return NewServer(ctx, instanceIDService, noNodes, archive, wfClient, lister, wfStore,
			workflowtemplate.NewClientStore(), clusterworkflowtemplate.NewClientStore(), nil, &namespaceAll, nil).(*workflowServer)
	}
	projected = newFor(counting, counting)
	fallback := &fullOnlyStore{WorkflowStore: inner, inner: inner}
	full = newFor(fallback, fallback)
	return projected, full, counting, ctx
}

// TestListWorkflowsProjectsSupportedFields checks that every supported mask returns exactly the list
// the full read returns, for the same authorization and filters, while the page was actually served
// by the compact read: no stored JSON was decoded and no offloaded node status was hydrated.
func TestListWorkflowsProjectsSupportedFields(t *testing.T) {
	masks := map[string]string{
		"cli name fields":     "metadata,items.metadata.name,items.metadata.creationTimestamp,items.status.finishedAt",
		"identity and status": "items.metadata.name,items.metadata.namespace,items.metadata.uid,items.metadata.resourceVersion,items.metadata.creationTimestamp,items.metadata.labels,items.status.phase,items.status.startedAt,items.status.finishedAt",
		"labels and phase":    "items.metadata.labels,items.status.phase",
		"scoped page":         "items.status.phase,items.metadata.name,items.status.startedAt",
	}
	for name, mask := range masks {
		t.Run(name, func(t *testing.T) {
			projected, full, counting, ctx := newProjectionServers(t, newBaselineArchive())
			request := func() *workflowpkg.WorkflowListRequest {
				return &workflowpkg.WorkflowListRequest{Namespace: "team-00", Fields: mask, ListOptions: &metav1.ListOptions{Limit: 2}}
			}
			want, err := full.ListWorkflows(ctx, request())
			require.NoError(t, err)
			got, err := projected.ListWorkflows(ctx, request())
			require.NoError(t, err)

			assert.Equal(t, want, got)
			assert.Equal(t, int64(1), counting.projections.Load(), "the page should be served by the compact read")
			assert.Zero(t, counting.fullLists.Load(), "a projected page must not decode the stored workflows")
			// The fixture holds node status and spec; neither can have been read for this page.
			for _, item := range got.Items {
				assert.Empty(t, item.Spec.Entrypoint)
				assert.Empty(t, item.Status.Nodes)
			}
		})
	}
}

// TestListWorkflowsProjectionPreservesTotals checks that a projected page keeps the upstream
// metadata: the continuation, the remaining item count and the resourceVersion do not depend on how
// the page's rows were read.
func TestListWorkflowsProjectionPreservesTotals(t *testing.T) {
	projected, full, counting, ctx := newProjectionServers(t, newBaselineArchive())
	request := func() *workflowpkg.WorkflowListRequest {
		return &workflowpkg.WorkflowListRequest{
			Namespace:   "team-00",
			Fields:      "metadata,items.metadata.name,items.status.phase",
			ListOptions: &metav1.ListOptions{Limit: 1, FieldSelector: "ext.showRemainingItemCount=true"},
		}
	}
	want, err := full.ListWorkflows(ctx, request())
	require.NoError(t, err)
	got, err := projected.ListWorkflows(ctx, request())
	require.NoError(t, err)

	assert.Equal(t, want.ListMeta, got.ListMeta)
	assert.Equal(t, want.Items, got.Items)
	require.NotNil(t, got.RemainingItemCount)
	assert.Equal(t, int64(3), *got.RemainingItemCount)
	assert.Equal(t, "1", got.Continue)
	assert.Equal(t, int64(1), counting.projections.Load())
}

// TestListWorkflowsArchivePageUsesFullRows checks the source fallback: an archived row has no compact
// read, so a page that reaches the archive is read in full, even for a supported mask.
func TestListWorkflowsArchivePageUsesFullRows(t *testing.T) {
	archived := &wfv1.Workflow{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "run-archived",
			Namespace:         "team-00",
			UID:               k8stypes.UID("uid-archived"),
			CreationTimestamp: metav1.NewTime(time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)),
		},
		Spec:   wfv1.WorkflowSpec{Entrypoint: "archived-entry"},
		Status: wfv1.WorkflowStatus{Phase: wfv1.WorkflowSucceeded, FinishedAt: metav1.NewTime(time.Date(2026, 4, 1, 11, 0, 0, 0, time.UTC))},
	}
	archive := &baselineArchive{WorkflowArchive: &mocks.WorkflowArchive{}}
	archive.On("CountWorkflows", mock.Anything, mock.Anything).Return(int64(1), nil)
	archive.On("ListWorkflows", mock.Anything, mock.Anything).Return(wfv1.Workflows{*archived}, nil)
	archive.On("HasMoreWorkflows", mock.Anything, mock.Anything).Return(false, nil)

	projected, full, counting, ctx := newProjectionServers(t, archive)
	request := func() *workflowpkg.WorkflowListRequest {
		return &workflowpkg.WorkflowListRequest{
			Namespace:   "team-00",
			Fields:      "metadata,items.metadata.name,items.status.phase",
			ListOptions: &metav1.ListOptions{Limit: 10},
		}
	}
	want, err := full.ListWorkflows(ctx, request())
	require.NoError(t, err)
	got, err := projected.ListWorkflows(ctx, request())
	require.NoError(t, err)

	assert.Equal(t, want, got)
	assert.Len(t, got.Items, 5)
	assert.Zero(t, counting.projections.Load(), "a page reaching the archive must be read in full")
	assert.Equal(t, int64(1), counting.fullLists.Load())
}

// TestListWorkflowsUnsupportedFieldsUseFullRows checks the mask fallback: a mask that selects the
// spec, the annotations or node status is served by the full read.
func TestListWorkflowsUnsupportedFieldsUseFullRows(t *testing.T) {
	for _, mask := range []string{
		"items.spec,items.status.phase",
		"items.metadata,items.status.phase",
		"-items.status.nodes",
	} {
		t.Run(mask, func(t *testing.T) {
			projected, full, counting, ctx := newProjectionServers(t, newBaselineArchive())
			request := func() *workflowpkg.WorkflowListRequest {
				return &workflowpkg.WorkflowListRequest{Namespace: "team-00", Fields: mask, ListOptions: &metav1.ListOptions{Limit: 2}}
			}
			want, err := full.ListWorkflows(ctx, request())
			require.NoError(t, err)
			got, err := projected.ListWorkflows(ctx, request())
			require.NoError(t, err)

			assert.Equal(t, want, got)
			assert.Zero(t, counting.projections.Load())
			assert.Equal(t, int64(1), counting.fullLists.Load())
			if mask == "items.spec,items.status.phase" {
				require.NotEmpty(t, got.Items)
				for _, item := range got.Items {
					assert.NotEmpty(t, item.Spec.Entrypoint)
				}
			}
		})
	}
}
