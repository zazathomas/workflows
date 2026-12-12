package workflow

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
	argoutil "github.com/argoproj/argo-workflows/v4/util"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/util/logging"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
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

// eventFor returns the event a replacement produces for the subscriber, or false when it produces
// none: a workflow the subscriber was never shown stays unshown unless the replacement makes it
// match.
func (sub *watchSubscriber) eventFor(r replacement) (watch.Event, bool) {
	var (
		eventType watch.EventType
		wf        *wfv1.Workflow
	)
	switch {
	case r.after == nil:
		// The store no longer holds the workflow.
		if !sub.matches(r.before) {
			return watch.Event{}, false
		}
		eventType, wf = watch.Deleted, r.before
	case r.before == nil:
		if !sub.matches(r.after) {
			return watch.Event{}, false
		}
		eventType, wf = watch.Added, r.after
	default:
		was, is := sub.matches(r.before), sub.matches(r.after)
		switch {
		case was && is:
			eventType, wf = watch.Modified, r.after
		case was:
			// The workflow no longer matches the subscriber's selector: remove what it was shown.
			eventType, wf = watch.Deleted, r.after
		case is:
			eventType, wf = watch.Added, r.after
		default:
			return watch.Event{}, false
		}
	}
	return watch.Event{Type: eventType, Object: wf}, true
}

// replacement is one workflow as the store held it before a relist and as the store holds it
// afterwards. Either side is nil when the store does not hold the workflow on that side.
type replacement struct {
	before, after *wfv1.Workflow
}

// workflowWatchHub tees Add/Update/Delete events from argo-server's single
// cluster-wide wfReflector to all matching UI/API WatchWorkflows subscribers,
// eliminating 1:1 kube-apiserver watch fan-out per connected browser tab.
//
// The hub also serves the list snapshots those subscribers start from. It couples
// the store's rows with rv, the opaque Kubernetes resourceVersion of the newest
// change applied to them: a write advances rv under the same lock as the store
// write, and a list returns its rows and rv under that lock. A list is therefore
// labelled with exactly the version its rows reflect, never with reflector
// progress observed afterwards. Versions are only ever compared for equality.
type workflowWatchHub struct {
	store.WorkflowStore
	lister     store.WorkflowLister
	instanceID string
	logger     logging.Logger

	synced atomic.Bool

	mu   sync.RWMutex
	rv   string
	subs map[*watchSubscriber]struct{}
}

func newWorkflowWatchHub(ctx context.Context, inner store.WorkflowStore, lister store.WorkflowLister, instanceIDService instanceid.Service) *workflowWatchHub {
	return &workflowWatchHub{
		WorkflowStore: inner,
		lister:        lister,
		instanceID:    instanceIDService.InstanceID(),
		logger:        logging.RequireLoggerFromContext(ctx),
		subs:          make(map[*watchSubscriber]struct{}),
	}
}

func (h *workflowWatchHub) IsSynced() bool {
	return h.synced.Load()
}

// manages reports whether the workflow belongs to the Argo Server instance the hub reflects.
func (h *workflowWatchHub) manages(wf *wfv1.Workflow) bool {
	value, labelled := wf.Labels[common.LabelKeyControllerInstanceID]
	if h.instanceID == "" {
		return !labelled
	}
	return labelled && value == h.instanceID
}

// ListWorkflows returns the store's workflows with the version they were read
// at. Both are read under the lock that a store write advances the version
// under, so a client that watches from this version sees every change made
// after this list.
func (h *workflowWatchHub) ListWorkflows(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (*wfv1.WorkflowList, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	list, err := h.lister.ListWorkflows(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = &wfv1.WorkflowList{}
	}
	list.ResourceVersion = h.rv
	return list, nil
}

func (h *workflowWatchHub) CountWorkflows(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (int64, error) {
	return h.lister.CountWorkflows(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
}

// subscribeAt attaches a subscriber to the changes that follow version. It succeeds only while
// version is exactly the hub's current version, which guarantees that nothing changed since a list
// was read at that version. When the hub has moved on, ok is false: the hub does not replay the
// changes in between, so the caller must stream them from version itself.
func (h *workflowWatchHub) subscribeAt(version, namespace, name string, selector labels.Selector) (sub *watchSubscriber, unsubscribe func(), ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.synced.Load() || version == "" || version != h.rv {
		return nil, nil, false
	}
	sub, unsubscribe = h.attach(namespace, name, selector)
	return sub, unsubscribe, true
}

// subscribeSnapshot attaches a subscriber and returns the matching workflows it starts from. The
// rows are read and the subscriber attached under the same lock that a store write advances the
// version under, so the subscriber receives every change made after the rows it was given.
// A nil subscriber without an error means the hub is not synced yet.
func (h *workflowWatchHub) subscribeSnapshot(ctx context.Context, namespace, name string, selector labels.Selector) (initial wfv1.Workflows, sub *watchSubscriber, unsubscribe func(), err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.synced.Load() {
		return nil, nil, nil, nil
	}
	listOptions := metav1.ListOptions{LabelSelector: selector.String()}
	if name != "" {
		listOptions.FieldSelector = argoutil.GenerateFieldSelectorFromWorkflowName(name)
	}
	list, err := h.lister.ListWorkflows(ctx, namespace, "", "", "", listOptions)
	if err != nil {
		return nil, nil, nil, err
	}
	sub, unsubscribe = h.attach(namespace, name, selector)
	initial = make(wfv1.Workflows, 0, len(list.Items))
	for _, wf := range list.Items {
		if h.manages(&wf) && sub.matches(&wf) {
			initial = append(initial, wf)
		}
	}
	return initial, sub, unsubscribe, nil
}

// attach registers a subscriber; it is called with the write lock held.
func (h *workflowWatchHub) attach(namespace, name string, selector labels.Selector) (*watchSubscriber, func()) {
	sub := &watchSubscriber{
		namespace: namespace,
		name:      name,
		selector:  selector,
		ch:        make(chan watch.Event, watchHubSubscriberBuffer),
	}
	h.subs[sub] = struct{}{}
	return sub, h.unsubscribe(sub)
}

func (h *workflowWatchHub) unsubscribe(sub *watchSubscriber) func() {
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		// A detached subscriber's channel is already closed.
		if _, ok := h.subs[sub]; ok {
			delete(h.subs, sub)
			close(sub.ch)
		}
	}
}

// advance moves rv to the version of the change just written. A change without
// a version cannot position the changes after it, so the previous version is
// kept: a client that watches from it sees the change again rather than
// missing what follows.
func (h *workflowWatchHub) advance(version string) {
	if version != "" {
		h.rv = version
	}
}

// broadcast tees a store event to every subscriber it concerns; it is called with the write lock
// held.
func (h *workflowWatchHub) broadcast(eventType watch.EventType, wf *wfv1.Workflow) {
	if !h.manages(wf) {
		return
	}
	event := watch.Event{Type: eventType, Object: wf}
	for sub := range h.subs {
		if sub.matches(wf) {
			h.offer(sub, event)
		}
	}
}

// offer queues an event for a subscriber without blocking; it is called with the write lock held.
// A subscriber whose buffer is full has lost an unknown number of events: it is removed and its
// channel closed, which ends its stream so the client re-watches from the last version it saw.
func (h *workflowWatchHub) offer(sub *watchSubscriber, event watch.Event) {
	select {
	case sub.ch <- event:
	default:
		delete(h.subs, sub)
		close(sub.ch)
	}
}

// apply writes an object to the store and tees the event, both under the
// lock that couples the store with rv.
func (h *workflowWatchHub) apply(eventType watch.EventType, obj any, write func(any) error) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := write(obj); err != nil {
		return err
	}
	if wf, ok := obj.(*wfv1.Workflow); ok && wf != nil {
		h.advance(wf.ResourceVersion)
		h.broadcast(eventType, wf)
	}
	return nil
}

func (h *workflowWatchHub) Add(obj any) error {
	return h.apply(watch.Added, obj, h.WorkflowStore.Add)
}

func (h *workflowWatchHub) Update(obj any) error {
	return h.apply(watch.Modified, obj, h.WorkflowStore.Update)
}

func (h *workflowWatchHub) Delete(obj any) error {
	return h.apply(watch.Deleted, obj, h.WorkflowStore.Delete)
}

// relist is what a reflector relist changes for subscribers that hold the store's rows.
type relist struct {
	versions store.WorkflowVersions
	// before holds the resourceVersion of every workflow the store held before the relist.
	before map[types.UID]string
	// previous holds the stored workflows that the relist may remove or change.
	previous map[types.UID]*wfv1.Workflow
	// incoming holds the relisted workflows by UID.
	incoming map[types.UID]*wfv1.Workflow
}

// Replace installs the list the reflector relisted.
//
// Subscribers hold the store's rows as they stood at rv. A relist at another
// version may have skipped changes the reflector never broadcast, because the
// hub keeps no history to replay. Each subscriber is therefore brought from
// the rows it holds to the rows the store now holds. When that difference
// cannot be determined, every subscriber's stream ends instead, and each client
// re-watches from the last version it saw.
func (h *workflowWatchHub) Replace(list []any, resourceVersion string) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	var pending *relist
	if h.synced.Load() && len(h.subs) > 0 && resourceVersion != h.rv {
		var err error
		if pending, err = h.readRelist(list); err != nil {
			h.detachAll(err)
			pending = nil
		}
	}
	if err := h.WorkflowStore.Replace(list, resourceVersion); err != nil {
		return err
	}
	h.advance(resourceVersion)
	h.synced.Store(true)
	if pending == nil {
		return nil
	}
	replacements, err := h.replacements(pending)
	if err != nil {
		h.detachAll(err)
		return nil
	}
	for _, r := range replacements {
		for sub := range h.subs {
			if event, ok := sub.eventFor(r); ok {
				h.offer(sub, event)
			}
		}
	}
	return nil
}

// readRelist reads what the store holds that the relist may remove or change. It must run before
// the relist is installed. An error means the difference the relist makes cannot be known.
func (h *workflowWatchHub) readRelist(list []any) (*relist, error) {
	versions, ok := h.WorkflowStore.(store.WorkflowVersions)
	if !ok {
		return nil, fmt.Errorf("store %T does not report workflow versions", h.WorkflowStore)
	}
	ctx := h.logger.NewBackgroundContext()
	before, err := versions.WorkflowResourceVersions(ctx)
	if err != nil {
		return nil, err
	}
	pending := &relist{versions: versions, before: before, incoming: make(map[types.UID]*wfv1.Workflow, len(list))}
	for _, obj := range list {
		if wf, isWf := obj.(*wfv1.Workflow); isWf && wf != nil {
			pending.incoming[wf.UID] = wf
		}
	}
	// A stored workflow that the relist omits, or relists at another version, may differ afterwards.
	// The other stored workflows need not be decoded.
	mayDiffer := make([]types.UID, 0, len(before))
	for uid, rv := range before {
		if wf := pending.incoming[uid]; wf == nil || wf.ResourceVersion != rv {
			mayDiffer = append(mayDiffer, uid)
		}
	}
	previous, err := versions.WorkflowsByUID(ctx, mayDiffer)
	if err != nil {
		return nil, err
	}
	if len(previous) != len(mayDiffer) {
		return nil, fmt.Errorf("%d of %d stored workflows did not read back before the relist", len(mayDiffer)-len(previous), len(mayDiffer))
	}
	pending.previous = make(map[types.UID]*wfv1.Workflow, len(previous))
	for i := range previous {
		pending.previous[previous[i].UID] = &previous[i]
	}
	return pending, nil
}

// replacements reports how the rows the store holds now differ from those it held before the
// relist was installed. The store decides which relisted workflows it keeps, so both sides are
// read from it rather than assumed from the list.
func (h *workflowWatchHub) replacements(pending *relist) ([]replacement, error) {
	after, err := pending.versions.WorkflowResourceVersions(h.logger.NewBackgroundContext())
	if err != nil {
		return nil, err
	}
	var replacements []replacement
	for uid, rv := range pending.before {
		stored, held := after[uid]
		if held && stored == rv {
			continue
		}
		r := replacement{before: pending.previous[uid]}
		if held {
			r.after = pending.incoming[uid]
			if r.after == nil {
				return nil, fmt.Errorf("workflow %s is stored but was not relisted", uid)
			}
		}
		replacements = append(replacements, r)
	}
	for uid := range after {
		if _, held := pending.before[uid]; !held {
			replacements = append(replacements, replacement{after: pending.incoming[uid]})
		}
	}
	// A workflow recreated under the same name must leave a subscriber's set
	// before the new one enters it, so workflows the store held come first.
	held := func(r replacement) int {
		if r.before == nil {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(replacements, func(a, b replacement) int {
		return held(a) - held(b)
	})
	return replacements, nil
}

// detachAll ends every subscriber's stream; it is called with the write lock held.
func (h *workflowWatchHub) detachAll(reason error) {
	h.logger.WithError(reason).Warn(h.logger.NewBackgroundContext(), "Detaching workflow watch subscribers")
	for sub := range h.subs {
		delete(h.subs, sub)
		close(sub.ch)
	}
}
