package workflow

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"

	persist "github.com/argoproj/argo-workflows/v4/persist/sqldb"
	"github.com/argoproj/argo-workflows/v4/persist/sqldb/mocks"
	workflowpkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/workflow"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	wffake "github.com/argoproj/argo-workflows/v4/pkg/client/clientset/versioned/fake"
	"github.com/argoproj/argo-workflows/v4/server/clusterworkflowtemplate"
	sutils "github.com/argoproj/argo-workflows/v4/server/utils"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
	"github.com/argoproj/argo-workflows/v4/server/workflowtemplate"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
)

const countBudgetInstanceID = "count-budget-instanceid"

// countBudgetLister is the store a list request reads. It counts the full reads, the projection
// reads and the counts, so a test can state exactly which reads a page costs.
type countBudgetLister struct {
	*store.SQLiteStore
	lists, projections, counts int
}

func (l *countBudgetLister) ListWorkflows(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (*wfv1.WorkflowList, error) {
	l.lists++
	return l.SQLiteStore.ListWorkflows(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
}

func (l *countBudgetLister) ListWorkflowProjections(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (wfv1.Workflows, error) {
	l.projections++
	return l.SQLiteStore.ListWorkflowProjections(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
}

func (l *countBudgetLister) CountWorkflows(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (int64, error) {
	l.counts++
	return l.SQLiteStore.CountWorkflows(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
}

// countBudgetArchive answers the archive reads a list request makes and records each request, so a
// test can tell a requested total from an unnecessary count.
type countBudgetArchive struct {
	*mocks.WorkflowArchive
	mu           sync.Mutex
	counts       int
	lists        int
	hasMores     int
	listRequests []sutils.ListOptions
	rows         wfv1.Workflows
	total        int64
}

func newCountBudgetArchive(rows wfv1.Workflows) *countBudgetArchive {
	a := &countBudgetArchive{WorkflowArchive: &mocks.WorkflowArchive{}, rows: rows, total: int64(len(rows))}
	a.On("IsEnabled").Return(true)
	return a
}

func (a *countBudgetArchive) CountWorkflows(context.Context, sutils.ListOptions) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.counts++
	return a.total, nil
}

// ListWorkflows answers like the SQL archive: a non-positive limit reads to the end, and the
// offset is a numeric row offset.
func (a *countBudgetArchive) ListWorkflows(_ context.Context, options sutils.ListOptions) (wfv1.Workflows, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lists++
	a.listRequests = append(a.listRequests, options)
	offset := max(options.Offset, 0)
	if offset >= len(a.rows) {
		return nil, nil
	}
	rows := a.rows[offset:]
	if options.Limit > 0 && len(rows) > options.Limit {
		rows = rows[:options.Limit]
	}
	return append(wfv1.Workflows(nil), rows...), nil
}

func (a *countBudgetArchive) HasMoreWorkflows(_ context.Context, options sutils.ListOptions) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.hasMores++
	return len(a.rows) > max(options.Offset, 0)+max(options.Limit, 0), nil
}

func (a *countBudgetArchive) lastRequest(t *testing.T) sutils.ListOptions {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	require.NotEmpty(t, a.listRequests)
	return a.listRequests[len(a.listRequests)-1]
}

// countBudgetFixture holds live workflows in one namespace and a store that counts its reads.
type countBudgetFixture struct {
	instanceIDService instanceid.Service
	store             *store.SQLiteStore
	lister            *countBudgetLister
	wfClient          *wffake.Clientset
	ctx               context.Context
	offloads          *mocks.OffloadNodeStatusRepo
	workflows         []*wfv1.Workflow
}

func newCountBudgetFixture(t *testing.T, live int) *countBudgetFixture {
	t.Helper()
	instanceIDService := instanceid.NewService(countBudgetInstanceID)
	inner, err := store.NewSQLiteStore(instanceIDService)
	require.NoError(t, err)
	t.Cleanup(func() { _ = inner.Close() })
	base := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	workflows := make([]*wfv1.Workflow, 0, live)
	for i := range live {
		started := metav1.NewTime(base.Add(-time.Duration(i) * time.Minute))
		wf := &wfv1.Workflow{
			ObjectMeta: metav1.ObjectMeta{
				UID:               k8stypes.UID(fmt.Sprintf("uid-%02d", i)),
				Name:              fmt.Sprintf("run-%02d", i),
				Namespace:         "team-00",
				ResourceVersion:   fmt.Sprintf("rv-%02d", i),
				CreationTimestamp: started,
				Labels:            map[string]string{common.LabelKeyControllerInstanceID: countBudgetInstanceID},
			},
			Status: wfv1.WorkflowStatus{Phase: wfv1.WorkflowSucceeded, StartedAt: started},
		}
		require.NoError(t, inner.Add(wf))
		workflows = append(workflows, wf)
	}
	wfClient := wffake.NewClientset()
	offloads := &mocks.OffloadNodeStatusRepo{}
	offloads.On("IsEnabled").Return(false)
	return &countBudgetFixture{
		instanceIDService: instanceIDService,
		store:             inner,
		lister:            &countBudgetLister{SQLiteStore: inner},
		wfClient:          wfClient,
		ctx:               baselineCaller(t, wfClient),
		offloads:          offloads,
		workflows:         workflows,
	}
}

func (f *countBudgetFixture) server(archive persist.WorkflowArchive, lister store.WorkflowLister, wfStore store.WorkflowStore) *workflowServer {
	namespaceAll := metav1.NamespaceAll
	return NewServer(f.ctx, f.instanceIDService, f.offloads, archive, f.wfClient, lister, wfStore,
		workflowtemplate.NewClientStore(), clusterworkflowtemplate.NewClientStore(), nil, &namespaceAll, nil).(*workflowServer)
}

func countBudgetArchivedRows() wfv1.Workflows {
	base := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	rows := make(wfv1.Workflows, 0, 3)
	for i := range 3 {
		started := metav1.NewTime(base.Add(-time.Duration(i) * time.Minute))
		rows = append(rows, wfv1.Workflow{
			ObjectMeta: metav1.ObjectMeta{
				UID:               k8stypes.UID(fmt.Sprintf("archived-uid-%d", i)),
				Name:              fmt.Sprintf("archived-%d", i),
				Namespace:         "team-00",
				CreationTimestamp: started,
			},
			Status: wfv1.WorkflowStatus{Phase: wfv1.WorkflowSucceeded, StartedAt: started},
		})
	}
	return rows
}

func listPageRequest(limit int64, continueToken string) *workflowpkg.WorkflowListRequest {
	return &workflowpkg.WorkflowListRequest{
		Namespace:   "team-00",
		ListOptions: &metav1.ListOptions{Limit: limit, Continue: continueToken},
	}
}

// TestListWorkflowsPagesWithoutCounts checks the page budget: a page that lies within the live
// workflows, and a page that ends exactly at their last one, are read without counting the scope or
// touching the archive. Only an offset past every live workflow, which has to be translated into
// the archive's numeric offset, is counted.
func TestListWorkflowsPagesWithoutCounts(t *testing.T) {
	f := newCountBudgetFixture(t, 5)
	archive := newCountBudgetArchive(nil)
	server := f.server(archive, f.lister, nil)

	first, err := server.ListWorkflows(f.ctx, listPageRequest(2, ""))
	require.NoError(t, err)
	require.Len(t, first.Items, 2)
	assert.Equal(t, "run-00", first.Items[0].Name)
	assert.Equal(t, "run-01", first.Items[1].Name)
	assert.Equal(t, "2", first.Continue)
	assert.Nil(t, first.RemainingItemCount)
	assert.Zero(t, f.lister.counts, "a page within the live workflows is not counted")
	assert.Equal(t, 1, f.lister.lists, "the page is read with one row beyond its limit")
	assert.Zero(t, archive.counts+archive.lists+archive.haveMores())

	second, err := server.ListWorkflows(f.ctx, listPageRequest(2, "2"))
	require.NoError(t, err)
	require.Len(t, second.Items, 2)
	assert.Equal(t, "run-02", second.Items[0].Name)
	assert.Equal(t, "run-03", second.Items[1].Name)
	assert.Equal(t, "4", second.Continue)
	assert.Zero(t, f.lister.counts)
	assert.Equal(t, 2, f.lister.lists)

	// A short live page ends at the last live workflow: the archive offset is zero, so its numeric
	// offset needs no count either, and an empty archive has no continuation.
	last, err := server.ListWorkflows(f.ctx, listPageRequest(2, "4"))
	require.NoError(t, err)
	require.Len(t, last.Items, 1)
	assert.Equal(t, "run-04", last.Items[0].Name)
	assert.Empty(t, last.Continue)
	assert.Zero(t, f.lister.counts)
	assert.Equal(t, 3, f.lister.lists)
	assert.Equal(t, 1, archive.lists)
	assert.Zero(t, archive.counts)

	// An empty live page at a later offset cannot say how many live workflows it skipped, so it is
	// counted once to translate the offset.
	beyond, err := server.ListWorkflows(f.ctx, listPageRequest(2, "8"))
	require.NoError(t, err)
	assert.Empty(t, beyond.Items)
	assert.Empty(t, beyond.Continue)
	assert.Equal(t, 1, f.lister.counts, "only the live/archive offset translation is counted")
	assert.Equal(t, 2, archive.lists)
	assert.Zero(t, archive.counts)
	assert.Zero(t, archive.haveMores())
}

// TestListWorkflowsArchivePageWithoutCounts checks a page that reaches the archive: the live page
// is read with one row beyond its limit, the archive with one row beyond its limit, and the
// continuation column is the numeric offset the next page starts at.
func TestListWorkflowsArchivePageWithoutCounts(t *testing.T) {
	f := newCountBudgetFixture(t, 5)
	archive := newCountBudgetArchive(countBudgetArchivedRows())
	server := f.server(archive, f.lister, nil)

	page, err := server.ListWorkflows(f.ctx, listPageRequest(2, "5"))
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	assert.Equal(t, "archived-0", page.Items[0].Name)
	assert.Equal(t, "archived-1", page.Items[1].Name)
	assert.Equal(t, "7", page.Continue)
	assert.Equal(t, 1, f.lister.counts, "the empty live page is counted to translate the offset")
	request := archive.lastRequest(t)
	assert.Equal(t, 0, request.Offset)
	assert.Equal(t, 3, request.Limit, "the archive is read with one row beyond the page")
	assert.Equal(t, 1, archive.lists)
	assert.Zero(t, archive.haveMores())

	// The last archived row fills the page without another one following it.
	tail, err := server.ListWorkflows(f.ctx, listPageRequest(2, "7"))
	require.NoError(t, err)
	require.Len(t, tail.Items, 1)
	assert.Equal(t, "archived-2", tail.Items[0].Name)
	assert.Empty(t, tail.Continue)
	assert.Equal(t, 2, f.lister.counts)
	request = archive.lastRequest(t)
	assert.Equal(t, 2, request.Offset)
	assert.Equal(t, 3, request.Limit)
	assert.Equal(t, 2, archive.lists)
}

// TestListWorkflowsFullLivePageProbesTheArchiveForContinuation covers the live boundary a page can
// land on exactly: the live rows fill the page and none follows them, so the continuation is the
// archive's first row, learned by a probe rather than a count of either source.
func TestListWorkflowsFullLivePageProbesTheArchiveForContinuation(t *testing.T) {
	f := newCountBudgetFixture(t, 2)
	archive := newCountBudgetArchive(countBudgetArchivedRows())
	server := f.server(archive, f.lister, nil)

	page, err := server.ListWorkflows(f.ctx, listPageRequest(2, ""))
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	assert.Equal(t, "2", page.Continue)
	assert.Zero(t, f.lister.counts)
	assert.Zero(t, archive.counts)
	assert.Zero(t, archive.lists, "the page itself holds no archived row")
	assert.Equal(t, 1, archive.haveMores(), "only the continuation probes the archive")

	next, err := server.ListWorkflows(f.ctx, listPageRequest(2, "2"))
	require.NoError(t, err)
	require.Len(t, next.Items, 2)
	assert.Equal(t, "archived-0", next.Items[0].Name)
	assert.Equal(t, "archived-1", next.Items[1].Name)
	assert.Equal(t, "4", next.Continue)
	assert.Equal(t, 1, f.lister.counts)
	assert.Equal(t, 1, archive.lists)
}

// TestListWorkflowsRemainingCountKeepsExactTotals checks that a requested total still covers both
// sources exactly, while the page and archive reads do not ask for an extra row they do not need.
func TestListWorkflowsRemainingCountKeepsExactTotals(t *testing.T) {
	f := newCountBudgetFixture(t, 5)
	archive := newCountBudgetArchive(countBudgetArchivedRows())
	server := f.server(archive, f.lister, nil)
	request := func(limit int64, continueToken string) *workflowpkg.WorkflowListRequest {
		r := listPageRequest(limit, continueToken)
		r.ListOptions.FieldSelector = "ext.showRemainingItemCount=true"
		return r
	}

	// The page lies within the live workflows: the exact total counts both sources, but the archive
	// is not read and its count is the only archive call.
	first, err := server.ListWorkflows(f.ctx, request(2, "1"))
	require.NoError(t, err)
	require.Len(t, first.Items, 2)
	require.NotNil(t, first.RemainingItemCount)
	assert.Equal(t, int64(5), *first.RemainingItemCount)
	assert.Equal(t, "3", first.Continue)
	assert.Equal(t, 1, f.lister.counts)
	assert.Equal(t, 1, archive.counts)
	assert.Zero(t, archive.lists, "a page within the live workflows does not read the archive")

	// The page reaches the archive: the exact remaining count spans both sources, and the archived
	// row is read with the exact limit the page needs.
	across, err := server.ListWorkflows(f.ctx, request(2, "4"))
	require.NoError(t, err)
	require.Len(t, across.Items, 2)
	require.NotNil(t, across.RemainingItemCount)
	assert.Equal(t, int64(2), *across.RemainingItemCount)
	assert.Equal(t, "6", across.Continue)
	assert.Equal(t, 2, f.lister.counts)
	assert.Equal(t, 2, archive.counts)
	require.Equal(t, 1, archive.lists)
	assert.Equal(t, 1, archive.lastRequest(t).Limit, "an exact total needs no extra archived row")
}

// TestListWorkflowsUncountedPageAtWatchHub checks the production read: the hub pairs the page with
// the version it was read at, the live rows are projected for a supported mask, and the page costs
// no count. An empty page still carries the hub's version, and only an offset past every live
// workflow is counted to reach the archive.
func TestListWorkflowsUncountedPageAtWatchHub(t *testing.T) {
	f := newCountBudgetFixture(t, 5)
	archive := newCountBudgetArchive(nil)
	hub := newWorkflowWatchHub(f.ctx, f.store, f.lister, f.store, f.instanceIDService)
	const version = "count-budget-version-1"
	objects := make([]any, 0, len(f.workflows))
	for _, wf := range f.workflows {
		objects = append(objects, wf)
	}
	require.NoError(t, hub.Replace(objects, version))
	server := f.server(archive, hub, nil)
	request := func(limit int64, continueToken, selector string) *workflowpkg.WorkflowListRequest {
		r := listPageRequest(limit, continueToken)
		r.Fields = "metadata,items.metadata.name,items.status.phase"
		r.ListOptions.LabelSelector = selector
		return r
	}

	page, err := server.ListWorkflows(f.ctx, request(2, "", ""))
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	assert.Equal(t, "run-00", page.Items[0].Name)
	assert.Equal(t, "run-01", page.Items[1].Name)
	assert.Equal(t, "2", page.Continue)
	assert.Equal(t, version, page.ResourceVersion)
	assert.Equal(t, 1, f.lister.projections, "the live rows are read from the compact projection")
	assert.Zero(t, f.lister.counts)
	assert.Zero(t, archive.counts+archive.lists+archive.haveMores())

	// A page that matches nothing still carries the version it was read at.
	empty, err := server.ListWorkflows(f.ctx, request(2, "", "team=missing"))
	require.NoError(t, err)
	assert.Empty(t, empty.Items)
	assert.Empty(t, empty.Continue)
	assert.Equal(t, version, empty.ResourceVersion)
	assert.Zero(t, f.lister.counts)
	assert.Equal(t, 1, archive.lists, "an empty page still asks the archive whether it holds the rest of the page")

	// A page that ends exactly at the last live workflow is full from the live rows and is neither
	// counted nor sent to the archive.
	tail, err := server.ListWorkflows(f.ctx, request(2, "3", ""))
	require.NoError(t, err)
	require.Len(t, tail.Items, 2)
	assert.Equal(t, "run-03", tail.Items[0].Name)
	assert.Equal(t, "run-04", tail.Items[1].Name)
	assert.Empty(t, tail.Continue)
	assert.Zero(t, f.lister.counts)
	assert.Equal(t, 1, archive.lists, "a page full of live rows does not read the archive")

	// A page beyond every live workflow needs the live count to translate its offset.
	beyond, err := server.ListWorkflows(f.ctx, request(2, "9", ""))
	require.NoError(t, err)
	assert.Empty(t, beyond.Items)
	assert.Equal(t, version, beyond.ResourceVersion)
	assert.Equal(t, 1, f.lister.counts)
	require.Equal(t, 2, archive.lists)
	assert.Equal(t, 4, archive.lastRequest(t).Offset)
}

// haveMores is how many continuation probes the archive served. A page that reads its archive rows
// learns its continuation from them, so only a live page full at the live boundary probes the
// archive on its own.
func (a *countBudgetArchive) haveMores() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hasMores
}
