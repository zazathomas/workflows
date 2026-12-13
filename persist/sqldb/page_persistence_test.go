package sqldb

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	sutils "github.com/argoproj/argo-workflows/v4/server/utils"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/util/logging"
	usqldb "github.com/argoproj/argo-workflows/v4/util/sqldb"
)

// Both database integration suites call this after migrating their disposable database.
func testPagePersistence(t *testing.T, proxy *usqldb.SessionProxy) {
	t.Helper()
	ctx := logging.TestContext(t.Context())
	repo, err := NewOffloadNodeStatusRepo(ctx, logging.RequireLoggerFromContext(ctx), proxy, "page-test", "argo_workflows")
	require.NoError(t, err)
	var pairs []UUIDVersion
	for i := range 4 {
		ns := "page-test"
		if i == 3 {
			ns = "other"
		}
		name := fmt.Sprint(i)
		version, err := repo.Save(ctx, "page-uid", ns, wfv1.Nodes{name: {Name: name}})
		require.NoError(t, err)
		if i != 2 { // one unrequested version, plus one in another namespace
			pairs = append(pairs, UUIDVersion{UID: "page-uid", Version: version})
		}
	}
	wanted := pairs[1]
	pairs = append(pairs[:1:1], pairs[2])
	for i := range offloadPageChunkSize * 2 {
		pairs = append(pairs, UUIDVersion{UID: fmt.Sprint(i), Version: "missing"})
	}
	pairs = append(pairs, wanted, wanted)
	rows, err := repo.(OffloadNodeStatusBulkReader).ListByUIDVersions(ctx, "page-test", pairs)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, "0", rows[pairs[0]]["0"].Name)
	require.Equal(t, "1", rows[wanted]["1"].Name)

	archive := NewWorkflowArchive(proxy, "page-test", "", instanceid.NewService(""))
	now := metav1.Now()
	for i := range 3 {
		name := fmt.Sprintf("page-test-%d", i)
		// In particular, the caller need not initialize Labels.
		require.NoError(t, archive.ArchiveWorkflow(ctx, &wfv1.Workflow{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "page-test", UID: types.UID(name), CreationTimestamp: now},
			Status:     wfv1.WorkflowStatus{Phase: wfv1.WorkflowSucceeded, StartedAt: now, FinishedAt: now},
		}))
	}
	opts := sutils.ListOptions{Namespace: "page-test"}
	facts, err := archive.(RunFacts).ListRunFacts(ctx, opts.WithLimit(4))
	require.NoError(t, err)
	require.Len(t, facts, 3)
	require.NotEmpty(t, facts[0].UID)
	require.Equal(t, wfv1.WorkflowSucceeded, facts[0].Phase)
	previous := opts.WithLimit(1)
	previous.SucceededBefore = now.Add(time.Second)
	prior, err := archive.(RunFacts).ListRunFacts(ctx, previous)
	require.NoError(t, err)
	require.Len(t, prior, 1)
	require.NotEmpty(t, prior[0].Name)
	previous.SucceededBefore = prior[0].StartedAt
	prior, err = archive.(RunFacts).ListRunFacts(ctx, previous)
	require.NoError(t, err)
	require.Empty(t, prior)
	count, err := archive.CountWorkflows(ctx, opts)
	require.NoError(t, err)
	require.EqualValues(t, 3, count)
	more, err := archive.HasMoreWorkflows(ctx, opts.WithLimit(2))
	require.NoError(t, err)
	require.True(t, more)
	page, err := archive.ListWorkflows(ctx, opts.WithOffset(2).WithLimit(2))
	require.NoError(t, err)
	require.Len(t, page, 1)
}
