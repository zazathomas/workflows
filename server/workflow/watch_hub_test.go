package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"

	workflowpkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/workflow"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
)

func TestWorkflowWatchHubFanOut(t *testing.T) {
	inner, err := store.NewSQLiteStore(instanceid.NewService(""))
	require.NoError(t, err)
	defer func() { _ = inner.Close() }()

	hub := newWorkflowWatchHub(inner)
	require.False(t, hub.IsSynced())
	require.NoError(t, hub.Replace(nil, "1"))
	require.True(t, hub.IsSynced())

	sel, err := labels.Parse("team=core")
	require.NoError(t, err)
	subAll, unsubAll := hub.Subscribe("ns-a", "", labels.Everything())
	defer unsubAll()
	subFiltered, unsubFiltered := hub.Subscribe("ns-a", "", sel)
	defer unsubFiltered()
	subOtherNS, unsubOtherNS := hub.Subscribe("ns-b", "", labels.Everything())
	defer unsubOtherNS()

	wf := &wfv1.Workflow{
		ObjectMeta: metav1.ObjectMeta{
			UID:       types.UID("uid-1"),
			Name:      "run-1",
			Namespace: "ns-a",
			Labels:    map[string]string{"team": "core"},
		},
	}
	require.NoError(t, hub.Add(wf))

	for _, ch := range []<-chan watch.Event{subAll.ch, subFiltered.ch} {
		select {
		case ev := <-ch:
			assert.Equal(t, watch.Added, ev.Type)
			assert.Equal(t, "run-1", ev.Object.(*wfv1.Workflow).Name)
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for watch event")
		}
	}
	select {
	case ev := <-subOtherNS.ch:
		t.Fatalf("unexpected event for other namespace: %+v", ev)
	default:
	}

	require.NoError(t, hub.Delete(wf))
	ev := <-subAll.ch
	assert.Equal(t, watch.Deleted, ev.Type)
}

func TestWatchWorkflowsHubEmitsInitialAddedForRV0(t *testing.T) {
	server, ctx := getWorkflowServer(t)
	s := server.(*workflowServer)

	inner, err := store.NewSQLiteStore(instanceid.NewService(""))
	require.NoError(t, err)
	defer func() { _ = inner.Close() }()
	hub := newWorkflowWatchHub(inner)
	require.NoError(t, hub.Replace(nil, "1"))
	s.watchHub = hub

	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	sent := make(chan *workflowpkg.WorkflowWatchEvent, 4)
	stream := &capturingWatchWorkflowServer{
		testServerStream: testServerStream{watchCtx},
		sent:             sent,
	}

	done := make(chan error, 1)
	go func() {
		done <- s.WatchWorkflows(&workflowpkg.WatchWorkflowsRequest{
			Namespace: "test",
			ListOptions: &metav1.ListOptions{
				FieldSelector:   "metadata.name=hello-world-9tql2-test",
				ResourceVersion: "0",
			},
		}, stream)
	}()

	select {
	case ev := <-sent:
		assert.Equal(t, string(watch.Added), ev.Type)
		assert.Equal(t, "hello-world-9tql2-test", ev.Object.Name)
	case <-time.After(2 * time.Second):
		t.Fatal("expected initial ADDED event for resourceVersion=0 watch")
	}

	updated := &wfv1.Workflow{
		ObjectMeta: metav1.ObjectMeta{
			UID:       types.UID("uid-updated"),
			Name:      "hello-world-9tql2-test",
			Namespace: "test",
			Labels:    map[string]string{common.LabelKeyControllerInstanceID: "my-instanceid"},
		},
		Status: wfv1.WorkflowStatus{Phase: wfv1.WorkflowSucceeded},
	}
	require.NoError(t, hub.Update(updated))

	select {
	case ev := <-sent:
		assert.Equal(t, string(watch.Modified), ev.Type)
		assert.Equal(t, wfv1.WorkflowSucceeded, ev.Object.Status.Phase)
	case <-time.After(2 * time.Second):
		t.Fatal("expected subsequent MODIFIED event from watch hub")
	}

	cancel()
	require.NoError(t, <-done)
}

type capturingWatchWorkflowServer struct {
	testServerStream
	sent chan *workflowpkg.WorkflowWatchEvent
}

func (c *capturingWatchWorkflowServer) Send(ev *workflowpkg.WorkflowWatchEvent) error {
	c.sent <- ev
	return nil
}
