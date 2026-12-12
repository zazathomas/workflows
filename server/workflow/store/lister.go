package store

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/pkg/client/clientset/versioned"
)

type WorkflowLister interface {
	ListWorkflows(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (*wfv1.WorkflowList, error)
	CountWorkflows(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (int64, error)
}

// WorkflowReader reads stored workflows back by UID. argo-server's watch hub
// uses it to tell a subscriber how a store write changes what it already holds.
type WorkflowReader interface {
	// WorkflowsByUID returns the stored workflows with the given UIDs. A stored workflow whose JSON
	// does not decode is logged and left out rather than failing the read.
	WorkflowsByUID(ctx context.Context, uids []types.UID) (wfv1.Workflows, error)
}

// NoWorkflowCount is the Count of a page that was read without counting the live workflows that
// match it.
const NoWorkflowCount int64 = -1

// WorkflowPage is what one list request reads from the live workflows: the number that match its
// filters (or NoWorkflowCount when only the page was asked for), the page of them its limit and
// continuation select, and the resourceVersion all of it was read at.
type WorkflowPage struct {
	Items wfv1.Workflows
	Count int64
	// HasMore reports that a live workflow follows the page. A read that does not count the scope
	// learns it by reading one row beyond the page.
	HasMore         bool
	ResourceVersion string
	// Projected reports that Items are compact projections rather than decoded workflows: they hold
	// only the fields a supported list field mask selects, and their node status was never hydrated.
	Projected bool
}

// WorkflowPageLister is a WorkflowLister that reads a list request's count, page and version
// together, so that a watch started from that version receives every change made after the read,
// including when nothing matched.
type WorkflowPageLister interface {
	ListWorkflowPage(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (*WorkflowPage, error)
}

// WorkflowUncountedPageLister is a WorkflowPageLister that also reads a page without counting the
// whole scope. It reads one row beyond the requested limit, so a caller that only needs to know
// whether another page follows does not have to count the matching workflows.
type WorkflowUncountedPageLister interface {
	ListWorkflowPageUncounted(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (*WorkflowPage, error)
}

// WorkflowProjector reads compact projections of workflows: the scalar columns and labels a
// supported list field mask selects. It never reads or decodes the stored workflow JSON.
type WorkflowProjector interface {
	ListWorkflowProjections(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (wfv1.Workflows, error)
}

// WorkflowProjectionPageLister is a WorkflowPageLister that reads a page as a compact projection
// when its whole page lies within the live workflows. A page that reaches the archive is read in
// full, because the archive has no compact read.
type WorkflowProjectionPageLister interface {
	WorkflowPageLister
	ListWorkflowProjectionPage(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (*WorkflowPage, error)
}

// WorkflowUncountedProjectionPageLister is a WorkflowUncountedPageLister that reads the live rows
// of an uncounted page as a compact projection when the field mask supports it. The archive has no
// compact read, so a page that reaches the archive holds projected live rows and full archived ones.
type WorkflowUncountedProjectionPageLister interface {
	WorkflowUncountedPageLister
	ListWorkflowProjectionPageUncounted(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (*WorkflowPage, error)
}

type kubeLister struct {
	wfClient versioned.Interface
}

var _ WorkflowLister = &kubeLister{}

func NewKubeLister(wfClient versioned.Interface) WorkflowLister {
	return &kubeLister{wfClient: wfClient}
}

func (k *kubeLister) ListWorkflows(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (*wfv1.WorkflowList, error) {
	wfList, err := k.wfClient.ArgoprojV1alpha1().Workflows(namespace).List(ctx, listOptions)
	if err != nil {
		return nil, err
	}
	return wfList, nil
}

func (k *kubeLister) CountWorkflows(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (int64, error) {
	wfList, err := k.wfClient.ArgoprojV1alpha1().Workflows(namespace).List(ctx, listOptions)
	if err != nil {
		return 0, err
	}
	return int64(len(wfList.Items)), nil
}
