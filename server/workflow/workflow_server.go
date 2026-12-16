package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierr "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/tools/cache"

	"github.com/argoproj/argo-workflows/v4/errors"
	"github.com/argoproj/argo-workflows/v4/persist/sqldb"
	workflowpkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/workflow"
	"github.com/argoproj/argo-workflows/v4/pkg/apis/workflow"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/pkg/client/clientset/versioned"
	"github.com/argoproj/argo-workflows/v4/server/auth"
	servertypes "github.com/argoproj/argo-workflows/v4/server/types"
	sutils "github.com/argoproj/argo-workflows/v4/server/utils"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
	argoutil "github.com/argoproj/argo-workflows/v4/util"
	"github.com/argoproj/argo-workflows/v4/util/fields"
	informerutil "github.com/argoproj/argo-workflows/v4/util/informer"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/util/logging"
	"github.com/argoproj/argo-workflows/v4/util/logs"
	"github.com/argoproj/argo-workflows/v4/workflow/artifactrepositories"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
	"github.com/argoproj/argo-workflows/v4/workflow/creator"
	"github.com/argoproj/argo-workflows/v4/workflow/hydrator"
	"github.com/argoproj/argo-workflows/v4/workflow/util"
	"github.com/argoproj/argo-workflows/v4/workflow/validate"
)

const (
	latestAlias                  = "@latest"
	reSyncDuration               = 20 * time.Minute
	workflowTemplateResyncPeriod = 20 * time.Minute
)

// Server is the interface for the workflow server.
type Server interface {
	workflowpkg.WorkflowServiceServer
	Run(stopCh <-chan struct{})
}

type workflowServer struct {
	instanceIDService     instanceid.Service
	offloadNodeStatusRepo sqldb.OffloadNodeStatusRepo
	hydrator              hydrator.Interface
	wfArchive             sqldb.WorkflowArchive
	wfLister              store.WorkflowLister
	wfReflector           *cache.Reflector
	watchHub              *workflowWatchHub
	wftmplStore           servertypes.WorkflowTemplateStore
	cwftmplStore          servertypes.ClusterWorkflowTemplateStore
	wfDefaults            *wfv1.Workflow
	artifactRepositories  artifactrepositories.Interface
}

var _ Server = &workflowServer{}

// NewServer returns a new Server
func NewServer(ctx context.Context, instanceIDService instanceid.Service, offloadNodeStatusRepo sqldb.OffloadNodeStatusRepo, wfArchive sqldb.WorkflowArchive, wfClientSet versioned.Interface, wfLister store.WorkflowLister, wfStore store.WorkflowStore, wftmplStore servertypes.WorkflowTemplateStore, cwftmplStore servertypes.ClusterWorkflowTemplateStore, wfDefaults *wfv1.Workflow, namespace *string, artifactRepositories artifactrepositories.Interface) Server {
	ws := &workflowServer{
		instanceIDService:     instanceIDService,
		offloadNodeStatusRepo: offloadNodeStatusRepo,
		hydrator:              hydrator.New(offloadNodeStatusRepo),
		wfArchive:             wfArchive,
		wfLister:              wfLister,
		wftmplStore:           wftmplStore,
		cwftmplStore:          cwftmplStore,
		wfDefaults:            wfDefaults,
		artifactRepositories:  artifactRepositories,
	}
	if wfStore != nil && namespace != nil {
		lister, canList := wfStore.(store.WorkflowLister)
		reader, canRead := wfStore.(store.WorkflowReader)
		if canList && canRead {
			hub := newWorkflowWatchHub(ctx, wfStore, lister, reader, instanceIDService)
			lw := informerutil.WorkflowListWatch(wfClientSet.ArgoprojV1alpha1().Workflows(*namespace), instanceIDService, "api")
			wfReflector := cache.NewReflector(lw, &wfv1.Workflow{}, hub, reSyncDuration)
			ws.wfReflector = wfReflector
			ws.watchHub = hub
			// A list read through the hub carries the version the hub pairs with its rows.
			ws.wfLister = hub
		}
	}
	return ws
}

func (s *workflowServer) Run(stopCh <-chan struct{}) {
	if s.wfReflector != nil {
		s.wfReflector.Run(stopCh)
	}
}

func (s *workflowServer) CreateWorkflow(ctx context.Context, req *workflowpkg.WorkflowCreateRequest) (*wfv1.Workflow, error) {
	wfClient := auth.GetWfClient(ctx)

	if req.Workflow == nil {
		return nil, sutils.ToStatusError(fmt.Errorf("workflow body not specified"), codes.InvalidArgument)
	}

	if req.Workflow.Namespace == "" {
		req.Workflow.Namespace = req.Namespace
	}

	s.instanceIDService.Label(req.Workflow)
	creator.LabelCreator(ctx, req.Workflow)

	// Fork policy (docs/job-concurrency.md, docs/workflow-fork-hooks.md): the
	// author sets the Job controls on the manifest; the boundary validates the
	// parameter contract and injects the equivalent synchronization lock.
	if err := createWorkflowPolicy.prepareRun(req.Workflow, nil, nil); err != nil {
		return nil, sutils.ToStatusError(err, codes.InvalidArgument)
	}

	wftmplGetter := s.wftmplStore.Getter(ctx, req.Workflow.Namespace)
	cwftmplGetter := s.cwftmplStore.Getter(ctx)

	err := validate.Workflow(ctx, wftmplGetter, cwftmplGetter, req.Workflow, s.wfDefaults, validate.Opts{})
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.InvalidArgument)
	}

	// if we are doing a normal dryRun, just return the workflow un-altered
	if req.CreateOptions != nil && len(req.CreateOptions.DryRun) > 0 {
		return req.Workflow, nil
	}
	if req.ServerDryRun {
		workflow, dryRunErr := util.CreateServerDryRun(ctx, req.Workflow, wfClient)
		if dryRunErr != nil {
			return nil, sutils.ToStatusError(dryRunErr, codes.InvalidArgument)
		}
		return workflow, nil
	}

	// on-conflict (docs/job-concurrency.md): reject refuses the run while
	// another run of its Job is active; replace stops them once it exists.
	// Dry runs return above, so they never touch an existing run.
	if err := createWorkflowPolicy.rejectConflict(ctx, s, wfClient, req.Workflow); err != nil {
		return nil, err
	}

	wf, err := wfClient.ArgoprojV1alpha1().Workflows(req.Namespace).Create(ctx, req.Workflow, metav1.CreateOptions{})
	logger := logging.RequireLoggerFromContext(ctx)
	if err != nil {
		if apierr.IsServerTimeout(err) && req.Workflow.GenerateName != "" && req.Workflow.Name != "" {
			errWithHint := fmt.Errorf(`create request failed due to timeout, but it's possible that workflow "%s" already exists. Original error: %w`, req.Workflow.Name, err)
			logger.WithError(err).Error(ctx, errWithHint.Error())
			return nil, sutils.ToStatusError(errWithHint, codes.DeadlineExceeded)
		}
		logger.WithError(err).Error(ctx, "Create request failed")
		return nil, sutils.ToStatusError(err, codes.Internal)
	}
	createWorkflowPolicy.replaceConflict(ctx, s, wfClient, wf)

	return wf, nil
}

func (s *workflowServer) GetWorkflow(ctx context.Context, req *workflowpkg.WorkflowGetRequest) (*wfv1.Workflow, error) {
	wfGetOption := metav1.GetOptions{}
	if req.GetOptions != nil {
		wfGetOption = *req.GetOptions
	}
	wfClient := auth.GetWfClient(ctx)
	wf, err := s.getWorkflow(ctx, wfClient, req.Namespace, req.Name, req.Uid, wfGetOption)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}
	err = s.validateWorkflow(wf)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.InvalidArgument)
	}
	cleaner := fields.NewCleaner(req.Fields)
	if !cleaner.WillExclude("status.nodes") {
		if err := s.hydrator.Hydrate(ctx, wf); err != nil {
			return nil, sutils.ToStatusError(err, codes.Internal)
		}
	}
	newWf := &wfv1.Workflow{}
	if ok, err := cleaner.Clean(wf, &newWf); err != nil {
		// should this be InvalidArgument?
		return nil, sutils.ToStatusError(fmt.Errorf("unable to CleanFields in request: %w", err), codes.Internal)
	} else if ok {
		return newWf, nil
	}
	return wf, nil
}

func (s *workflowServer) ListWorkflows(ctx context.Context, req *workflowpkg.WorkflowListRequest) (*wfv1.WorkflowList, error) {
	listOption := metav1.ListOptions{}
	if req.ListOptions != nil {
		listOption = *req.ListOptions
	}
	s.instanceIDService.With(&listOption)

	options, err := sutils.BuildListOptions(listOption, req.Namespace, "", req.NameFilter, req.CreatedAfter, req.FinishedBefore)

	if err != nil {
		return nil, err
	}

	// verify if we have permission to list Workflows
	targetNamespace := options.Namespace
	if options.NamespaceFilter == "NotEquals" {
		targetNamespace = ""
	}
	allowed, err := auth.CanI(ctx, "list", workflow.WorkflowPlural, targetNamespace, "")
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}

	if !allowed {
		return nil, status.Error(codes.PermissionDenied, fmt.Sprintf("Permission denied, you are not allowed to list workflows in namespace \"%s\". Maybe you want to specify a namespace with query parameter `.namespace=%s`?", targetNamespace, targetNamespace))
	}

	project := compactListFieldsSupported(req.Fields)
	liveWfList, liveWfCount, liveHasMore, projected, err := s.listLiveWorkflows(ctx, options, req.Namespace, req.NameFilter, req.CreatedAfter, req.FinishedBefore, listOption, project, options.ShowRemainingItemCount)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}
	var wfs wfv1.Workflows
	// first fetch live workflows
	wfs = append(wfs, liveWfList.Items...)

	// The Runs page's explicit Live selector excludes every archive status.
	// Skip all archive operations, including totals and continuation probes. A
	// combined request must still report an archive error, never a partial total.
	archive := s.wfArchive
	for _, req := range options.LabelRequirements {
		if req.Key() == common.LabelKeyWorkflowArchivingStatus &&
			!req.Matches(labels.Set{req.Key(): "Archived"}) && !req.Matches(labels.Set{req.Key(): "Persisted"}) {
			archive = sqldb.NullWorkflowArchive
			break
		}
	}

	// A count of the archive is only needed for a requested total. Continuation is learned from the
	// pages themselves, one row at a time.
	var archivedCount int64
	if options.ShowRemainingItemCount {
		// The total must be exact: the archive's optimized deep-offset count is an estimate, so the
		// page's limit and offset are left out of the request.
		archivedCount, err = archive.CountWorkflows(ctx, options.WithOffset(0).WithLimit(0))
		if err != nil {
			return nil, sutils.ToStatusError(err, codes.Internal)
		}
	}

	// Then fetch archived workflows when the live page does not fill the request. An unbounded page
	// always reaches the archive; a page with a limit reaches it only when fewer live workflows than
	// it asked for remain.
	archivedHasMore := false
	fetchArchive := options.Limit == 0 || (liveWfCount < 0 && len(liveWfList.Items) < options.Limit) || (liveWfCount >= 0 && int64(options.Offset+options.Limit) > liveWfCount)
	if fetchArchive {
		if liveWfCount < 0 {
			// Translate the numeric offset into the archive. A page with rows ends at the last live
			// workflow, and a request at offset zero starts the archive at its first row, so neither
			// needs a count. An empty page at a later offset cannot tell how many live workflows it
			// skipped, so only that boundary is counted.
			if len(liveWfList.Items) > 0 || options.Offset == 0 {
				liveWfCount = int64(options.Offset + len(liveWfList.Items))
			} else {
				liveWfCount, err = s.wfLister.CountWorkflows(ctx, req.Namespace, req.NameFilter, req.CreatedAfter, req.FinishedBefore, listOption)
				if err != nil {
					return nil, sutils.ToStatusError(err, codes.Internal)
				}
			}
		}
		archivedOffset := options.Offset - int(liveWfCount)
		archivedLimit := options.Limit
		if archivedOffset < 0 {
			archivedOffset = 0
			archivedLimit = options.Limit - len(liveWfList.Items)
		}
		archiveOptions := options.WithOffset(archivedOffset).WithLimit(archivedLimit)
		var archivedWfList wfv1.Workflows
		if !options.ShowRemainingItemCount && archivedLimit > 0 {
			// Read one row beyond the page, as for the live rows: an exact total is not requested, so
			// the continuation is all this read has to learn. A zero or negative limit reads the whole
			// archive, after which nothing can follow.
			archivedWfList, err = archive.ListWorkflows(ctx, archiveOptions.WithLimit(archivedLimit+1))
			if err != nil {
				return nil, sutils.ToStatusError(err, codes.Internal)
			}
			archivedWfList, archivedHasMore = pageItems(archivedWfList, int64(archivedLimit))
		} else {
			archivedWfList, err = archive.ListWorkflows(ctx, archiveOptions)
			if err != nil {
				return nil, sutils.ToStatusError(err, codes.Internal)
			}
		}
		wfs = append(wfs, archivedWfList...)
	}
	// The version is the one the live rows, their page and this read were paired at, so a watch
	// started from it neither misses nor repeats a change: a page found empty, or read past every
	// live workflow, still carries the version at which that was so.
	meta := metav1.ListMeta{ResourceVersion: liveWfList.ResourceVersion}
	var remainCount int64
	if options.ShowRemainingItemCount {
		// Calculate exact remaining count when requested
		totalCount := liveWfCount + archivedCount
		remainCount = max(totalCount-int64(options.Offset)-int64(len(wfs)), 0)
		meta.RemainingItemCount = &remainCount
	} else if options.Limit > 0 {
		if !liveHasMore && !fetchArchive && len(wfs) == options.Limit {
			// The live rows filled the page and ended at its last one, so the archive was not read:
			// whether another page follows is the only thing a continuation still needs. Probe the
			// archive for its first row instead of counting either source.
			archivedHasMore, err = archive.HasMoreWorkflows(ctx, options.WithOffset(0).WithLimit(0))
			if err != nil {
				return nil, sutils.ToStatusError(err, codes.Internal)
			}
		}
		if liveHasMore || archivedHasMore {
			remainCount = 1
		}
	}

	if remainCount > 0 {
		meta.Continue = fmt.Sprintf("%v", options.Offset+len(wfs))
	}

	cleaner := fields.NewCleaner(req.Fields)
	// A projected page's live rows hold only the fields its mask selects, so they carry no node
	// status to hydrate; the mask is also why they were read compactly.
	if !projected && !cleaner.WillExclude("items.status.nodes") {
		if err := s.hydrateOffloadPage(ctx, wfs); err != nil {
			return nil, sutils.ToStatusError(err, codes.Internal)
		}
	}

	// we make no promises about the overall list sorting, we just sort each page
	sort.Sort(wfs)

	res := &wfv1.WorkflowList{ListMeta: meta, Items: wfs}
	newRes := &wfv1.WorkflowList{}
	if ok, err := cleaner.Clean(res, &newRes); err != nil {
		return nil, sutils.ToStatusError(fmt.Errorf("unable to CleanFields in request: %w", err), codes.Internal)
	} else if ok {
		return newRes, nil
	}
	return res, nil
}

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

// listLiveWorkflows reads the page of live workflows a list request selects, together with the
// resourceVersion it was read at where the lister can couple them. When withCount is set it also
// reads the number of live workflows that match; otherwise it reads one row beyond the page and
// reports through hasMore whether a further live workflow follows, without counting the scope.
// When project is set and the lister can serve a compact page, the page's live rows are read from
// the store's scalar columns and labels instead of decoded workflow JSON, and projected reports
// that they were.
func (s *workflowServer) listLiveWorkflows(ctx context.Context, options sutils.ListOptions, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions, project, withCount bool) (*wfv1.WorkflowList, int64, bool, bool, error) {
	if withCount {
		if project {
			if pages, ok := s.wfLister.(store.WorkflowProjectionPageLister); ok {
				page, err := pages.ListWorkflowProjectionPage(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
				if err != nil {
					return nil, 0, false, false, err
				}
				recordProjectionPage(page)
				return pageWorkflowList(page), page.Count, false, page.Projected, nil
			}
		}
		if pages, ok := s.wfLister.(store.WorkflowPageLister); ok {
			page, err := pages.ListWorkflowPage(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
			if err != nil {
				return nil, 0, false, false, err
			}
			return pageWorkflowList(page), page.Count, false, false, nil
		}
		liveWfCount, err := s.wfLister.CountWorkflows(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
		if err != nil {
			return nil, 0, false, false, err
		}
		liveWfList := &wfv1.WorkflowList{}
		if liveWfCount > 0 && (options.Limit == 0 || options.Offset < int(liveWfCount)) {
			if liveWfList, err = s.wfLister.ListWorkflows(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions); err != nil {
				return nil, 0, false, false, err
			}
		}
		return liveWfList, liveWfCount, false, false, nil
	}

	if project {
		if pages, ok := s.wfLister.(store.WorkflowUncountedProjectionPageLister); ok {
			page, err := pages.ListWorkflowProjectionPageUncounted(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
			if err != nil {
				return nil, 0, false, false, err
			}
			recordProjectionPage(page)
			return pageWorkflowList(page), store.NoWorkflowCount, page.HasMore, page.Projected, nil
		}
	}
	if pages, ok := s.wfLister.(store.WorkflowUncountedPageLister); ok {
		page, err := pages.ListWorkflowPageUncounted(ctx, namespace, nameFilter, createdAfter, finishedBefore, listOptions)
		if err != nil {
			return nil, 0, false, false, err
		}
		return pageWorkflowList(page), store.NoWorkflowCount, page.HasMore, false, nil
	}
	// A lister without an uncounted page read is still asked for one row beyond the page, so its
	// caller learns the continuation without a count.
	liveWfList, err := s.wfLister.ListWorkflows(ctx, namespace, nameFilter, createdAfter, finishedBefore, extendedListOptions(listOptions))
	if err != nil {
		return nil, 0, false, false, err
	}
	if liveWfList == nil {
		liveWfList = &wfv1.WorkflowList{}
	}
	items, liveHasMore := pageItems(liveWfList.Items, int64(options.Limit))
	liveWfList.Items = items
	return liveWfList, store.NoWorkflowCount, liveHasMore, false, nil
}

// pageWorkflowList wraps a page read together with a version as the list its caller returns.
func pageWorkflowList(page *store.WorkflowPage) *wfv1.WorkflowList {
	return &wfv1.WorkflowList{ListMeta: metav1.ListMeta{ResourceVersion: page.ResourceVersion}, Items: page.Items}
}

// recordProjectionPage counts a page requested with a compact-projection field mask by whether its
// live rows were actually projected or read in full.
func recordProjectionPage(page *store.WorkflowPage) {
	result := projectionResultFull
	if page.Projected {
		result = projectionResultProjected
	}
	listProjectionPages.WithLabelValues(result).Inc()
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

func (s *workflowServer) WatchWorkflows(req *workflowpkg.WatchWorkflowsRequest, ws workflowpkg.WorkflowService_WatchWorkflowsServer) error {
	ctx := ws.Context()
	wfClient := auth.GetWfClient(ctx)
	logger := logging.RequireLoggerFromContext(ctx)
	opts := &metav1.ListOptions{}
	if req.ListOptions != nil {
		opts = req.ListOptions
	}
	// As at Kubernetes, a watch with no version, or with "0", opens with one ADDED event per
	// existing matching workflow unless the caller sets sendInitialEvents to false. Any other
	// version streams only the changes that follow it.
	snapshot := (opts.ResourceVersion == "" || opts.ResourceVersion == "0") && opts.SendInitialEvents == nil
	// A stream of initial events that a bookmark closes cannot come from the shared hub, which
	// emits no bookmark.
	bookmarkClosed := opts.SendInitialEvents != nil && *opts.SendInitialEvents
	// One workflow name is the only field selector the shared hub evaluates, and only when it is
	// the whole selector. A selector with more requirements keeps them all and goes to Kubernetes.
	var (
		wfName     string
		archivedWf *wfv1.Workflow
	)
	if name := argoutil.RecoverWorkflowNameFromSelectorStringIfAny(opts.FieldSelector); name != "" && opts.FieldSelector == "metadata.name="+name {
		wfName = name
	}
	if wfName == latestAlias || (wfName != "" && snapshot) {
		// If we are using an alias (such as `@latest`) we need to dereference it. s.lookupWorkflow
		// does that for us.
		//
		// A watch for one workflow that starts from the present fails now, rather than waiting,
		// when the workflow is neither in the cluster nor in the archive. A watch from a version
		// does not look the workflow up: the workflow may have been deleted since that version,
		// and the watch must then deliver its DELETED event.
		wf, live, err := s.lookupWorkflow(ctx, wfClient, req.Namespace, wfName, "", metav1.GetOptions{})
		if err != nil {
			return sutils.ToStatusError(err, codes.Internal)
		}
		if wfName == latestAlias {
			// The alias resolved to a workflow the cluster returned: watch that one by name.
			opts.FieldSelector = argoutil.GenerateFieldSelectorFromWorkflowName(wf.Name)
		}
		wfName = wf.Name
		if !live {
			// The cluster did not return the workflow; only the archive holds it.
			archivedWf = wf
		}
	}
	s.instanceIDService.With(opts)
	selector, selErr := labels.Parse(opts.LabelSelector)

	var (
		resultCh <-chan watch.Event
		stopFn   func()
		fromHub  bool
		initial  wfv1.Workflows
	)
	// The shared hub serves a watch only when it can guarantee the caller every change after the
	// version the caller holds: the hub is still at exactly that version, or the caller starts from
	// the present. Otherwise the watch goes to Kubernetes from the version supplied, with the
	// caller's own client: the hub keeps no history to replay the changes it has already applied.
	if s.watchHub != nil && s.watchHub.IsSynced() && selErr == nil && !bookmarkClosed && (opts.FieldSelector == "" || wfName != "") {
		allowed, authErr := auth.CanI(ctx, "watch", workflow.WorkflowPlural, req.Namespace, wfName)
		if authErr != nil {
			return sutils.ToStatusError(authErr, codes.Internal)
		}
		if !allowed {
			return status.Error(codes.PermissionDenied, fmt.Sprintf("Permission denied, you are not allowed to watch workflows in namespace %q", req.Namespace))
		}
		if snapshot {
			rows, sub, unsub, snapErr := s.watchHub.subscribeSnapshot(ctx, req.Namespace, wfName, selector)
			if snapErr != nil {
				logger.WithError(snapErr).Warn(ctx, "Falling back to a Kubernetes watch: the workflow cache could not be read")
			} else if sub != nil {
				initial = rows
				resultCh, stopFn, fromHub = sub.ch, unsub, true
			}
		} else if sub, unsub, exact := s.watchHub.subscribeAt(opts.ResourceVersion, req.Namespace, wfName, selector); exact {
			resultCh, stopFn, fromHub = sub.ch, unsub, true
		}
	}
	if !fromHub {
		wfIf := wfClient.ArgoprojV1alpha1().Workflows(req.Namespace)
		w, err := wfIf.Watch(ctx, *opts)
		if err != nil {
			return sutils.ToStatusError(err, codes.Internal)
		}
		resultCh = w.ResultChan()
		stopFn = w.Stop
	}
	defer stopFn()
	cleaner := fields.NewCleaner(req.Fields).WithoutPrefix("result.object.")

	clean := func(x *wfv1.Workflow) (*wfv1.Workflow, error) {
		y := &wfv1.Workflow{}
		if clean, cleanErr := cleaner.Clean(x, y); cleanErr != nil {
			return nil, sutils.ToStatusError(cleanErr, codes.Internal)
		} else if clean {
			return y, nil
		}
		return x, nil
	}
	logger.Debug(ctx, "Piping events to channel")
	defer logger.Debug(ctx, "Result channel done")

	// Eagerly send the headers so that we can begin our keepalive loop if no results are received
	// immediately.  Without this, we cannot detect a streaming response, and we can't write to the
	// response since a subsequent write by the stream causes an error.
	if err := ws.SendHeader(metadata.MD{}); err != nil {
		return err
	}

	sendEvent := func(eventType watch.EventType, wf *wfv1.Workflow) error {
		if !cleaner.WillExclude("status.nodes") {
			if fromHub {
				// Never mutate a shared workflow instance broadcast by the reflector hub.
				wf = wf.DeepCopy()
			}
			if err := s.hydrator.Hydrate(ctx, wf); err != nil {
				return sutils.ToStatusError(err, codes.Internal)
			}
		}
		newWf, err := clean(wf)
		if err != nil {
			return sutils.ToStatusError(fmt.Errorf("unable to CleanFields in request: %w", err), codes.Internal)
		}
		logger.WithFields(logging.Fields{"workflow": wf.Name, "type": eventType, "phase": wf.Status.Phase}).Debug(ctx, "Sending workflow event")
		if err := ws.Send(&workflowpkg.WorkflowWatchEvent{Type: string(eventType), Object: newWf}); err != nil {
			return sutils.ToStatusError(err, codes.Internal)
		}
		return nil
	}

	if snapshot {
		// Neither backend streams archived workflows. Emit the matching record once,
		// after opening the stream so we cannot miss a same-name recreation.
		if len(initial) == 0 && archivedWf != nil && selErr == nil && selector.Matches(labels.Set(archivedWf.Labels)) {
			initial = wfv1.Workflows{*archivedWf}
		}
		for _, wf := range initial {
			if err := sendEvent(watch.Added, &wf); err != nil {
				return err
			}
		}
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case event, open := <-resultCh:
			if !open {
				return sutils.ToStatusError(io.EOF, codes.ResourceExhausted)
			}
			logger.Debug(ctx, "Received workflow event")
			wf, ok := event.Object.(*wfv1.Workflow)
			if !ok {
				// object is probably metav1.Status, `FromObject` can deal with anything
				return sutils.ToStatusError(apierr.FromObject(event.Object), codes.Internal)
			}
			if err := sendEvent(event.Type, wf); err != nil {
				return err
			}
		}
	}
}

func (s *workflowServer) WatchEvents(req *workflowpkg.WatchEventsRequest, ws workflowpkg.WorkflowService_WatchEventsServer) error {
	ctx := ws.Context()
	kubeClient := auth.GetKubeClient(ctx)
	opts := &metav1.ListOptions{}
	if req.ListOptions != nil {
		opts = req.ListOptions
	}
	s.instanceIDService.With(opts)
	eventInterface := kubeClient.CoreV1().Events(req.Namespace)
	watch, err := eventInterface.Watch(ctx, *opts)
	if err != nil {
		return sutils.ToStatusError(err, codes.Internal)
	}
	defer watch.Stop()

	logger := logging.RequireLoggerFromContext(ctx)
	logger.Debug(ctx, "Piping events to channel")
	defer logger.Debug(ctx, "Result channel done")

	err = ws.SendHeader(metadata.MD{})

	if err != nil {
		return sutils.ToStatusError(err, codes.Internal)
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case event, open := <-watch.ResultChan():
			if !open {
				return sutils.ToStatusError(io.EOF, codes.ResourceExhausted)
			}
			logger.Debug(ctx, "Received event")
			e, ok := event.Object.(*corev1.Event)
			if !ok {
				// object is probably metav1.Status, `FromObject` can deal with anything
				return sutils.ToStatusError(apierr.FromObject(event.Object), codes.Internal)
			}
			logger.Debug(ctx, "Sending event")
			err = ws.Send(e)
			if err != nil {
				return sutils.ToStatusError(err, codes.Internal)
			}
		}
	}
}

func (s *workflowServer) DeleteWorkflow(ctx context.Context, req *workflowpkg.WorkflowDeleteRequest) (*workflowpkg.WorkflowDeleteResponse, error) {
	wfClient := auth.GetWfClient(ctx)
	wf, err := s.getWorkflow(ctx, wfClient, req.Namespace, req.Name, "", metav1.GetOptions{})
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}
	err = s.validateWorkflow(wf)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.InvalidArgument)
	}
	if req.Force {
		_, patchErr := auth.GetWfClient(ctx).ArgoprojV1alpha1().Workflows(wf.Namespace).Patch(ctx, wf.Name, types.MergePatchType, []byte("{\"metadata\":{\"finalizers\":null}}"), metav1.PatchOptions{})
		if patchErr != nil {
			return nil, sutils.ToStatusError(patchErr, codes.Internal)
		}
	}
	err = auth.GetWfClient(ctx).ArgoprojV1alpha1().Workflows(wf.Namespace).Delete(ctx, wf.Name, metav1.DeleteOptions{PropagationPolicy: argoutil.GetDeletePropagation()})
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}
	return &workflowpkg.WorkflowDeleteResponse{}, nil
}

func errorFromChannel(errCh <-chan error) error {
	select {
	case err := <-errCh:
		return err
	default:
	}
	return nil
}

func (s *workflowServer) RetryWorkflow(ctx context.Context, req *workflowpkg.WorkflowRetryRequest) (*wfv1.Workflow, error) {
	logger := logging.RequireLoggerFromContext(ctx)
	wfClient := auth.GetWfClient(ctx)
	kubeClient := auth.GetKubeClient(ctx)

	wf, err := s.getWorkflow(ctx, wfClient, req.Namespace, req.Name, "", metav1.GetOptions{})
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}

	err = s.validateWorkflow(wf)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.InvalidArgument)
	}

	err = s.hydrator.Hydrate(ctx, wf)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}

	wf, podsToDelete, err := util.FormulateRetryWorkflow(ctx, wf, req.RestartSuccessful, req.NodeFieldSelector, req.Parameters)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}

	// on-conflict=reject (docs/job-concurrency.md): a retry re-activates the
	// run in place, so it is refused while another run of its Job is active.
	// The check runs before any pod is deleted, so a refusal changes nothing.
	if err := retryWorkflowPolicy.rejectConflict(ctx, s, wfClient, wf); err != nil {
		return nil, err
	}

	errCh := make(chan error, len(podsToDelete))
	var wg sync.WaitGroup
	for _, podName := range podsToDelete {
		logger.WithFields(logging.Fields{"podDeleted": podName}).Info(ctx, "Deleting pod")
		wg.Go(func() {
			deleteErr := kubeClient.CoreV1().Pods(wf.Namespace).Delete(ctx, podName, metav1.DeleteOptions{})
			if deleteErr != nil && !apierr.IsNotFound(deleteErr) {
				errCh <- deleteErr
				return
			}
		})
	}
	wg.Wait()

	err = errorFromChannel(errCh)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}

	err = s.hydrator.Dehydrate(ctx, wf)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}

	creator.LabelActor(ctx, wf, creator.ActionRetry)

	wf, err = wfClient.ArgoprojV1alpha1().Workflows(req.Namespace).Update(ctx, wf, metav1.UpdateOptions{})
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}
	// on-conflict=replace: now that the retry has taken effect, stop the
	// other active runs of the Job.
	retryWorkflowPolicy.replaceConflict(ctx, s, wfClient, wf)

	return wf, nil
}

func (s *workflowServer) ResubmitWorkflow(ctx context.Context, req *workflowpkg.WorkflowResubmitRequest) (*wfv1.Workflow, error) {
	wfClient := auth.GetWfClient(ctx)
	wf, err := s.getWorkflow(ctx, wfClient, req.Namespace, req.Name, "", metav1.GetOptions{})
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}

	err = s.validateWorkflow(wf)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.InvalidArgument)
	}

	newWF, err := util.FormulateResubmitWorkflow(ctx, wf, req.Memoized, req.Parameters)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}
	creator.LabelCreator(ctx, newWF)

	// The resubmitted run carries the Job controls of the original (see
	// util.FormulateResubmitWorkflow); validate them and make sure the lock
	// is in place, exactly as a submission does. Resubmit was validated when
	// the original run was created, so it applies no parameter contract.
	if err := resubmitWorkflowPolicy.prepareRun(newWF, nil, nil); err != nil {
		return nil, sutils.ToStatusError(err, codes.InvalidArgument)
	}
	// on-conflict (docs/job-concurrency.md): reject refuses the resubmit
	// while another run of the Job is active, before anything is created;
	// replace stops the previous runs once the new one exists. The formulated
	// run has no namespace until it is created, so set it first.
	newWF.Namespace = req.Namespace
	if err := resubmitWorkflowPolicy.rejectConflict(ctx, s, wfClient, newWF); err != nil {
		return nil, err
	}

	created, err := util.SubmitWorkflow(ctx, wfClient.ArgoprojV1alpha1().Workflows(req.Namespace), wfClient, req.Namespace, newWF, s.wfDefaults, &wfv1.SubmitOpts{})
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}
	resubmitWorkflowPolicy.replaceConflict(ctx, s, wfClient, created)
	return created, nil
}

func (s *workflowServer) ResumeWorkflow(ctx context.Context, req *workflowpkg.WorkflowResumeRequest) (*wfv1.Workflow, error) {
	wfClient := auth.GetWfClient(ctx)
	wf, err := s.getWorkflow(ctx, wfClient, req.Namespace, req.Name, "", metav1.GetOptions{})
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}

	err = s.validateWorkflow(wf)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.InvalidArgument)
	}

	err = util.ResumeWorkflow(ctx, wfClient.ArgoprojV1alpha1().Workflows(req.Namespace), s.hydrator, wf.Name, req.NodeFieldSelector)
	if err != nil {
		logger := logging.RequireLoggerFromContext(ctx)
		logger.WithFields(logging.Fields{"name": wf.Name}).WithError(err).Warn(ctx, "Failed to resume")
		return nil, sutils.ToStatusError(err, codes.Internal)
	}

	wf, err = wfClient.ArgoprojV1alpha1().Workflows(req.Namespace).Get(ctx, wf.Name, metav1.GetOptions{})
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}

	return wf, nil
}

func (s *workflowServer) SuspendWorkflow(ctx context.Context, req *workflowpkg.WorkflowSuspendRequest) (*wfv1.Workflow, error) {
	wfClient := auth.GetWfClient(ctx)

	wf, err := s.getWorkflow(ctx, wfClient, req.Namespace, req.Name, "", metav1.GetOptions{})
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}

	err = s.validateWorkflow(wf)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.InvalidArgument)
	}

	err = util.SuspendWorkflow(ctx, wfClient.ArgoprojV1alpha1().Workflows(wf.Namespace), wf.Name)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}

	wf, err = wfClient.ArgoprojV1alpha1().Workflows(req.Namespace).Get(ctx, wf.Name, metav1.GetOptions{})
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}

	return wf, nil
}

func (s *workflowServer) TerminateWorkflow(ctx context.Context, req *workflowpkg.WorkflowTerminateRequest) (*wfv1.Workflow, error) {
	wfClient := auth.GetWfClient(ctx)

	wf, err := s.getWorkflow(ctx, wfClient, req.Namespace, req.Name, "", metav1.GetOptions{})
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}

	err = s.validateWorkflow(wf)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.InvalidArgument)
	}

	err = util.TerminateWorkflow(ctx, wfClient.ArgoprojV1alpha1().Workflows(req.Namespace), wf.Name)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}

	wf, err = wfClient.ArgoprojV1alpha1().Workflows(req.Namespace).Get(ctx, wf.Name, metav1.GetOptions{})
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}
	return wf, nil
}

func (s *workflowServer) StopWorkflow(ctx context.Context, req *workflowpkg.WorkflowStopRequest) (*wfv1.Workflow, error) {
	wfClient := auth.GetWfClient(ctx)
	wf, err := s.getWorkflow(ctx, wfClient, req.Namespace, req.Name, "", metav1.GetOptions{})
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}
	err = s.validateWorkflow(wf)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.InvalidArgument)
	}
	err = util.StopWorkflow(ctx, wfClient.ArgoprojV1alpha1().Workflows(req.Namespace), s.hydrator, wf.Name, req.NodeFieldSelector, req.Message)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}

	wf, err = wfClient.ArgoprojV1alpha1().Workflows(req.Namespace).Get(ctx, wf.Name, metav1.GetOptions{})
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}
	return wf, nil
}

func (s *workflowServer) SetWorkflow(ctx context.Context, req *workflowpkg.WorkflowSetRequest) (*wfv1.Workflow, error) {
	wfClient := auth.GetWfClient(ctx)
	wf, err := s.getWorkflow(ctx, wfClient, req.Namespace, req.Name, "", metav1.GetOptions{})
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}
	err = s.validateWorkflow(wf)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.InvalidArgument)
	}

	phaseToSet := wfv1.NodePhase(req.Phase)
	switch phaseToSet {
	case wfv1.NodeSucceeded, wfv1.NodeFailed, wfv1.NodeError, "":
		// Do nothing, passes validation
	default:
		return nil, sutils.ToStatusError(fmt.Errorf("%s is an invalid phase to set to", req.Phase), codes.InvalidArgument)
	}

	outputParams := make(map[string]string)
	if req.OutputParameters != "" {
		err = json.Unmarshal([]byte(req.OutputParameters), &outputParams)
		if err != nil {
			return nil, sutils.ToStatusError(fmt.Errorf("unable to parse output parameter set request: %w", err), codes.InvalidArgument)
		}
	}

	operation := util.SetOperationValues{
		Phase:            phaseToSet,
		Message:          req.Message,
		OutputParameters: outputParams,
	}

	err = util.SetWorkflow(ctx, wfClient.ArgoprojV1alpha1().Workflows(req.Namespace), s.hydrator, wf.Name, req.NodeFieldSelector, operation)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}

	wf, err = wfClient.ArgoprojV1alpha1().Workflows(req.Namespace).Get(ctx, wf.Name, metav1.GetOptions{})
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}
	return wf, nil
}

func (s *workflowServer) LintWorkflow(ctx context.Context, req *workflowpkg.WorkflowLintRequest) (*wfv1.Workflow, error) {
	if req.Workflow == nil {
		return nil, fmt.Errorf("unable to get a workflow")
	}
	wftmplGetter := s.wftmplStore.Getter(ctx, req.Workflow.Namespace)
	cwftmplGetter := s.cwftmplStore.Getter(ctx)
	s.instanceIDService.Label(req.Workflow)
	creator.LabelCreator(ctx, req.Workflow)

	err := validate.Workflow(ctx, wftmplGetter, cwftmplGetter, req.Workflow, s.wfDefaults, validate.Opts{Lint: true})
	if err != nil {
		return nil, err
	}

	return req.Workflow, nil
}

func (s *workflowServer) PodLogs(req *workflowpkg.WorkflowLogRequest, ws workflowpkg.WorkflowService_PodLogsServer) error {
	ctx := ws.Context()
	wfClient := auth.GetWfClient(ctx)
	kubeClient := auth.GetKubeClient(ctx)
	wf, err := s.getWorkflow(ctx, wfClient, req.Namespace, req.Name, "", metav1.GetOptions{})
	if err != nil {
		return sutils.ToStatusError(err, codes.Internal)
	}
	err = s.validateWorkflow(wf)
	if err != nil {
		return sutils.ToStatusError(err, codes.InvalidArgument)
	}
	req.Name = wf.Name

	err = ws.SendHeader(metadata.MD{})
	if err != nil {
		return sutils.ToStatusError(err, codes.Internal)
	}

	err = logs.WorkflowLogs(ctx, wfClient, kubeClient, req, ws)
	return sutils.ToStatusError(err, codes.Internal)
}

func (s *workflowServer) WorkflowLogs(req *workflowpkg.WorkflowLogRequest, ws workflowpkg.WorkflowService_WorkflowLogsServer) error {
	return sutils.ToStatusError(s.PodLogs(req, ws), codes.Internal)
}

func (s *workflowServer) getWorkflow(ctx context.Context, wfClient versioned.Interface, namespace string, name string, uid string, options metav1.GetOptions) (*wfv1.Workflow, error) {
	wf, _, err := s.lookupWorkflow(ctx, wfClient, namespace, name, uid, options)
	return wf, err
}

// lookupWorkflow returns a workflow from the cluster when the caller can get it there, and
// otherwise from the archive. live reports that the cluster returned it.
func (s *workflowServer) lookupWorkflow(ctx context.Context, wfClient versioned.Interface, namespace string, name string, uid string, options metav1.GetOptions) (wf *wfv1.Workflow, live bool, err error) {
	logger := logging.RequireLoggerFromContext(ctx)
	if name == latestAlias {
		latest, err := getLatestWorkflow(ctx, wfClient, namespace)
		if err != nil {
			return nil, false, sutils.ToStatusError(err, codes.Internal)
		}
		logger.WithFields(logging.Fields{"alias": latestAlias, "workflow": latest.Name}).Debug(ctx, "Resolved alias to workflow")
		return latest, true, nil
	}

	wf, origErr := wfClient.ArgoprojV1alpha1().Workflows(namespace).Get(ctx, name, options)
	// fallback to retrieve from archived workflows
	if wf == nil || origErr != nil || (uid != "" && string(wf.UID) != uid) {
		allowed, err := auth.CanI(ctx, "get", workflow.WorkflowPlural, namespace, name)
		if err != nil {
			return nil, false, getWorkflowOrigErr(ctx, origErr, err)
		}
		if !allowed {
			err = status.Error(codes.PermissionDenied, "permission denied")
			return nil, false, getWorkflowOrigErr(ctx, origErr, err)
		}

		wf, err = s.wfArchive.GetWorkflow(ctx, uid, namespace, name)
		if wf == nil || err != nil {
			return nil, false, getWorkflowOrigErr(ctx, origErr, err)
		}
		return wf, false, nil
	}
	return wf, true, nil
}

// getWorkflowOrigErr only returns the original error to preserve the original status code
// it logs out the new error
func getWorkflowOrigErr(ctx context.Context, origErr error, err error) error {
	logger := logging.RequireLoggerFromContext(ctx)
	logger.WithFields(logging.Fields{"liveError": origErr, "archivedError": err}).Error(ctx, "failed to get live workflow and failed to get archived workflow")
	return sutils.ToStatusError(origErr, codes.Internal)
}

func (s *workflowServer) validateWorkflow(wf *wfv1.Workflow) error {
	return sutils.ToStatusError(s.instanceIDService.Validate(wf), codes.InvalidArgument)
}

func getLatestWorkflow(ctx context.Context, wfClient versioned.Interface, namespace string) (*wfv1.Workflow, error) {
	wfList, err := wfClient.ArgoprojV1alpha1().Workflows(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.Internal)
	}
	if len(wfList.Items) < 1 {
		return nil, sutils.ToStatusError(fmt.Errorf("no workflows found"), codes.NotFound)
	}
	latest := wfList.Items[0]
	for _, wf := range wfList.Items {
		if latest.CreationTimestamp.Before(&wf.CreationTimestamp) {
			latest = wf
		}
	}
	return &latest, nil
}

func (s *workflowServer) SubmitWorkflow(ctx context.Context, req *workflowpkg.WorkflowSubmitRequest) (*wfv1.Workflow, error) {
	if req.Namespace == "" {
		return nil, sutils.ToStatusError(fmt.Errorf("namespace is required"), codes.InvalidArgument)
	}
	wfClient := auth.GetWfClient(ctx)
	var wf *wfv1.Workflow
	// jobAnnotations are the annotations of the submitted resource (the
	// Job), copied onto the workflow below.
	var jobAnnotations map[string]string
	var defaults []wfv1.Parameter
	switch req.ResourceKind {
	case workflow.CronWorkflowKind, workflow.CronWorkflowSingular, workflow.CronWorkflowPlural, workflow.CronWorkflowShortName:
		cronWf, err := wfClient.ArgoprojV1alpha1().CronWorkflows(req.Namespace).Get(ctx, req.ResourceName, metav1.GetOptions{})
		if err != nil {
			return nil, sutils.ToStatusError(err, codes.Internal)
		}
		// These Gets bypass the instance-ID-filtered template stores, so enforce the
		// instance-ID boundary here to avoid running a Job managed by another Argo
		// Server instance.
		if validateErr := s.instanceIDService.Validate(cronWf); validateErr != nil {
			return nil, sutils.ToStatusError(fmt.Errorf("CronWorkflow %q not found", req.ResourceName), codes.NotFound)
		}
		wf = common.ConvertCronWorkflowToWorkflow(cronWf)
		jobAnnotations = cronWf.Annotations
		defaults = cronWf.Spec.WorkflowSpec.Arguments.Parameters
	case workflow.WorkflowTemplateKind, workflow.WorkflowTemplateSingular, workflow.WorkflowTemplatePlural, workflow.WorkflowTemplateShortName:
		wftmpl, err := wfClient.ArgoprojV1alpha1().WorkflowTemplates(req.Namespace).Get(ctx, req.ResourceName, metav1.GetOptions{})
		if err != nil {
			return nil, sutils.ToStatusError(err, codes.Internal)
		}
		if validateErr := s.instanceIDService.Validate(wftmpl); validateErr != nil {
			return nil, sutils.ToStatusError(fmt.Errorf("WorkflowTemplate %q not found", req.ResourceName), codes.NotFound)
		}
		wf = common.NewWorkflowFromWorkflowTemplate(req.ResourceName, false)
		jobAnnotations = wftmpl.Annotations
		defaults = wftmpl.Spec.Arguments.Parameters
	case workflow.ClusterWorkflowTemplateKind, workflow.ClusterWorkflowTemplateSingular, workflow.ClusterWorkflowTemplatePlural, workflow.ClusterWorkflowTemplateShortName:
		cwftmpl, err := wfClient.ArgoprojV1alpha1().ClusterWorkflowTemplates().Get(ctx, req.ResourceName, metav1.GetOptions{})
		if err != nil {
			return nil, sutils.ToStatusError(err, codes.Internal)
		}
		if validateErr := s.instanceIDService.Validate(cwftmpl); validateErr != nil {
			return nil, sutils.ToStatusError(fmt.Errorf("ClusterWorkflowTemplate %q not found", req.ResourceName), codes.NotFound)
		}
		wf = common.NewWorkflowFromWorkflowTemplate(req.ResourceName, true)
		jobAnnotations = cwftmpl.Annotations
		defaults = cwftmpl.Spec.Arguments.Parameters
	default:
		err := errors.Errorf(errors.CodeBadRequest, "Resource kind '%s' is not supported for submitting", req.ResourceKind)
		err = sutils.ToStatusError(err, codes.InvalidArgument)
		return nil, err
	}

	wf.Namespace = req.Namespace
	s.instanceIDService.Label(wf)
	creator.LabelCreator(ctx, wf)

	// Fork job controls (docs/job-concurrency.md, docs/notifications.md,
	// docs/approvals.md): the Job's control annotations travel onto the run,
	// and the max-concurrent-runs cap becomes the equivalent
	// synchronization mutex.
	jobIdentity := make(map[string]string, 3)
	for _, key := range []string{common.LabelKeyWorkflowTemplate, common.LabelKeyClusterWorkflowTemplate, common.LabelKeyCronWorkflow} {
		if value := wf.Labels[key]; value != "" {
			jobIdentity[key] = value
		}
	}
	logger := logging.RequireLoggerFromContext(ctx)

	// Validate SubmitOpts.Artifacts syntax up front so a malformed entry surfaces as
	// InvalidArgument regardless of whether ApplySubmitOpts (non-templateRef path) or
	// the templateRef branch below is the one that would consume it.
	if req.SubmitOptions != nil && len(req.SubmitOptions.Artifacts) > 0 {
		if _, parseErr := util.ParseArtifactOverrides(req.SubmitOptions.Artifacts); parseErr != nil {
			return nil, sutils.ToStatusError(parseErr, codes.InvalidArgument)
		}
	}

	err := util.ApplySubmitOpts(wf, req.SubmitOptions)
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.InvalidArgument)
	}
	for _, key := range []string{common.LabelKeyWorkflowTemplate, common.LabelKeyClusterWorkflowTemplate, common.LabelKeyCronWorkflow} {
		delete(wf.Labels, key)
	}
	for key, value := range jobIdentity {
		wf.Labels[key] = value
	}
	s.instanceIDService.Label(wf)
	// The Job's control annotations are authoritative: the boundary strips
	// every job-control annotation the client supplied before copying the
	// Job's own, so a submitter cannot turn on on-conflict=replace, or raise
	// the concurrency cap, for a Job that omits it. It then validates the
	// Job's parameter contract and injects the lock.
	if err := submitWorkflowPolicy.prepareRun(wf, jobAnnotations, defaults); err != nil {
		return nil, sutils.ToStatusError(err, codes.InvalidArgument)
	}

	// Handle artifact overrides for workflowTemplateRef workflows
	// When using workflowTemplateRef, wf.Spec.Arguments.Artifacts is empty,
	// so we need to copy artifacts from the template and override the keys
	if req.SubmitOptions != nil && len(req.SubmitOptions.Artifacts) > 0 && wf.Spec.WorkflowTemplateRef != nil {
		logger.WithFields(logging.Fields{
			"artifacts":           req.SubmitOptions.Artifacts,
			"workflowTemplateRef": wf.Spec.WorkflowTemplateRef.Name,
		}).Debug(ctx, "Processing artifact overrides for workflowTemplateRef")
		var tmplArtifacts []wfv1.Artifact
		var artifactRepositoryRef *wfv1.ArtifactRepositoryRef
		if wf.Spec.WorkflowTemplateRef.ClusterScope {
			cwftmpl, getErr := wfClient.ArgoprojV1alpha1().ClusterWorkflowTemplates().Get(ctx, wf.Spec.WorkflowTemplateRef.Name, metav1.GetOptions{})
			if getErr != nil {
				return nil, sutils.ToStatusError(fmt.Errorf("failed to get ClusterWorkflowTemplate for artifact override: %w", getErr), codes.Internal)
			}
			// This Get bypasses the instance-ID-filtered template store, so enforce the
			// instance-ID boundary here to avoid copying artifact config from a template
			// managed by a different Argo Server instance.
			if validateErr := s.instanceIDService.Validate(cwftmpl); validateErr != nil {
				return nil, sutils.ToStatusError(fmt.Errorf("ClusterWorkflowTemplate %q not found", wf.Spec.WorkflowTemplateRef.Name), codes.NotFound)
			}
			tmplArtifacts = cwftmpl.Spec.Arguments.Artifacts
			artifactRepositoryRef = cwftmpl.Spec.ArtifactRepositoryRef
		} else {
			wftmpl, getErr := wfClient.ArgoprojV1alpha1().WorkflowTemplates(req.Namespace).Get(ctx, wf.Spec.WorkflowTemplateRef.Name, metav1.GetOptions{})
			if getErr != nil {
				return nil, sutils.ToStatusError(fmt.Errorf("failed to get WorkflowTemplate for artifact override: %w", getErr), codes.Internal)
			}
			if validateErr := s.instanceIDService.Validate(wftmpl); validateErr != nil {
				return nil, sutils.ToStatusError(fmt.Errorf("WorkflowTemplate %q not found", wf.Spec.WorkflowTemplateRef.Name), codes.NotFound)
			}
			tmplArtifacts = wftmpl.Spec.Arguments.Artifacts
			artifactRepositoryRef = wftmpl.Spec.ArtifactRepositoryRef
		}

		overrides, parseErr := util.ParseArtifactOverrides(req.SubmitOptions.Artifacts)
		if parseErr != nil {
			return nil, sutils.ToStatusError(parseErr, codes.InvalidArgument)
		}

		// Resolve the default artifact repository location for overridden artifacts that
		// don't already have one, before handing off to the pure ApplyOverridesToTemplateArtifacts.
		resolvedTmplArtifacts := make([]wfv1.Artifact, len(tmplArtifacts))
		copy(resolvedTmplArtifacts, tmplArtifacts)
		if s.artifactRepositories != nil {
			for i := range resolvedTmplArtifacts {
				if _, overridden := overrides[resolvedTmplArtifacts[i].Name]; !overridden || resolvedTmplArtifacts[i].HasLocation() {
					continue
				}
				archiveLocation, resolveErr := sutils.ResolveArtifactLocation(ctx, s.artifactRepositories, artifactRepositoryRef, req.Namespace)
				if resolveErr != nil {
					logger.WithError(resolveErr).Debug(ctx, "Failed to resolve artifact repository for artifact override")
					continue
				}
				if archiveLocation != nil && archiveLocation.HasLocation() {
					resolvedTmplArtifacts[i].ArtifactLocation = *archiveLocation.DeepCopy()
				}
			}
		}

		appliedArtifacts, applyErr := util.ApplyOverridesToTemplateArtifacts(resolvedTmplArtifacts, overrides)
		if applyErr != nil {
			// applyErr is driven by the client's override input (an override naming an unknown
			// artifact, or a key that fails SetKey), so it is InvalidArgument, not Internal.
			return nil, sutils.ToStatusError(applyErr, codes.InvalidArgument)
		}
		for _, art := range appliedArtifacts {
			key, _ := art.GetKey()
			if validateErr := sutils.ValidateUploadedArtifactKey(req.Namespace, key); validateErr != nil {
				return nil, sutils.ToStatusError(fmt.Errorf("invalid artifact key override for %s: %w", art.Name, validateErr), codes.InvalidArgument)
			}
			wf.Spec.Arguments.Artifacts = append(wf.Spec.Arguments.Artifacts, art)
		}

		logger.WithFields(logging.Fields{
			"totalArtifacts": len(wf.Spec.Arguments.Artifacts),
		}).Debug(ctx, "Completed artifact override processing")
	}

	wftmplGetter := s.wftmplStore.Getter(ctx, req.Namespace)
	cwftmplGetter := s.cwftmplStore.Getter(ctx)

	err = validate.Workflow(ctx, wftmplGetter, cwftmplGetter, wf, s.wfDefaults, validate.Opts{Submit: true})
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.InvalidArgument)
	}

	// if we are doing a normal dryRun, just return the workflow un-altered
	if req.SubmitOptions != nil && req.SubmitOptions.DryRun {
		return wf, nil
	}
	if req.SubmitOptions != nil && req.SubmitOptions.ServerDryRun {
		// For a server dry run we require a namespace
		if wf.Namespace == "" {
			wf.Namespace = req.Namespace
		}
		workflow, dryRunErr := util.CreateServerDryRun(ctx, wf, wfClient)
		if dryRunErr != nil {
			return nil, sutils.ToStatusError(dryRunErr, codes.InvalidArgument)
		}
		return workflow, nil
	}

	// on-conflict (docs/job-concurrency.md): reject refuses the submission
	// while another run of the Job is active, before anything is created;
	// replace stops the previous runs once the new one exists.
	if err := submitWorkflowPolicy.rejectConflict(ctx, s, wfClient, wf); err != nil {
		return nil, err
	}
	wf, err = wfClient.ArgoprojV1alpha1().Workflows(req.Namespace).Create(ctx, wf, metav1.CreateOptions{})
	if err != nil {
		return nil, sutils.ToStatusError(err, codes.InvalidArgument)
	}
	submitWorkflowPolicy.replaceConflict(ctx, s, wfClient, wf)
	return wf, nil
}

const (
	projectionResultProjected = "projected"
	projectionResultFull      = "full"
)

// compactListFields are the workflow fields a list served from the store's compact projection
// provides. They come from scalar columns and the label table, so such a page neither decodes the
// stored workflow JSON nor hydrates node status.
var compactListFields = []string{
	"metadata.name",
	"metadata.namespace",
	"metadata.uid",
	"metadata.resourceVersion",
	"metadata.creationTimestamp",
	"metadata.labels",
	"status.phase",
	"status.startedAt",
	"status.finishedAt",
}

// listProjectionPages counts the list requests whose field mask the compact projection supports, by
// whether their live rows were actually projected or read in full. It makes the dispatch measurable
// without changing the page itself.
var listProjectionPages = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "argo_fork_workflow_list_projection_total",
	Help: "Workflow list pages requested with a compact-projection field mask, by whether their live rows were projected or read in full.",
}, []string{"result"})

// compactListFieldsSupported reports whether every workflow field the request's mask selects is one
// the compact projection provides. A mask that excludes fields, or that is absent, selects fields
// such as the spec and node status that only the stored workflow JSON holds.
func compactListFieldsSupported(mask string) bool {
	if mask == "" || strings.HasPrefix(mask, "-") {
		return false
	}
	for spec := range strings.SplitSeq(mask, ",") {
		spec = strings.TrimSpace(spec)
		if spec == "" {
			continue
		}
		// A list-level field selects part of the list metadata, which a projected page carries whole.
		if spec == "items" {
			return false
		}
		item, ok := strings.CutPrefix(spec, "items.")
		if !ok {
			continue
		}
		if !compactListItemFieldSupported(item) {
			return false
		}
	}
	return true
}

// compactListItemFieldSupported reports whether one item field, relative to the workflow, is
// selected from the projection. A field at or below a projected field is kept by the cleaner
// exactly as it would be from a whole workflow; a field at or above one would also select stored
// fields the projection does not hold.
func compactListItemFieldSupported(field string) bool {
	for _, provided := range compactListFields {
		if field == provided || strings.HasPrefix(field, provided+".") {
			return true
		}
	}
	return false
}
