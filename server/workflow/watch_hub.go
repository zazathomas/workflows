package workflow

import (
	"context"
	"sync"
	"sync/atomic"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	sutils "github.com/argoproj/argo-workflows/v4/server/utils"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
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

func (sub *watchSubscriber) matches(namespace, name string, lbls map[string]string) bool {
	if sub.namespace != "" && namespace != sub.namespace {
		return false
	}
	if sub.name != "" && name != sub.name {
		return false
	}
	return sub.selector == nil || sub.selector.Empty() || sub.selector.Matches(labels.Set(lbls))
}

// storeChange is one write to the store. before is the workflow as the store
// held it, written the object of the write: for a removal, its last state.
// version is the version of the change.
type storeChange struct {
	before  *wfv1.Workflow
	written *wfv1.Workflow
	version string
	removed bool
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
	versions   store.WorkflowReader
	instanceID string
	logger     logging.Logger

	synced atomic.Bool

	mu   sync.RWMutex
	rv   string
	subs map[*watchSubscriber]struct{}
}

func newWorkflowWatchHub(ctx context.Context, inner store.WorkflowStore, lister store.WorkflowLister, versions store.WorkflowReader, instanceIDService instanceid.Service) *workflowWatchHub {
	return &workflowWatchHub{
		WorkflowStore: inner,
		lister:        lister,
		versions:      versions,
		instanceID:    instanceIDService.InstanceID(),
		logger:        logging.RequireLoggerFromContext(ctx),
		subs:          make(map[*watchSubscriber]struct{}),
	}
}

func (h *workflowWatchHub) IsSynced() bool {
	return h.synced.Load()
}

// visible reports whether the subscriber currently holds the workflow: only
// workflows of this server's controller instance reach a subscriber.
func (h *workflowWatchHub) visible(sub *watchSubscriber, wf *wfv1.Workflow) bool {
	if wf == nil {
		return false
	}
	value, labelled := wf.Labels[common.LabelKeyControllerInstanceID]
	if h.instanceID == "" {
		if labelled {
			return false
		}
	} else if !labelled || value != h.instanceID {
		return false
	}
	return sub.matches(wf.Namespace, wf.Name, wf.Labels)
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

// ListWorkflowPage reads the count of matches, then the page the count and the
// request's continuation allow, in one read lock together with the version. The
// page is read even when nothing matches, so an empty page still carries the
// version at which it was found empty and a watch from it sees what appears next.
func (h *workflowWatchHub) ListWorkflowPage(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (*store.WorkflowPage, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.readWorkflowPage(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions, false)
}

// ListWorkflowProjectionPage reads the same count, version and page as ListWorkflowPage, but a
// page that lies entirely within the live workflows is read as a compact projection when the store
// can project it. A page that reaches the archive is read in full, because only the store keeps the
// scalar columns a projection needs.
func (h *workflowWatchHub) ListWorkflowProjectionPage(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (*store.WorkflowPage, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.readWorkflowPage(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions, true)
}

// ListWorkflowPageUncounted reads a page and the version it was read at without counting the live
// workflows that match. It reads one row beyond the page, so HasMore still tells a caller whether a
// continuation exists without a count.
func (h *workflowWatchHub) ListWorkflowPageUncounted(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (*store.WorkflowPage, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.readWorkflowPageUncounted(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions, false)
}

// ListWorkflowProjectionPageUncounted is ListWorkflowPageUncounted with the compact read for the
// live rows when the field mask supports it.
func (h *workflowWatchHub) ListWorkflowProjectionPageUncounted(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (*store.WorkflowPage, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.readWorkflowPageUncounted(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions, true)
}

// readWorkflowPage reads one page under the read lock that couples the store rows with rv. When
// project is set and the page ends inside the live rows, the rows are read from the store's compact
// projection; otherwise they are decoded in full.
func (h *workflowWatchHub) readWorkflowPage(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions, project bool) (*store.WorkflowPage, error) {
	page := &store.WorkflowPage{ResourceVersion: h.rv}
	count, err := h.lister.CountWorkflows(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
	if err != nil {
		return nil, err
	}
	page.Count = count
	options, err := sutils.BuildListOptions(listOptions, namespace, "", nameFilter, createdAfter, finishedBefore)
	if err != nil {
		return nil, err
	}
	// A page that starts beyond every match is left to the archive.
	if count > 0 && options.Limit != 0 && options.Offset >= int(count) {
		return page, nil
	}
	if project {
		// A page that ends inside the live rows contains no archived workflow, so the compact
		// read selects exactly the rows the full read would.
		if projector, ok := h.lister.(store.WorkflowProjector); ok && options.Limit > 0 && int64(options.Offset+options.Limit) <= count {
			items, err := projector.ListWorkflowProjections(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
			if err != nil {
				return nil, err
			}
			page.Items = items
			page.Projected = true
			return page, nil
		}
	}
	list, err := h.lister.ListWorkflows(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
	if err != nil {
		return nil, err
	}
	if list != nil {
		page.Items = list.Items
	}
	return page, nil
}

// readWorkflowPageUncounted reads one page under the read lock that couples the store rows with rv,
// asking for one row beyond it instead of counting the scope. A page whose live rows the compact
// read can serve carries projected live rows even when archived rows follow them; the archive has
// no compact read, so its rows are always full.
func (h *workflowWatchHub) readWorkflowPageUncounted(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions, project bool) (*store.WorkflowPage, error) {
	// One row beyond the page tells HasMore without counting, and nothing beyond an unbounded page
	// can follow it.
	paged := extendedListOptions(listOptions)
	page := &store.WorkflowPage{Count: store.NoWorkflowCount, ResourceVersion: h.rv}
	if project && paged.Limit > 0 {
		if projector, ok := h.lister.(store.WorkflowProjector); ok {
			items, err := projector.ListWorkflowProjections(ctx, namespace, nameFilter, createdAfter, finishedBefore, paged)
			if err != nil {
				return nil, err
			}
			page.Items, page.HasMore = pageItems(items, listOptions.Limit)
			page.Projected = true
			return page, nil
		}
	}
	list, err := h.lister.ListWorkflows(ctx, namespace, nameFilter, createdAfter, finishedBefore, paged)
	if err != nil {
		return nil, err
	}
	if list != nil {
		page.Items, page.HasMore = pageItems(list.Items, listOptions.Limit)
	}
	return page, nil
}

// pageItems trims the extra row an uncounted page read asked for and reports whether it held one.
func pageItems(items wfv1.Workflows, limit int64) (wfv1.Workflows, bool) {
	if limit > 0 && int64(len(items)) > limit {
		return items[:limit], true
	}
	return items, false
}

// extendedListOptions asks a page reader for one row beyond the page, so the reader can report
// whether one follows without counting the scope. An unbounded request stays unbounded.
func extendedListOptions(listOptions metav1.ListOptions) metav1.ListOptions {
	if listOptions.Limit > 0 {
		listOptions.Limit++
	}
	return listOptions
}

// subscribeAt attaches without reading rows. Empty and zero mean changes from now.
// A concrete version must still match the hub: it cannot replay missed changes.
func (h *workflowWatchHub) subscribeAt(version, namespace, name string, selector labels.Selector) (sub *watchSubscriber, unsubscribe func(), ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.synced.Load() || (version != "" && version != "0" && version != h.rv) {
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
		// The server passes a name only for a selector that is exactly this requirement.
		listOptions.FieldSelector = "metadata.name=" + name
	}
	list, err := h.lister.ListWorkflows(ctx, namespace, "", "", "", listOptions)
	if err != nil {
		return nil, nil, nil, err
	}
	sub, unsubscribe = h.attach(namespace, name, selector)
	if list == nil {
		return nil, sub, unsubscribe, nil
	}
	initial = make(wfv1.Workflows, 0, len(list.Items))
	for _, wf := range list.Items {
		// The store's selector and the subscriber's must agree on what is streamed.
		if h.visible(sub, &wf) {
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

// advance records the version of the change just written. A change without a
// version cannot place the changes after it, so it leaves the hub without one:
// a list read afterwards carries no version and is watched from the present,
// rather than being labelled with a version a client could hold while a change
// it has not seen is applied.
func (h *workflowWatchHub) advance(version string) {
	h.rv = version
}

// eventFor returns the event a store change produces for the subscriber, or
// false when it produces none. The subscriber is told how the change alters
// what it holds: a workflow it holds that no longer matches is removed with the
// object it holds, not with the object written, so the change never shows the
// subscriber what it is no longer allowed to match.
func (h *workflowWatchHub) eventFor(sub *watchSubscriber, change storeChange) (watch.Event, bool) {
	was, is := h.visible(sub, change.before), h.visible(sub, change.written)
	switch {
	case change.removed && is:
		// The workflow's last state, as Kubernetes sends it.
		return watch.Event{Type: watch.Deleted, Object: change.written}, true
	case was && !is:
		// Removed from the store, or from the subscriber's match: forget the version it holds, at the version of the change.
		last := change.before.DeepCopy()
		last.ResourceVersion = change.version
		return watch.Event{Type: watch.Deleted, Object: last}, true
	case !change.removed && was && is:
		return watch.Event{Type: watch.Modified, Object: change.written}, true
	case !change.removed && !was && is:
		return watch.Event{Type: watch.Added, Object: change.written}, true
	}
	return watch.Event{}, false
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

// announce tees a store change to every subscriber it alters the set of; it is called with the
// write lock held.
func (h *workflowWatchHub) announce(change storeChange) {
	for sub := range h.subs {
		if event, ok := h.eventFor(sub, change); ok {
			h.offer(sub, event)
		}
	}
}

// write applies one change to the store and tees it to the subscribers, both under the lock that
// couples the store with rv.
func (h *workflowWatchHub) write(obj any, removed bool, write func(any) error) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	change := storeChange{removed: removed}
	if wf, ok := obj.(*wfv1.Workflow); ok && wf != nil {
		change.written, change.version = wf, wf.ResourceVersion
	}
	if len(h.subs) > 0 && change.written != nil {
		// Telling a subscriber how the write changes what it holds needs what the store held before it.
		before, err := h.versions.WorkflowsByUID(h.logger.NewBackgroundContext(), []types.UID{change.written.UID})
		switch {
		case err != nil:
			// What the subscribers hold can no longer be told from the store: end their streams, so each client re-watches from the last version it saw.
			h.detachAll(err)
		case len(before) == 1:
			change.before = &before[0]
		}
	}
	if err := write(obj); err != nil {
		return err
	}
	h.advance(change.version)
	h.announce(change)
	return nil
}

func (h *workflowWatchHub) Add(obj any) error {
	return h.write(obj, false, h.WorkflowStore.Add)
}

func (h *workflowWatchHub) Update(obj any) error {
	return h.write(obj, false, h.WorkflowStore.Update)
}

func (h *workflowWatchHub) Delete(obj any) error {
	return h.write(obj, true, h.WorkflowStore.Delete)
}

// Replace installs the list the reflector relisted.
//
// Subscribers hold the store's rows as they stood at rv. A relist at that same version leaves them
// current. A relist at another version can have skipped changes the reflector never broadcast,
// and the hub keeps no history to replay them, nor can it invent events a subscriber could safely
// resume from: every stream then ends here, and each client re-watches from the last version it
// saw, which the server streams from Kubernetes.
func (h *workflowWatchHub) Replace(list []any, resourceVersion string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.WorkflowStore.Replace(list, resourceVersion); err != nil {
		return err
	}
	if h.synced.Load() && len(h.subs) > 0 && resourceVersion != h.rv {
		h.detachAll(nil)
	}
	h.advance(resourceVersion)
	h.synced.Store(true)
	return nil
}

// detachAll ends every subscriber's stream; it is called with the write lock held.
func (h *workflowWatchHub) detachAll(reason error) {
	logger := h.logger
	if reason != nil {
		logger = logger.WithError(reason)
	}
	logger.Info(h.logger.NewBackgroundContext(), "Detaching workflow watch subscribers")
	for sub := range h.subs {
		delete(h.subs, sub)
		close(sub.ch)
	}
}
