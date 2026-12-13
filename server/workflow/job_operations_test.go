package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	sutils "github.com/argoproj/argo-workflows/v4/server/utils"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
	"github.com/argoproj/argo-workflows/v4/workflow/hydrator"
)

type unavailableApproval struct{ hydrator.Interface }

func (a unavailableApproval) Hydrate(ctx context.Context, wf *wfv1.Workflow) error {
	if wf.Name == "unreadable" {
		return errors.New("private-marker")
	}
	return a.Interface.Hydrate(ctx, wf)
}

func TestPartialApprovalInboxAndIndependentCapacity(t *testing.T) {
	wf := approvalFixture()
	wf.Labels["environment"] = "production"
	other := wf.DeepCopy()
	other.Name = "unreadable"
	other.UID = "other"
	s, ctx, _ := newJobServer(t, wf, other)
	ctx = jobAccess(ctx, true)
	h := NewJobAPI(s.instanceIDService, unavailableApproval{s.hydrator}, nil, nil)
	for range cap(h.reports) {
		h.reports <- struct{}{}
	}
	require.Equal(t, 429, jobRequest(h, ctx, "report?namespace=ns", "").Code)
	const path = "approvals?namespace=ns"
	w := jobRequest(h, ctx, path, "")
	require.Equal(t, 200, w.Code)
	var inbox struct {
		Items      []approval
		Unreadable int
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &inbox))
	require.Len(t, inbox.Items, 1)
	require.Equal(t, 1, inbox.Unreadable)
	require.Equal(t, "production", inbox.Items[0].Environment)
	require.NotContains(t, w.Body.String(), "private-marker")
	for range cap(h.slots) {
		h.slots <- struct{}{}
	}
	require.Equal(t, 503, jobRequest(h, ctx, path, `{"name":"unreadable","uid":"other","version":"42","node":"gate","decision":"approve"}`).Code)
	require.Equal(t, 200, jobRequest(h, ctx, path, `{"name":"request","uid":"uid-request","version":"42","node":"gate","decision":"approve"}`).Code)
}

func TestJobHistoryAcrossStores(t *testing.T) {
	s, ctx, client := newJobServer(t, jobFixture(OnConflictQueue)...)
	ctx = jobAccess(ctx, false)
	live, err := store.NewSQLiteStore(s.instanceIDService)
	require.NoError(t, err)
	defer live.Close()
	archive, err := store.NewSQLiteStore(s.instanceIDService)
	require.NoError(t, err)
	defer archive.Close()
	h := NewJobAPI(s.instanceIDService, s.hydrator, live, nil)
	h.archive = archive
	now := time.Now().UTC().Truncate(time.Second)
	run := func(name string, at time.Time) *wfv1.Workflow {
		wf := jobRun(name, wfv1.WorkflowSucceeded, nil)
		wf.Status.StartedAt = metav1.NewTime(at)
		wf.Status.FinishedAt = metav1.NewTime(at.Add(time.Minute))
		return wf
	}
	rows := []any{run("older", now.Add(-time.Hour)), run("newer", now.Add(time.Hour))}
	for i := range 55 {
		rows = append(rows, jobRun(fmt.Sprint(i), wfv1.WorkflowRunning, nil))
	}
	require.NoError(t, live.Replace(rows, "1"))
	require.NoError(t, archive.Add(run("archived", now.Add(-10*time.Minute))))
	w := jobRequest(h, ctx, "preview?namespace=ns&kind=WorkflowTemplate&name=tpl", "")
	require.Equal(t, 200, w.Code)
	var p jobPreview
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	require.Equal(t, 55, p.Active)
	require.Len(t, p.Runs, 50)
	require.NotNil(t, p.LastSuccess)
	for _, a := range client.Actions() {
		require.NotEqual(t, "list", a.GetVerb())
	}
	path := "comparison?namespace=ns&label=" + common.LabelKeyWorkflowTemplate + "&name=tpl&before=" + now.Format(time.RFC3339)
	require.Contains(t, jobRequest(h, ctx, path, "").Body.String(), "uid-archived")
	h.archive = nil
	require.Contains(t, jobRequest(h, ctx, path, "").Body.String(), "uid-older")
}

// Benchmark the compact SQL read, deduplication, duration sorting and preview
// with up to 100k rows per source. The second SQLite store models archive
// reads, not production network latency. Fixture setup is untimed.
func BenchmarkJobOperations(b *testing.B) {
	for _, size := range []int{10000, 50000, maxFacts} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			live, err := store.NewSQLiteStore(instanceid.NewService(""))
			require.NoError(b, err)
			defer live.Close()
			now := time.Now().UTC().Truncate(time.Second)
			rows := make([]any, size)
			for i := range rows {
				wf := jobRun(fmt.Sprint(i), wfv1.WorkflowSucceeded, nil)
				wf.Spec = wfv1.WorkflowSpec{}
				wf.Status.StartedAt = metav1.NewTime(now.Add(-time.Duration(i) * time.Second))
				wf.Status.FinishedAt = metav1.NewTime(wf.Status.StartedAt.Add(time.Second))
				if i < 50 {
					wf.Status.Phase = wfv1.WorkflowRunning
				}
				rows[i] = wf
			}
			require.NoError(b, live.Replace(rows, "1"))
			archive, err := store.NewSQLiteStore(instanceid.NewService(""))
			require.NoError(b, err)
			defer archive.Close()
			for _, row := range rows {
				wf := row.(*wfv1.Workflow)
				wf.UID = "archived-" + wf.UID
				wf.Name = "archived-" + wf.Name
				wf.Status.Phase = wfv1.WorkflowSucceeded
			}
			require.NoError(b, archive.Replace(rows, "1"))
			rows = nil
			opts := sutils.ListOptions{Namespace: jobNamespace, Limit: maxFacts + 1, MinStartedAt: now.AddDate(0, 0, -30), MaxStartedAt: now}
			b.Run("disjoint", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					liveRows, err := live.ListRunFacts(b.Context(), opts)
					require.NoError(b, err)
					archiveRows, err := archive.ListRunFacts(b.Context(), opts)
					require.NoError(b, err)
					out := runReport{From: opts.MinStartedAt, Until: now}
					out.aggregate(liveRows, archiveRows)
					require.Equal(b, 2*size-50, out.Completed)
					require.False(b, out.Truncated)
				}
			})
			b.Run("overlap", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					facts, err := live.ListRunFacts(b.Context(), opts)
					require.NoError(b, err)
					out := runReport{From: now.AddDate(0, 0, -30), Until: now}
					out.aggregate(facts, facts)
					require.Equal(b, size-50, out.Completed)
				}
			})
			b.Run("preview", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					count, _, runs, err := live.JobPreview(b.Context(), jobNamespace, common.LabelKeyWorkflowTemplate, jobName)
					require.NoError(b, err)
					require.Equal(b, 50, count)
					require.Len(b, runs, 50)
				}
			})
		})
	}
}
