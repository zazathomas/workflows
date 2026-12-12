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
	hub := newWorkflowWatchHub(logging.TestContext(t.Context()), inner, inner, inner, instanceid.NewService(instanceID))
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
		if !open {
			return
		}
		t.Fatalf("expected no hub event, got %s", ev.Type)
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

func (h *workflowWatchHub) version() string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.rv
}

func hubList(t *testing.T, hub *workflowWatchHub, namespace string, listOptions metav1.ListOptions) (*store.WorkflowPage, error) {
	t.Helper()
	return hub.ListWorkflowPage(logging.TestContext(t.Context()), namespace, "", "", "", listOptions)
}

func TestWorkflowWatchHubFanOut(t *testing.T) {
	hub, _ := newTestWatchHub(t, "my-instanceid")
	ctx := logging.TestContext(t.Context())

	// Nothing is served before the reflector's first relist.
	page, err := hubList(t, hub, "", metav1.ListOptions{})
	require.NoError(t, err)
	assert.Empty(t, page.ResourceVersion)
	_, _, exact := hub.subscribeAt("", "ns-a", "", labels.Everything())
	assert.False(t, exact)

	// An empty page still carries the version it was read at.
	require.NoError(t, hub.Replace(nil, "opaque-zz"))
	require.True(t, hub.IsSynced())
	page, err = hubList(t, hub, "", metav1.ListOptions{})
	require.NoError(t, err)
	assert.Empty(t, page.Items)
	assert.EqualValues(t, 0, page.Count)
	assert.Equal(t, "opaque-zz", page.ResourceVersion)

	sel, err := labels.Parse("team=core")
	require.NoError(t, err)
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
	assert.Equal(t, watch.Deleted, nextEvent(t, subFiltered.ch).Type)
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

	subscribed, unsubscribed, exact := hub.subscribeAt("opaque-aa", "ns-a", "", labels.Everything())
	require.True(t, exact)
	defer unsubscribed()
	require.NoError(t, hub.Delete(hubWorkflow("uid-1", "ns-a", "run-1", "opaque-bb", nil)))
	assert.Equal(t, watch.Deleted, nextEvent(t, subscribed.ch).Type)

	// A change without a version cannot place the changes after it: the hub drops its version
	// rather than leave one a client could hold while a change it has not seen is applied.
	require.NoError(t, hub.Add(hubWorkflow("uid-2", "ns-a", "run-2", "", nil)))
	list, err = hub.ListWorkflows(ctx, "ns-a", "", "", "", metav1.ListOptions{})
	require.NoError(t, err)
	assert.Empty(t, list.ResourceVersion)
	_, _, exact = hub.subscribeAt("opaque-bb", "ns-a", "", labels.Everything())
	assert.False(t, exact)

	// The next versioned change restores it.
	require.NoError(t, hub.Update(hubWorkflow("uid-2", "ns-a", "run-2", "opaque-cc", nil)))
	assert.Equal(t, "opaque-cc", hub.version())
}

// TestWorkflowWatchHubPageReadsEmptyMatchAtVersion covers the page a list request reads: the
// count, the page and the version come from one read, so a page found empty carries the version
// at which it was empty.
func TestWorkflowWatchHubPageReadsEmptyMatchAtVersion(t *testing.T) {
	hub, _ := newTestWatchHub(t, "my-instanceid")
	require.NoError(t, hub.Replace(nil, "opaque-1"))

	page, err := hubList(t, hub, "ns-a", metav1.ListOptions{LabelSelector: "team=core", Limit: 10})
	require.NoError(t, err)
	require.Empty(t, page.Items)
	assert.EqualValues(t, 0, page.Count)
	assert.Equal(t, "opaque-1", page.ResourceVersion)

	// A workflow that matches appears: the same read is no longer at that version, so a client
	// watching from the version of the empty page is streamed the change instead of attaching.
	require.NoError(t, hub.Add(hubWorkflow("uid-1", "ns-a", "run-1", "opaque-2", map[string]string{"team": "core"})))
	page, err = hubList(t, hub, "ns-a", metav1.ListOptions{LabelSelector: "team=core", Limit: 10})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.Equal(t, "opaque-2", page.ResourceVersion)
	_, _, exact := hub.subscribeAt("opaque-1", "ns-a", "", labels.Everything())
	assert.False(t, exact)

	// A page that starts beyond every match is not read, but the count it is based on is.
	beyond, err := hubList(t, hub, "ns-a", metav1.ListOptions{LabelSelector: "team=core", Limit: 10, Continue: "5"})
	require.NoError(t, err)
	assert.Empty(t, beyond.Items)
	assert.EqualValues(t, 1, beyond.Count)
	assert.Equal(t, "opaque-2", beyond.ResourceVersion)
}

func TestWorkflowWatchHubSnapshotMatchesFollowingEvents(t *testing.T) {
	hub, _ := newTestWatchHub(t, "my-instanceid")
	ctx := logging.TestContext(t.Context())
	managed := hubWorkflow("uid-1", "ns-a", "run-1", "opaque-1", map[string]string{"team": "core"})
	foreign := hubWorkflow("uid-9", "ns-a", "run-9", "opaque-9", nil)
	foreign.Labels[common.LabelKeyControllerInstanceID] = "other-instanceid"
	require.NoError(t, hub.Replace([]any{managed, foreign}, "opaque-1"))

	rows, sub, unsub, err := hub.subscribeSnapshot(ctx, "ns-a", "", labels.Everything())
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

	// The workflow changes; only the subscriber that watches its name is told.
	require.NoError(t, hub.Update(hubWorkflow("uid-1", "ns-a", "run-1", "opaque-2", map[string]string{"team": "core"})))
	assert.Equal(t, watch.Modified, nextEvent(t, namedSub.ch).Type)
	assert.Equal(t, watch.Modified, nextEvent(t, sub.ch).Type)

	require.NoError(t, hub.Add(hubWorkflow("uid-2", "ns-a", "run-2", "opaque-3", nil)))
	assert.Equal(t, watch.Added, nextEvent(t, sub.ch).Type)
	requireNoEvent(t, namedSub.ch)

	unsub()
	requireDetached(t, sub.ch)
	assert.Equal(t, 1, hub.subscriberCount())
}

// TestWorkflowWatchHubLabelTransitions covers a workflow that enters and leaves a subscriber's
// label selector between the hub's rows: the subscriber's set follows, and a workflow it is no
// longer allowed to match leaves with the object it last had, never with the object written.
func TestWorkflowWatchHubLabelTransitions(t *testing.T) {
	hub, _ := newTestWatchHub(t, "my-instanceid")
	sel, err := labels.Parse("team=core")
	require.NoError(t, err)
	require.NoError(t, hub.Replace([]any{hubWorkflow("uid-1", "ns-a", "run-1", "opaque-1", nil)}, "opaque-1"))
	core, unsubCore, exact := hub.subscribeAt("opaque-1", "ns-a", "", sel)
	require.True(t, exact)
	defer unsubCore()
	all, unsubAll, exact := hub.subscribeAt("opaque-1", "ns-a", "", labels.Everything())
	require.True(t, exact)
	defer unsubAll()
	requireNoEvent(t, core.ch)

	// Entry.
	entered := hubWorkflow("uid-1", "ns-a", "run-1", "opaque-2", map[string]string{"team": "core"})
	require.NoError(t, hub.Update(entered))
	assert.Equal(t, watch.Added, nextEvent(t, core.ch).Type)
	assert.Equal(t, watch.Modified, nextEvent(t, all.ch).Type)

	// Exit: the written object carries data the subscriber must no longer see.
	exited := hubWorkflow("uid-1", "ns-a", "run-1", "opaque-3", map[string]string{"team": "other"})
	exited.Annotations = map[string]string{"newly": "EXCLUDED-MARKER"}
	require.NoError(t, hub.Update(exited))
	event := nextEvent(t, core.ch)
	require.Equal(t, watch.Deleted, event.Type)
	visible := event.Object.(*wfv1.Workflow)
	assert.Equal(t, "opaque-3", visible.ResourceVersion, "the subscriber resumes after the change")
	assert.Equal(t, "core", visible.Labels["team"])
	assert.NotContains(t, visible.Annotations, "newly")
	assert.Equal(t, watch.Modified, nextEvent(t, all.ch).Type)

	// The workflow is deleted while it does not match: only the subscriber that still holds a
	// version of it needs to be told, and again with what it holds.
	lastState := hubWorkflow("uid-1", "ns-a", "run-1", "opaque-4", map[string]string{"team": "other"})
	require.NoError(t, hub.Delete(lastState))
	requireNoEvent(t, core.ch)
	event = nextEvent(t, all.ch)
	require.Equal(t, watch.Deleted, event.Type)
	assert.Same(t, lastState, event.Object, "the workflow's last state, as Kubernetes sends it")

	// Deletion of a workflow the store holds under a match that its last state no longer has.
	require.NoError(t, hub.Replace([]any{hubWorkflow("uid-2", "ns-a", "run-2", "opaque-5", map[string]string{"team": "core"})}, "opaque-5"))
	held, unsubHeld, exact := hub.subscribeAt("opaque-5", "ns-a", "", sel)
	require.True(t, exact)
	defer unsubHeld()
	require.NoError(t, hub.Delete(hubWorkflow("uid-2", "ns-a", "run-2", "opaque-6", nil)))
	event = nextEvent(t, held.ch)
	require.Equal(t, watch.Deleted, event.Type)
	visible = event.Object.(*wfv1.Workflow)
	assert.Equal(t, "opaque-6", visible.ResourceVersion)
	assert.Equal(t, "run-2", visible.Name)
}

// TestWorkflowWatchHubInstanceBoundary covers the controller instance ID, which is the hub's own
// match: a workflow that moves to another server's instance leaves every subscriber.
func TestWorkflowWatchHubInstanceBoundary(t *testing.T) {
	hub, _ := newTestWatchHub(t, "my-instanceid")
	ctx := logging.TestContext(t.Context())
	require.NoError(t, hub.Replace(nil, "opaque-1"))
	sub, unsub, exact := hub.subscribeAt("opaque-1", "", "", labels.Everything())
	require.True(t, exact)
	defer unsub()

	// Another instance's workflow never arrives.
	foreign := hubWorkflow("uid-9", "ns-a", "run-9", "opaque-2", nil)
	foreign.Labels[common.LabelKeyControllerInstanceID] = "other-instanceid"
	require.NoError(t, hub.Add(foreign))
	requireNoEvent(t, sub.ch)

	require.NoError(t, hub.Replace(nil, "opaque-3"))
	again, unsubAgain, exact := hub.subscribeAt("opaque-3", "", "", labels.Everything())
	require.True(t, exact)
	defer unsubAgain()
	require.NoError(t, hub.Add(hubWorkflow("uid-1", "ns-a", "run-1", "opaque-4", nil)))
	assert.Equal(t, watch.Added, nextEvent(t, again.ch).Type)

	// A workflow handed to another instance is removed with the object the subscriber held.
	moved := hubWorkflow("uid-1", "ns-a", "run-1", "opaque-5", nil)
	moved.Labels[common.LabelKeyControllerInstanceID] = "other-instanceid"
	require.NoError(t, hub.Update(moved))
	event := nextEvent(t, again.ch)
	require.Equal(t, watch.Deleted, event.Type)
	visible := event.Object.(*wfv1.Workflow)
	assert.Equal(t, "my-instanceid", visible.Labels[common.LabelKeyControllerInstanceID])
	assert.Equal(t, "opaque-5", visible.ResourceVersion)

	// A workflow without an instance label belongs to no server that has one.
	unlabelled := hubWorkflow("uid-2", "ns-a", "run-2", "opaque-6", nil)
	delete(unlabelled.Labels, common.LabelKeyControllerInstanceID)
	require.NoError(t, hub.Add(unlabelled))
	requireNoEvent(t, again.ch)

	// A server without an instance ID serves only workflows that carry no instance label.
	shared, _ := newTestWatchHub(t, "")
	require.NoError(t, shared.Replace(nil, "opaque-1"))
	rows, sharedSub, unsubShared, err := shared.subscribeSnapshot(ctx, "", "", labels.Everything())
	require.NoError(t, err)
	defer unsubShared()
	require.Empty(t, rows)
	require.NoError(t, shared.Add(hubWorkflow("uid-1", "ns-a", "run-1", "opaque-2", nil)))
	requireNoEvent(t, sharedSub.ch)
	require.NoError(t, shared.Add(unlabelled))
	assert.Equal(t, watch.Added, nextEvent(t, sharedSub.ch).Type)
}

// TestWorkflowWatchHubRelistEndsStreams covers a reflector relist. The hub has no history, so it
// cannot bring a subscriber across a relist that may have skipped changes: the stream ends and
// the client re-watches from the version it last saw. A relist at the hub's own version skipped
// nothing and leaves every subscriber attached.
func TestWorkflowWatchHubRelistEndsStreams(t *testing.T) {
	hub, _ := newTestWatchHub(t, "my-instanceid")
	ctx := logging.TestContext(t.Context())
	list := []any{hubWorkflow("uid-1", "ns-a", "run-1", "opaque-1", nil)}
	require.NoError(t, hub.Replace(list, "opaque-1"))
	rows, sub, unsub, err := hub.subscribeSnapshot(ctx, "ns-a", "", labels.Everything())
	require.NoError(t, err)
	defer unsub()
	require.Len(t, rows, 1)

	// A relist at the version the hub is at leaves the subscriber current.
	require.NoError(t, hub.Replace(list, "opaque-1"))
	requireNoEvent(t, sub.ch)
	assert.Equal(t, 1, hub.subscriberCount())

	// A relist at another version may have skipped changes that were never broadcast.
	relisted := []any{hubWorkflow("uid-2", "ns-a", "run-1", "opaque-2", nil)}
	require.NoError(t, hub.Replace(relisted, "opaque-2"))
	requireDetached(t, sub.ch)
	assert.Equal(t, 0, hub.subscriberCount())

	// The client re-watches from the version it last saw, which is not the hub's now; a client
	// that lists again is served from the relist's version.
	_, _, exact := hub.subscribeAt("opaque-1", "ns-a", "", labels.Everything())
	assert.False(t, exact)
	reconnected, unsubReconnected, exact := hub.subscribeAt("opaque-2", "ns-a", "", labels.Everything())
	require.True(t, exact)
	defer unsubReconnected()
	require.NoError(t, hub.Delete(hubWorkflow("uid-2", "ns-a", "run-1", "opaque-3", nil)))
	assert.Equal(t, watch.Deleted, nextEvent(t, reconnected.ch).Type)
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
		require.NoError(t, hub.Add(hubWorkflow(fmt.Sprintf("uid-%d", i), "ns-a", "run", "opaque", nil)))
	}
	// The slow subscriber is detached once its buffer overflows and no further event reaches it.
	requireDetached(t, slow.ch)
	assert.Equal(t, 1, hub.subscriberCount())
	require.NoError(t, hub.Add(hubWorkflow("uid-more", "ns-a", "run", "opaque", nil)))
	requireNoEvent(t, slow.ch)
	require.NoError(t, hub.Add(hubWorkflow("uid-b", "ns-b", "run", "opaque", nil)))
	assert.Equal(t, watch.Added, nextEvent(t, quick.ch).Type)
}
