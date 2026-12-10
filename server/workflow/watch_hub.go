package workflow

import (
	"sync"
	"sync/atomic"

	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/watch"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
)

const watchHubSubscriberBuffer = 128

// watchSubscriber receives filtered workflow watch events from the shared
// reflector hub. If a slow subscriber overflows its buffer, its channel is
// closed so its stream reconnects cleanly without blocking other viewers.
type watchSubscriber struct {
	namespace string
	name      string
	selector  labels.Selector
	ch        chan watch.Event
	closed    bool
}

func (sub *watchSubscriber) matches(wf *wfv1.Workflow) bool {
	if sub.namespace != "" && wf.Namespace != sub.namespace {
		return false
	}
	if sub.name != "" && wf.Name != sub.name {
		return false
	}
	if sub.selector != nil && !sub.selector.Empty() && !sub.selector.Matches(labels.Set(wf.Labels)) {
		return false
	}
	return true
}

// workflowWatchHub tees Add/Update/Delete events from argo-server's single
// cluster-wide wfReflector to all matching UI/API WatchWorkflows subscribers,
// eliminating 1:1 kube-apiserver watch fan-out per connected browser tab.
type workflowWatchHub struct {
	store.WorkflowStore

	synced atomic.Bool

	mu   sync.Mutex
	subs map[*watchSubscriber]struct{}
}

func newWorkflowWatchHub(inner store.WorkflowStore) *workflowWatchHub {
	return &workflowWatchHub{
		WorkflowStore: inner,
		subs:          make(map[*watchSubscriber]struct{}),
	}
}

func (h *workflowWatchHub) IsSynced() bool {
	return h.synced.Load()
}

func (h *workflowWatchHub) Subscribe(namespace, name string, selector labels.Selector) (*watchSubscriber, func()) {
	sub := &watchSubscriber{
		namespace: namespace,
		name:      name,
		selector:  selector,
		ch:        make(chan watch.Event, watchHubSubscriberBuffer),
	}
	h.mu.Lock()
	h.subs[sub] = struct{}{}
	h.mu.Unlock()

	unsub := func() {
		h.mu.Lock()
		if _, ok := h.subs[sub]; ok {
			delete(h.subs, sub)
			if !sub.closed {
				sub.closed = true
				close(sub.ch)
			}
		}
		h.mu.Unlock()
	}
	return sub, unsub
}

func (h *workflowWatchHub) broadcast(eventType watch.EventType, obj any) {
	wf, ok := obj.(*wfv1.Workflow)
	if !ok || wf == nil {
		return
	}
	ev := watch.Event{Type: eventType, Object: wf}
	h.mu.Lock()
	for sub := range h.subs {
		if !sub.matches(wf) {
			continue
		}
		select {
		case sub.ch <- ev:
		default:
			// Slow consumer: close so the client reconnects cleanly via ListWatch.
			delete(h.subs, sub)
			if !sub.closed {
				sub.closed = true
				close(sub.ch)
			}
		}
	}
	h.mu.Unlock()
}

func (h *workflowWatchHub) Add(obj any) error {
	if err := h.WorkflowStore.Add(obj); err != nil {
		return err
	}
	h.broadcast(watch.Added, obj)
	return nil
}

func (h *workflowWatchHub) Update(obj any) error {
	if err := h.WorkflowStore.Update(obj); err != nil {
		return err
	}
	h.broadcast(watch.Modified, obj)
	return nil
}

func (h *workflowWatchHub) Delete(obj any) error {
	if err := h.WorkflowStore.Delete(obj); err != nil {
		return err
	}
	h.broadcast(watch.Deleted, obj)
	return nil
}

func (h *workflowWatchHub) Replace(list []any, resourceVersion string) error {
	if err := h.WorkflowStore.Replace(list, resourceVersion); err != nil {
		return err
	}
	h.synced.Store(true)
	return nil
}
