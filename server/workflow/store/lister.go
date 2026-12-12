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

// WorkflowPage is what one list request reads from the live workflows: the number that match its
// filters, the page of them its limit and continuation select, and the resourceVersion all of it
// was read at.
type WorkflowPage struct {
	Items           wfv1.Workflows
	Count           int64
	ResourceVersion string
}

// WorkflowPageLister is a WorkflowLister that reads a list request's count, page and version
// together, so that a watch started from that version receives every change made after the read,
// including when nothing matched.
type WorkflowPageLister interface {
	ListWorkflowPage(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (*WorkflowPage, error)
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
