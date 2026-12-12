package workflow

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/util/logging"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
)

func newTestWatchHub(t *testing.T, instanceID string) (*workflowWatchHub, *store.SQLiteStore) {
	t.Helper()
	inner, err := store.NewSQLiteStore(instanceid.NewService(instanceID))
	require.NoError(t, err)
	t.Cleanup(func() { _ = inner.Close() })
	hub := newWorkflowWatchHub(logging.TestContext(t.Context()), inner, inner, instanceid.NewService(instanceID))
	return hub, inner
}

func hubWorkflow(uid, namespace, name, rv string, lbls map[string]string) *wfv1.Workflow {
	if lbls == nil {
		lbls = map[string]string{}
	}
	lbls[common.LabelKeyControllerInstanceID] = "my-instanceid"
	return &wfv1.Workflow{ObjectMeta: metav1.ObjectMeta{
		UID: types.UID(uid), Name: name, Namespace: namespace, ResourceVersion: rv, Labels: lbls,
	}}
}

// nextEvent reads an event the hub has already queued: every hub operation returns only after
// queueing, so a read never waits for a goroutine.
func nextEvent(t *testing.T, ch <-chan watch.Event) watch.Event {
	t.Helper()
	select {
	case ev, open := <-ch:
		require.True(t, open, "subscriber was detached")
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for a hub event")
		return watch.Event{}
	}
}

func requireNoEvent(t *testing.T, ch <-chan watch.Event) {
	t.Helper()
	select {
	case ev, open := <-ch:
		queued := "no event"
		if open {
			queued = ev.Type.String()
		}
		t.Fatalf("expected no hub event, got %s", queued)
	default:
	}
}

func requireDetached(t *testing.T, ch <-chan watch.Event) {
	t.Helper()
	for {
		select {
		case _, open := <-ch:
			if !open {
				return
			}
		default:
			t.Fatal("subscriber was not detached")
		}
	}
}

func (h *workflowWatchHub) subscriberCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

func TestWorkflowWatchHubFanOut(t *testing.T) {
	hub, _ := newTestWatchHub(t, "my-instanceid")

	// Nothing is served before the reflector's first relist.
	list, err := hub.ListWorkflows(logging.TestContext(t.Context()), "", "", "", "", metav1.ListOptions{})
	require.NoError(t, err)
	assert.Empty(t, list.ResourceVersion)
	_, _, exact := hub.subscribeAt("", "ns-a", "", labels.Everything())
	assert.False(t, exact)

	// A zero-item snapshot still carries the version it was read at.
	require.NoError(t, hub.Replace(nil, "opaque-zz"))
	require.True(t, hub.IsSynced())
	list, err = hub.ListWorkflows(logging.TestContext(t.Context()), "", "", "", "", metav1.ListOptions{})
	require.NoError(t, err)
	assert.Empty(t, list.Items)
	assert.Equal(t, "opaque-zz", list.ResourceVersion)

	sel, err := labels.Parse("team=core")
	require.NoError(t, err)
	ctx := logging.TestContext(t.Context())
	rows, subAll, unsubAll, err := hub.subscribeSnapshot(ctx, "ns-a", "", labels.Everything())
	require.NoError(t, err)
	defer unsubAll()
	require.Empty(t, rows)
	_, subFiltered, unsubFiltered, err := hub.subscribeSnapshot(ctx, "ns-a", "", sel)
	require.NoError(t, err)
	defer unsubFiltered()
	_, subOtherNS, unsubOtherNS, err := hub.subscribeSnapshot(ctx, "ns-b", "", labels.Everything())
	require.NoError(t, err)
	defer unsubOtherNS()

	wf := hubWorkflow("uid-1", "ns-a", "run-1", "opaque-mm", map[string]string{"team": "core"})
	require.NoError(t, hub.Add(wf))

	for _, ch := range []<-chan watch.Event{subAll.ch, subFiltered.ch} {
		ev := nextEvent(t, ch)
		assert.Equal(t, watch.Added, ev.Type)
		assert.Equal(t, "run-1", ev.Object.(*wfv1.Workflow).Name)
	}
	requireNoEvent(t, subOtherNS.ch)

	require.NoError(t, hub.Delete(wf))
	assert.Equal(t, watch.Deleted, nextEvent(t, subAll.ch).Type)
}

// TestWorkflowWatchHubCouplesListWithVersion covers the list/subscribe hand-off. Versions are
// opaque: the newest ("aa") sorts before the one it follows ("zz").
func TestWorkflowWatchHubCouplesListWithVersion(t *testing.T) {
	hub, _ := newTestWatchHub(t, "my-instanceid")
	ctx := logging.TestContext(t.Context())
	require.NoError(t, hub.Replace([]any{hubWorkflow("uid-1", "ns-a", "run-1", "opaque-zz", nil)}, "opaque-zz"))

	list, err := hub.ListWorkflows(ctx, "ns-a", "", "", "", metav1.ListOptions{})
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	assert.Equal(t, "opaque-zz", list.ResourceVersion)

	// Subscribing at the version the list was read at attaches before anything can change.
	_, unsub, exact := hub.subscribeAt(list.ResourceVersion, "ns-a", "", labels.Everything())
	require.True(t, exact)
	defer unsub()

	// A change moves the hub on; a later list is labelled with the change's version, and a
	// client still holding the earlier one is not attached: it must be streamed the changes.
	require.NoError(t, hub.Update(hubWorkflow("uid-1", "ns-a", "run-1", "opaque-aa", nil)))
	list, err = hub.ListWorkflows(ctx, "ns-a", "", "", "", metav1.ListOptions{})
	require.NoError(t, err)
	assert.Equal(t, "opaque-aa", list.ResourceVersion)
	assert.Equal(t, "opaque-aa", list.Items[0].ResourceVersion)
	_, _, exact = hub.subscribeAt("opaque-zz", "ns-a", "", labels.Everything())
	assert.False(t, exact)
	assert.Equal(t, 1, hub.subscriberCount())

	_, subscribed, exact := hub.subscribeAt("opaque-aa", "ns-a", "", labels.Everything())
	require.True(t, exact)
	require.NoError(t, hub.Delete(hubWorkflow("uid-1", "ns-a", "run-1", "opaque-bb", nil)))
	assert.Equal(t, watch.Deleted, nextEvent(t, subscribed.ch).Type)

	// A change that carries no version cannot position later changes: the hub keeps its version.
	assert.Equal(t, "opaque-bb", func() string {
		list, err := hub.ListWorkflows(ctx, "ns-a", "", "", "", metav1.ListOptions{})
		require.NoError(t, err)
		return list.ResourceVersion
	}())
	require.NoError(t, hub.Add(hubWorkflow("uid-2", "ns-a", "run-2", "", nil)))
	list, err = hub.ListWorkflows(ctx, "ns-a", "", "", "", metav1.ListOptions{})
	require.NoError(t, err)
	assert.Equal(t, "opaque-bb", list.ResourceVersion)
}

func TestWorkflowWatchHubSnapshotMatchesFollowingEvents(t *testing.T) {
	hub, _ := newTestWatchHub(t, "my-instanceid")
	ctx := logging.TestContext(t.Context())
	managed := hubWorkflow("uid-1", "ns-a", "run-1", "opaque-1", map[string]string{"team": "core"})
	foreign := hubWorkflow("uid-9", "ns-a", "run-9", "opaque-9", nil)
	foreign.Labels[common.LabelKeyControllerInstanceID] = "other-instanceid"
	require.NoError(t, hub.Replace([]any{managed, foreign}, "opaque-1"))

	sel, err := labels.Parse("team=core")
	require.NoError(t, err)
	rows, sub, unsub, err := hub.subscribeSnapshot(ctx, "ns-a", "", sel)
	require.NoError(t, err)
	defer unsub()
	// Another Argo Server instance's workflow is neither announced nor streamed.
	require.Len(t, rows, 1)
	assert.Equal(t, "run-1", rows[0].Name)

	// A named snapshot filters by name and is announced once.
	named, namedSub, unsubNamed, err := hub.subscribeSnapshot(ctx, "ns-a", "run-1", labels.Everything())
	require.NoError(t, err)
	defer unsubNamed()
	require.Len(t, named, 1)

	// The workflow leaves the selector and a new one enters it.
	require.NoError(t, hub.Update(hubWorkflow("uid-1", "ns-a", "run-1", "opaque-2", nil)))
	require.NoError(t, hub.Add(hubWorkflow("uid-2", "ns-a", "run-2", "opaque-3", map[string]string{"team": "core"})))
	assert.Equal(t, watch.Modified, nextEvent(t, namedSub.ch).Type)
	assert.Equal(t, watch.Added, nextEvent(t, namedSub.ch).Type)
	assert.Equal(t, "run-2", nextEvent(t, sub.ch).Object.(*wfv1.Workflow).Name)
	requireNoEvent(t, sub.ch)

	unsub()
	requireDetached(t, sub.ch)
	assert.Equal(t, 1, hub.subscriberCount())
}

// TestWorkflowWatchHubRelistKeepsSubscribersCurrent covers a relist that skipped changes the
// reflector never streamed: the hub has no history to replay, so each subscriber is brought to
// the relisted rows instead.
func TestWorkflowWatchHubRelistKeepsSubscribersCurrent(t *testing.T) {
	hub, _ := newTestWatchHub(t, "my-instanceid")
	ctx := logging.TestContext(t.Context())
	old := func() []any {
		return []any{
			hubWorkflow("uid-gone", "ns-a", "gone", "opaque-1", nil),
			hubWorkflow("uid-old", "ns-a", "recreated", "opaque-1", nil),
			hubWorkflow("uid-exits", "ns-a", "exits", "opaque-1", map[string]string{"team": "core"}),
			hubWorkflow("uid-enters", "ns-a", "enters", "opaque-1", nil),
			hubWorkflow("uid-same", "ns-a", "same", "opaque-1", nil),
		}
	}
	require.NoError(t, hub.Replace(old(), "opaque-1"))
	sel, err := labels.Parse("team=core")
	require.NoError(t, err)
	_, all, unsubAll, exact := hub.subscribeAt("opaque-1", "ns-a", "", labels.Everything())
	require.True(t, exact)
	defer unsubAll()
	_, core, unsubCore, exact := hub.subscribeAt("opaque-1", "ns-a", "", sel)
	require.True(t, exact)
	defer unsubCore()

	// Relisted rows: one workflow was deleted, one recreated under its name, one left and one
	// entered the label selector, one changed and one is unchanged.
	relisted := []any{
		hubWorkflow("uid-new", "ns-a", "recreated", "opaque-2", nil),
		hubWorkflow("uid-exits", "ns-a", "exits", "opaque-2", nil),
		hubWorkflow("uid-enters", "ns-a", "enters", "opaque-2", map[string]string{"team": "core"}),
		hubWorkflow("uid-same", "ns-a", "same", "opaque-2", nil),
	}
	require.NoError(t, hub.Replace(relisted, "opaque-2"))
	require.Equal(t, 2, hub.subscriberCount())

	// An unfiltered subscriber keeps the relisted set, and the old workflow leaves it before
	// the one recreated under its name enters.
	var delivered []string
	for range 6 {
		ev := nextEvent(t, all.ch)
		wf := ev.Object.(*wfv1.Workflow)
		delivered = append(delivered, ev.Type.String()+":"+string(wf.UID))
	}
	assert.Equal(t, "ADDED:uid-new", delivered[5])
	assert.ElementsMatch(t, []string{"DELETED:uid-gone", "DELETED:uid-old", "MODIFIED:uid-exits", "MODIFIED:uid-enters", "MODIFIED:uid-same"}, delivered[:5])
	requireNoEvent(t, all.ch)

	// A selector subscriber removes the workflow that left its selector and gains the one that entered.
	var filtered []string
	for range 2 {
		ev := nextEvent(t, core.ch)
		filtered = append(filtered, ev.Type.String()+":"+ev.Object.(*wfv1.Workflow).Name)
	}
	assert.ElementsMatch(t, []string{"DELETED:exits", "ADDED:enters"}, filtered)
	requireNoEvent(t, core.ch)

	// The subscribers now hold exactly what a fresh snapshot and a fresh list return.
	fresh, err := hub.ListWorkflows(ctx, "ns-a", "", "", "", metav1.ListOptions{})
	require.NoError(t, err)
	assert.Equal(t, "opaque-2", fresh.ResourceVersion)
	var freshUIDs []string
	for _, wf := range fresh.Items {
		freshUIDs = append(freshUIDs, string(wf.UID))
	}
	assert.ElementsMatch(t, []string{"uid-new", "uid-exits", "uid-enters", "uid-same"}, freshUIDs)

	// A relist at the version the hub is already at skipped nothing.
	require.NoError(t, hub.Replace(relisted, "opaque-2"))
	requireNoEvent(t, all.ch)

	// Changes after the relist stream as before.
	require.NoError(t, hub.Delete(hubWorkflow("uid-same", "ns-a", "same", "opaque-3", nil)))
	assert.Equal(t, watch.Deleted, nextEvent(t, all.ch).Type)
	requireNoEvent(t, core.ch)
}

func TestWorkflowWatchHubOverflowDetachesSubscriber(t *testing.T) {
	hub, _ := newTestWatchHub(t, "my-instanceid")
	ctx := logging.TestContext(t.Context())
	require.NoError(t, hub.Replace(nil, "opaque-1"))
	_, slow, unsubSlow, err := hub.subscribeSnapshot(ctx, "ns-a", "", labels.Everything())
	require.NoError(t, err)
	defer unsubSlow()
	_, quick, unsubQuick, err := hub.subscribeSnapshot(ctx, "ns-b", "", labels.Everything())
	require.NoError(t, err)
	defer unsubQuick()

	for i := range watchHubSubscriberBuffer + 1 {
		require.NoError(t, hub.Add(hubWorkflow(types.UID(fmt.Sprintf("uid-%d", i)), "ns-a", "run", "opaque", nil)))
	}
	// The slow subscriber is detached once its buffer overflows and no further event reaches it.
	requireDetached(t, slow.ch)
	assert.Equal(t, 1, hub.subscriberCount())
	require.NoError(t, hub.Add(hubWorkflow("uid-more", "ns-a", "run", "opaque", nil)))
	requireNoEvent(t, slow.ch)
	require.NoError(t, hub.Add(hubWorkflow("uid-b", "ns-b", "run", "opaque", nil)))
	assert.Equal(t, watch.Added, nextEvent(t, quick.ch).Type)
}

// versionlessStore is a store that cannot report the versions of its rows, so a relist's
// difference for subscribers cannot be determined.
type versionlessStore struct {
	store.WorkflowStore
}

func TestWorkflowWatchHubRelistWithoutVersionsDetachesSubscribers(t *testing.T) {
	inner, err := store.NewSQLiteStore(instanceid.NewService("my-instanceid"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = inner.Close() })
	hub := newWorkflowWatchHub(logging.TestContext(t.Context()), &versionlessStore{inner}, inner, instanceid.NewService("my-instanceid"))
	require.NoError(t, hub.Replace(nil, "opaque-1"))
	_, sub, unsub, exact := hub.subscribeAt("opaque-1", "", "", labels.Everything())
	require.True(t, exact)
	defer unsub()
	// The first relist reconciled nothing: it had no subscribers to keep.
	require.NoError(t, hub.Replace([]any{hubWorkflow("uid-1", "ns-a", "run-1", "opaque-2", nil)}, "opaque-2"))
	requireDetached(t, sub.ch)
	assert.Equal(t, 0, hub.subscriberCount())
	// The store itself was replaced.
	list, err := hub.ListWorkflows(logging.TestContext(t.Context()), "", "", "", "", metav1.ListOptions{})
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	assert.Equal(t, "opaque-2", list.ResourceVersion)
}
