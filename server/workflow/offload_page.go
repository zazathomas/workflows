package workflow

import (
	"context"
	"slices"

	"github.com/argoproj/argo-workflows/v4/persist/sqldb"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/util/logging"
)

// hydrateOffloadPage fills in the node status of the offloaded workflows of a list page from
// exactly the (uid, offload version) pairs the page references. Workflows that are not offloaded
// are not read, a page without offloaded workflows reads nothing, and a pair without a record
// keeps its workflow and its offload version so the caller can still tell that nodes are missing.
func (s *workflowServer) hydrateOffloadPage(ctx context.Context, wfs wfv1.Workflows) error {
	if !s.offloadNodeStatusRepo.IsEnabled() {
		return nil
	}
	// The page may span namespaces, but every read must be scoped to one, so group the pairs by the
	// namespace of the workflow that references them.
	required := make(map[string][]sqldb.UUIDVersion)
	for i := range wfs {
		wf := &wfs[i]
		if !wf.Status.IsOffloadNodeStatus() {
			continue
		}
		required[wf.Namespace] = append(required[wf.Namespace], sqldb.UUIDVersion{UID: string(wf.UID), Version: wf.GetOffloadNodeStatusVersion()})
	}
	if len(required) == 0 {
		return nil
	}
	namespaces := make([]string, 0, len(required))
	for namespace := range required {
		namespaces = append(namespaces, namespace)
	}
	slices.Sort(namespaces)

	reader, bulk := s.offloadNodeStatusRepo.(sqldb.OffloadNodeStatusBulkReader)
	logger := logging.RequireLoggerFromContext(ctx)
	// Keep each namespace's records apart: the same uid and version must never resolve to another
	// namespace's record.
	byNamespace := make(map[string]map[sqldb.UUIDVersion]wfv1.Nodes, len(namespaces))
	for _, namespace := range namespaces {
		var nodes map[sqldb.UUIDVersion]wfv1.Nodes
		var err error
		if bulk {
			nodes, err = reader.ListByUIDVersions(ctx, namespace, required[namespace])
		} else {
			// A repository that predates the bulk reader can still list the namespace, and the map is
			// then narrowed to the page's pairs below.
			nodes, err = s.offloadNodeStatusRepo.List(ctx, namespace)
		}
		if err != nil {
			return err
		}
		byNamespace[namespace] = nodes
	}

	for i := range wfs {
		wf := &wfs[i]
		if !wf.Status.IsOffloadNodeStatus() {
			continue
		}
		pair := sqldb.UUIDVersion{UID: string(wf.UID), Version: wf.GetOffloadNodeStatusVersion()}
		nodes, ok := byNamespace[wf.Namespace][pair]
		if !ok {
			// The record may have expired or been deleted. The page still holds the workflow, and its
			// offload version still names the node status that could not be read.
			logger.WithFields(logging.Fields{"namespace": wf.Namespace, "name": wf.Name, "uid": pair.UID, "version": pair.Version}).Warn(ctx, "Offloaded node status not found")
			wf.Status.Nodes = nil
			continue
		}
		wf.Status.Nodes = nodes
	}
	return nil
}
