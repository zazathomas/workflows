package workflow

import (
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
