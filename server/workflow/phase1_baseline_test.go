package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"os"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	kubefake "k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/argoproj/argo-workflows/v4/hack/phase1-baseline/harness"
	"github.com/argoproj/argo-workflows/v4/persist/sqldb"
	"github.com/argoproj/argo-workflows/v4/persist/sqldb/mocks"
	workflowpkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/workflow"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	wffake "github.com/argoproj/argo-workflows/v4/pkg/client/clientset/versioned/fake"
	"github.com/argoproj/argo-workflows/v4/server/auth"
	authtypes "github.com/argoproj/argo-workflows/v4/server/auth/types"
	"github.com/argoproj/argo-workflows/v4/server/clusterworkflowtemplate"
	sutils "github.com/argoproj/argo-workflows/v4/server/utils"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
	"github.com/argoproj/argo-workflows/v4/server/workflowtemplate"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/util/logging"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
)

const (
	baselineInstanceID = "baseline-instanceid"
	// baselineVersion is the resourceVersion a fixture is installed at.
	baselineVersion = "opaque-baseline-1"
	// baselineGap is how many changes reach the hub between a list and the watch
	// a client starts from it.
	baselineGap = 5
	// baselineJob is the Job whose runs the conflict workloads submit to.
	baselineJob = "build-0"
)

// choose returns yes when cond holds and no otherwise.
func choose(cond bool, yes, no string) string {
	if cond {
		return yes
	}
	return no
}

// baselineOffloads stands in for the SQL offload repository. It keeps each
// record as the JSON the repository stores, answers a page's (uid, version)
// pairs exactly, and counts the records it actually decoded.
type baselineOffloads struct {
	mu                  sync.Mutex
	records             []harness.Offload
	lists, pages        int64
	listRows, listBytes int64
	gets                int64
}

func (o *baselineOffloads) Save(_ context.Context, uid, namespace string, nodes wfv1.Nodes) (string, error) {
	raw, err := json.Marshal(nodes)
	if err != nil {
		return "", err
	}
	sum := fnv.New32a()
	_, _ = sum.Write(raw)
	version := "fnv:" + strconv.FormatUint(uint64(sum.Sum32()), 10)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.records = append(o.records, harness.Offload{UID: uid, Version: version, Namespace: namespace, JSON: raw})
	return version, nil
}

func (o *baselineOffloads) Get(_ context.Context, uid, version string) (wfv1.Nodes, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.gets++
	for _, record := range o.records {
		if record.UID == uid && record.Version == version {
			var nodes wfv1.Nodes
			err := json.Unmarshal(record.JSON, &nodes)
			return nodes, err
		}
	}
	return nil, fmt.Errorf("no offloaded nodes for %s at %s", uid, version)
}

// ListByUIDVersions answers exactly the pairs a page references, as the SQL repository's bulk
// reader does: a record is decoded only when its namespace and pair were requested.
func (o *baselineOffloads) ListByUIDVersions(_ context.Context, namespace string, versions []sqldb.UUIDVersion) (map[sqldb.UUIDVersion]wfv1.Nodes, error) {
	wanted := make(map[sqldb.UUIDVersion]bool, len(versions))
	for _, version := range versions {
		wanted[version] = true
	}
	o.mu.Lock()
	o.pages++
	var records []harness.Offload
	for _, record := range o.records {
		if record.Namespace == namespace && wanted[sqldb.UUIDVersion{UID: record.UID, Version: record.Version}] {
			records = append(records, record)
		}
	}
	o.mu.Unlock()
	nodes := make(map[sqldb.UUIDVersion]wfv1.Nodes, len(records))
	for _, record := range records {
		var decoded wfv1.Nodes
		if err := json.Unmarshal(record.JSON, &decoded); err != nil {
			return nil, err
		}
		o.mu.Lock()
		o.listRows++
		o.listBytes += int64(len(record.JSON))
		o.mu.Unlock()
		nodes[sqldb.UUIDVersion{UID: record.UID, Version: record.Version}] = decoded
	}
	return nodes, nil
}

// List counts a namespace-wide read; the page reader above should keep it at zero.
func (o *baselineOffloads) List(_ context.Context, namespace string) (map[sqldb.UUIDVersion]wfv1.Nodes, error) {
	o.mu.Lock()
	o.lists++
	var records []harness.Offload
	for _, record := range o.records {
		if namespace == "" || record.Namespace == namespace {
			records = append(records, record)
		}
	}
	o.mu.Unlock()
	nodes := make(map[sqldb.UUIDVersion]wfv1.Nodes, len(records))
	for _, record := range records {
		var decoded wfv1.Nodes
		if err := json.Unmarshal(record.JSON, &decoded); err != nil {
			return nil, err
		}
		o.mu.Lock()
		o.listRows++
		o.listBytes += int64(len(record.JSON))
		o.mu.Unlock()
		nodes[sqldb.UUIDVersion{UID: record.UID, Version: record.Version}] = decoded
	}
	return nodes, nil
}

// namespaceLists is how many namespace-wide List reads were served.
func (o *baselineOffloads) namespaceLists() int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.lists
}

// listCalls is the number of reads that looked for records, by the page reader or the
// namespace-wide fallback.
func (o *baselineOffloads) listCalls() int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.pages + o.lists
}

// decodedRows is the number of records the reader actually decoded.
func (o *baselineOffloads) decodedRows() int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.listRows
}

func (o *baselineOffloads) ListOldOffloads(context.Context, string) (map[string][]string, error) {
	return map[string][]string{}, nil
}

func (o *baselineOffloads) Delete(context.Context, string, string) error { return nil }

func (o *baselineOffloads) IsEnabled() bool { return true }

// reader returns one of the repository's cumulative counters.
func (o *baselineOffloads) reader(counter *int64) func() float64 {
	return func() float64 {
		o.mu.Lock()
		defer o.mu.Unlock()
		return float64(*counter)
	}
}

// baselineCalls counts the reads the watch hub makes of its store.
type baselineCalls struct{ lists, counts, lookups, projections atomic.Int64 }

type baselineLister struct {
	*store.SQLiteStore
	calls *baselineCalls
}

func (l baselineLister) ListWorkflowProjections(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, options metav1.ListOptions) (wfv1.Workflows, error) {
	l.calls.projections.Add(1)
	return l.SQLiteStore.ListWorkflowProjections(ctx, namespace, nameFilter, createdAfter, finishedBefore, options)
}

func (l baselineLister) ListWorkflows(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, options metav1.ListOptions) (*wfv1.WorkflowList, error) {
	l.calls.lists.Add(1)
	return l.SQLiteStore.ListWorkflows(ctx, namespace, nameFilter, createdAfter, finishedBefore, options)
}

func (l baselineLister) CountWorkflows(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, options metav1.ListOptions) (int64, error) {
	l.calls.counts.Add(1)
	return l.SQLiteStore.CountWorkflows(ctx, namespace, nameFilter, createdAfter, finishedBefore, options)
}

type baselineReader struct {
	store.WorkflowReader
	calls *baselineCalls
}

func (r baselineReader) WorkflowsByUID(ctx context.Context, uids []k8stypes.UID) (wfv1.Workflows, error) {
	r.calls.lookups.Add(1)
	return r.WorkflowReader.WorkflowsByUID(ctx, uids)
}

// baselineArchive is an empty archive that counts the reads the server makes.
type baselineArchive struct {
	*mocks.WorkflowArchive
	calls atomic.Int64
}

func newBaselineArchive() *baselineArchive {
	archive := &baselineArchive{WorkflowArchive: &mocks.WorkflowArchive{}}
	archive.On("CountWorkflows", mock.Anything, mock.Anything).Return(int64(0), nil)
	archive.On("ListWorkflows", mock.Anything, mock.Anything).Return(wfv1.Workflows{}, nil)
	archive.On("HasMoreWorkflows", mock.Anything, mock.Anything).Return(false, nil)
	return archive
}

func (a *baselineArchive) CountWorkflows(ctx context.Context, options sutils.ListOptions) (int64, error) {
	a.calls.Add(1)
	return a.WorkflowArchive.CountWorkflows(ctx, options)
}

func (a *baselineArchive) ListWorkflows(ctx context.Context, options sutils.ListOptions) (wfv1.Workflows, error) {
	a.calls.Add(1)
	return a.WorkflowArchive.ListWorkflows(ctx, options)
}

func (a *baselineArchive) HasMoreWorkflows(ctx context.Context, options sutils.ListOptions) (bool, error) {
	a.calls.Add(1)
	return a.WorkflowArchive.HasMoreWorkflows(ctx, options)
}

// baselineScriptedWatch stands in for the watch Kubernetes would open.
type baselineScriptedWatch struct {
	namespace string
	options   metav1.ListOptions
	events    chan watch.Event
	taken     bool
	once      sync.Once
}

func (w *baselineScriptedWatch) ResultChan() <-chan watch.Event { return w.events }

func (w *baselineScriptedWatch) Stop() { w.once.Do(func() { close(w.events) }) }

// baselineNative records every watch the server asks Kubernetes for: the
// native fallbacks of the shared hub.
type baselineNative struct {
	mu      sync.Mutex
	watches []*baselineScriptedWatch
}

func (n *baselineNative) open(action ktesting.Action) watch.Interface {
	r := action.(ktesting.WatchAction).GetWatchRestrictions()
	n.mu.Lock()
	defer n.mu.Unlock()
	n.watches = append(n.watches, &baselineScriptedWatch{
		namespace: action.GetNamespace(),
		options:   metav1.ListOptions{ResourceVersion: r.ResourceVersion, LabelSelector: r.Labels.String(), FieldSelector: r.Fields.String()},
		events:    make(chan watch.Event, 64),
	})
	return n.watches[len(n.watches)-1]
}

func (n *baselineNative) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.watches)
}

// take returns the first untaken watch opened after index from for namespace,
// waiting for it to open.
func (n *baselineNative) take(index int, namespace string) *baselineScriptedWatch {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		n.mu.Lock()
		for i := index; i < len(n.watches); i++ {
			w := n.watches[i]
			if !w.taken && w.namespace == namespace {
				w.taken = true
				n.mu.Unlock()
				return w
			}
		}
		n.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	return nil
}

// baselineServerStream is the server side of a WatchWorkflows stream.
type baselineServerStream struct {
	//nolint:containedctx // a server stream carries its context
	ctx  context.Context
	sent chan *workflowpkg.WorkflowWatchEvent
}

func (s *baselineServerStream) Send(event *workflowpkg.WorkflowWatchEvent) error {
	s.sent <- event
	return nil
}

func (s *baselineServerStream) SetHeader(metadata.MD) error  { return nil }
func (s *baselineServerStream) SendHeader(metadata.MD) error { return nil }
func (s *baselineServerStream) SetTrailer(metadata.MD)       {}
func (s *baselineServerStream) Context() context.Context     { return s.ctx }
func (s *baselineServerStream) SendMsg(any) error            { return nil }
func (s *baselineServerStream) RecvMsg(any) error            { return nil }

var _ grpc.ServerStream = (*baselineServerStream)(nil)

// baselineCaller returns a context whose caller may list, watch and submit
// workflows, with Kubernetes answered by wfClient.
func baselineCaller(t *testing.T, wfClient *wffake.Clientset) context.Context {
	t.Helper()
	kubeClient := kubefake.NewClientset()
	kubeClient.PrependReactor("create", "selfsubjectaccessreviews", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, &authorizationv1.SelfSubjectAccessReview{Status: authorizationv1.SubjectAccessReviewStatus{Allowed: true}}, nil
	})
	// Warn level: hydration logs every workflow at info and would drown the results.
	ctx := logging.WithLogger(logging.TestContext(t.Context()), logging.NewSlogLogger(logging.Warn, logging.Text))
	ctx = context.WithValue(ctx, auth.WfKey, wfClient)
	ctx = context.WithValue(ctx, auth.KubeKey, kubeClient)
	return context.WithValue(ctx, auth.ClaimsKey, &authtypes.Claims{Claims: jwt.Claims{Subject: "baseline"}})
}

// baselineRig is a workflow server whose hub holds a fixture: the store, the
// offload repository, the archive and Kubernetes are instrumented, and the
// caller may list and watch everything.
type baselineRig struct {
	server   *workflowServer
	hub      *workflowWatchHub
	ctx      context.Context
	fixture  *harness.Fixture
	offloads *baselineOffloads
	calls    *baselineCalls
	archive  *baselineArchive
	native   *baselineNative
	// byNamespace holds the fixture's workflows per namespace.
	byNamespace map[string][]*wfv1.Workflow
}

func newBaselineRig(t *testing.T, fixture *harness.Fixture) *baselineRig {
	t.Helper()
	instanceID := instanceid.NewService(baselineInstanceID)
	wfStore, err := store.NewSQLiteStore(instanceID)
	require.NoError(t, err)
	t.Cleanup(func() { _ = wfStore.Close() })
	calls := &baselineCalls{}
	native := &baselineNative{}
	wfClient := wffake.NewClientset()
	wfClient.PrependWatchReactor("workflows", func(action ktesting.Action) (bool, watch.Interface, error) {
		return true, native.open(action), nil
	})
	offloads := &baselineOffloads{records: fixture.Offloads}
	ctx := baselineCaller(t, wfClient)
	hub := newWorkflowWatchHub(ctx, wfStore, baselineLister{wfStore, calls}, baselineReader{wfStore, calls}, instanceID)
	require.NoError(t, hub.Replace(fixture.Objects(), baselineVersion))
	r := &baselineRig{
		server: NewServer(ctx, instanceID, offloads, newBaselineArchive(), wfClient, nil, nil,
			workflowtemplate.NewClientStore(), clusterworkflowtemplate.NewClientStore(), nil, nil, nil).(*workflowServer),
		hub: hub, ctx: ctx, fixture: fixture, calls: calls, archive: nil, native: native, offloads: offloads,
		byNamespace: map[string][]*wfv1.Workflow{},
	}
	r.server.wfLister, r.server.watchHub = hub, hub
	r.archive = r.server.wfArchive.(*baselineArchive)
	for _, wf := range fixture.Workflows {
		r.byNamespace[wf.Namespace] = append(r.byNamespace[wf.Namespace], wf)
	}
	return r
}

// subscribers is how many streams the hub serves.
func (r *baselineRig) subscribers() int {
	r.hub.mu.RLock()
	defer r.hub.mu.RUnlock()
	return len(r.hub.subs)
}

// begin adds a workload on the rig's fixture and records what the fixture holds.
func (r *baselineRig) begin(s *harness.Session, name, description string, dimensions map[string]string, loadSeconds float64) *harness.Workload {
	w := s.Workload(name, description, harness.TrafficSimulatedKubernetes, dimensions)
	w.SetupDone(r.fixture.Digest(), loadSeconds)
	w.Setup.Facts = append(w.Setup.Facts, r.fixture.Facts()...)
	return w
}

// TestPhase1Baseline measures the workflow server on retained workflows: list
// pages with and without offloaded nodes, Job conflict checks, the fan-out of
// the shared watch hub, and list-then-watch served by the hub and by
// Kubernetes. Kubernetes is the in-process fake clientset, so request and byte
// counts are real and latencies are not a live API server's. It skips unless
// the baseline run script sets PHASE1_BASELINE_OUT; see docs/phase1-baseline.md.
func TestPhase1Baseline(t *testing.T) {
	out := os.Getenv(harness.EnvOut)
	if out == "" {
		t.Skip("set PHASE1_BASELINE_OUT to a directory to measure the workflow server; hack/phase1-baseline/run.sh does")
	}
	s := harness.NewSession(harness.Workflows)
	for _, size := range s.Sizes() {
		dimension := strconv.Itoa(size)
		spec := harness.FixtureSpec{Workflows: size, ActiveRatio: 0.2, Namespaces: 8, Jobs: 4, InlineNodes: 8, InstanceID: baselineInstanceID}
		none := harness.Generate(spec, s.Seed())
		small, large := spec, spec
		small.OffloadRatio, small.OffloadNodes = 0.2, 16
		large.OffloadRatio, large.OffloadNodes = 0.2, 64
		started := time.Now()
		plain, light, heavy := newBaselineRig(t, none), newBaselineRig(t, harness.Generate(small, s.Seed())), newBaselineRig(t, harness.Generate(large, s.Seed()))
		load := time.Since(started).Seconds() / 3
		for _, page := range []struct {
			variant, fields, scope string
			rig                    *baselineRig
			deep                   bool
		}{
			{"64-node offloads, compact projection", "compact", "cluster", heavy, false},
			{"compact projection with exact total", "compact-total", "cluster", heavy, false},
			{"64-node offloads, compact projection", "compact", "cluster", heavy, true},
			{"no offload, summary fields", "summary", "cluster", plain, false},
			{"no offload, summary fields", "summary", "namespace", plain, false},
			{"no offload, all fields", "full", "cluster", plain, false},
			{"16-node offloads, all fields", "full", "cluster", light, false},
			{"16-node offloads, all fields", "full", "namespace", light, false},
			{"16-node offloads, all fields", "full", "cluster", light, true},
			{"64-node offloads, all fields", "full", "cluster", heavy, false},
			{"64-node offloads, all fields", "full", "namespace", heavy, false},
			{"64-node offloads, all fields", "full", "cluster", heavy, true},
		} {
			page.rig.measureListPage(t, s, dimension, page.variant, page.fields, page.scope, page.deep, load)
		}
		light.measureHub(t, s, dimension, load)
		light.measureWatches(t, s, dimension, load)
		measureJobConflict(t, s, size)
		t.Logf("measured the workflow server on %d workflows", size)
	}
	require.NoError(t, s.Finish(out))
}

// measureListPage serves one page through the hub, as a list request does.
func (r *baselineRig) measureListPage(t *testing.T, s *harness.Session, dimension, variant, fields, scope string, deep bool, loadSeconds float64) {
	t.Helper()
	namespace := ""
	if scope == "namespace" {
		namespace = r.fixture.Namespaces[0]
	}
	var expected []*wfv1.Workflow
	for _, wf := range r.fixture.Workflows {
		if namespace == "" || wf.Namespace == namespace {
			expected = append(expected, wf)
		}
	}
	pageSize := max(10, min(100, len(expected)/10))
	options := metav1.ListOptions{Limit: int64(pageSize)}
	if deep {
		options.Continue = strconv.Itoa(len(expected) - pageSize)
	}
	offset, _ := strconv.Atoi(options.Continue)
	request := &workflowpkg.WorkflowListRequest{Namespace: namespace, ListOptions: &options}
	if fields == "summary" {
		// Retain the original broad-mask fallback as a distinct workload.
		request.Fields = "metadata,items.metadata,items.status.phase,items.id"
	} else if fields == "compact" || fields == "compact-total" {
		if fields == "compact-total" {
			options.FieldSelector = "ext.showRemainingItemCount=true"
		}
		request.Fields = "metadata,items.metadata.uid,items.metadata.name,items.metadata.namespace,items.metadata.labels,items.metadata.creationTimestamp,items.status.phase,items.status.startedAt,items.status.finishedAt"
	}
	offloaded := 0
	for _, record := range r.fixture.Offloads {
		if namespace == "" || record.Namespace == namespace {
			offloaded++
		}
	}
	var responseBytes, returned, hydrated atomic.Int64
	var decodedRows, wantedRows atomic.Int64
	page := expected[offset : offset+pageSize]
	w := r.begin(s, "list_page", "serves one ListWorkflows page through the watch hub and hydrates only requested node status",
		map[string]string{"workflows": dimension, "variant": variant, "scope": scope, "fields": fields, "page": choose(deep, "deep", "first"), "page_size": strconv.Itoa(pageSize)}, loadSeconds)
	w.Repetitions = s.Repetitions(5)
	w.Fact("offloaded_workflows_in_scope", strconv.Itoa(offloaded), "count")
	err := w.Run(harness.Run{Operations: s.Scale(5, 3), Warmup: 1, Probes: []harness.Probe{
		{Name: "response_bytes", Unit: "bytes/op", Collection: "JSON encoding of the WorkflowList the server returned", Read: func() float64 { return float64(responseBytes.Load()) }},
		{Name: "store_calls", Unit: "count/op", Gate: true, Collection: "list and count reads the server made of its store, counted around the store the hub reads", Read: func() float64 {
			return float64(r.calls.lists.Load() + r.calls.projections.Load() + r.calls.counts.Load())
		}},
		{Name: "projection_reads", Unit: "count/op", Collection: "compact projection reads", Read: func() float64 { return float64(r.calls.projections.Load()) }},
		{Name: "full_row_reads", Unit: "count/op", Collection: "list reads that decode workflow JSON", Read: func() float64 { return float64(r.calls.lists.Load()) }},
		{Name: "offload_list_calls", Unit: "count/op", Gate: true, Collection: "calls that read offload records for the page's (uid, version) pairs, or its namespace-wide List fallback", Read: func() float64 { return float64(r.offloads.listCalls()) }},
		{Name: "offload_rows_decoded", Unit: "count/op", Gate: true, Collection: "offload records the reader decoded; only the pairs the page references are read", Read: func() float64 { return float64(r.offloads.decodedRows()) }},
		{Name: "offload_bytes_decoded", Unit: "bytes/op", Collection: "JSON bytes of the offload records the reader decoded", Read: r.offloads.reader(&r.offloads.listBytes)},
		{Name: "archive_calls", Unit: "count/op", Gate: true, Collection: "reads the server made of the workflow archive", Read: func() float64 { return float64(r.archive.calls.Load()) }},
		{Name: "workflows_returned", Unit: "count/op", Collection: "workflows in the returned page", Read: func() float64 { return float64(returned.Load()) }},
		{Name: "hydrated_workflows", Unit: "count/op", Collection: "returned workflows that received offloaded nodes", Read: func() float64 { return float64(hydrated.Load()) }},
	}, Op: func(_, _ int) error {
		// A full page may read only the offload records of the workflows on it; a summary page and a
		// page of inline workflows read none, however many offloads the namespace holds.
		before := r.offloads.decodedRows()
		wanted := int64(0)
		if fields == "full" {
			wanted = int64(expectedOffloaded(page))
		}
		wantedRows.Add(wanted)
		fullReads, projections := r.calls.lists.Load(), r.calls.projections.Load()
		list, err := r.server.ListWorkflows(r.ctx, request)
		if err != nil {
			return err
		}
		decodedRows.Add(r.offloads.decodedRows() - before)
		raw, err := json.Marshal(list)
		if err != nil {
			return err
		}
		responseBytes.Add(int64(len(raw)))
		returned.Add(int64(len(list.Items)))
		// An offloaded workflow is hydrated when it carries the nodes of its record.
		hydratedOffload, missing, inline := 0, 0, 0
		for i := range list.Items {
			item := &list.Items[i]
			if item.Status.OffloadNodeStatusVersion == "" {
				if len(item.Status.Nodes) > 0 {
					inline++
				}
				continue
			}
			if len(item.Status.Nodes) > 0 {
				hydratedOffload++
			} else {
				missing++
			}
		}
		hydrated.Add(int64(hydratedOffload))
		first, last := servedPage(page)[0].UID, servedPage(page)[pageSize-1].UID
		switch {
		case list.ResourceVersion != baselineVersion:
			return fmt.Errorf("the page is labelled %q, want the version the hub holds", list.ResourceVersion)
		case len(list.Items) != pageSize || list.Items[0].UID != first || list.Items[pageSize-1].UID != last:
			return fmt.Errorf("the page holds %d workflows from %s to %s, want %d from %s to %s", len(list.Items), list.Items[0].UID, list.Items[len(list.Items)-1].UID, pageSize, first, last)
		case fields == "compact-total" && (list.RemainingItemCount == nil || *list.RemainingItemCount != int64(len(expected)-offset-pageSize)):
			return fmt.Errorf("incorrect remaining count")
		case (fields == "compact" || fields == "compact-total") && (r.calls.lists.Load() != fullReads || r.calls.projections.Load() != projections+1):
			return fmt.Errorf("compact mask did not use exactly one projection and zero full reads")
		case fields != "full" && (inline != 0 || hydratedOffload != 0):
			return fmt.Errorf("a summary page carries nodes for %d workflows", inline+hydratedOffload)
		case fields == "full" && missing != 0:
			return fmt.Errorf("%d offloaded workflows of the page were not hydrated", missing)
		case fields == "full" && hydratedOffload != expectedOffloaded(page):
			return fmt.Errorf("%d workflows of the page were hydrated, want %d offloaded ones", hydratedOffload, expectedOffloaded(page))
		}
		return nil
	}})
	w.Check("page_is_served_at_the_hub_version_hydrated_and_in_order", err == nil, "%v", err)
	w.Check("only_the_page_offloads_are_decoded", decodedRows.Load() == wantedRows.Load(), "%d offload rows were decoded, want %d for the pages served", decodedRows.Load(), wantedRows.Load())
	w.Check("no_namespace_wide_offload_list", r.offloads.namespaceLists() == 0, "%d namespace-wide offload reads", r.offloads.namespaceLists())
	require.NoError(t, err)
}

// servedPage is a page as the server returns it: sorted as the server sorts each page.
func servedPage(page []*wfv1.Workflow) wfv1.Workflows {
	sorted := make(wfv1.Workflows, len(page))
	for i := range page {
		sorted[i] = *page[i]
	}
	sort.Sort(sorted)
	return sorted
}

// expectedOffloaded is how many of the workflows have offloaded nodes.
func expectedOffloaded(workflows []*wfv1.Workflow) int {
	total := 0
	for _, wf := range workflows {
		if wf.Status.OffloadNodeStatusVersion != "" {
			total++
		}
	}
	return total
}

// measureHub measures the hub as viewers join it: a write fanned out to every
// subscriber, and the full read each new subscriber starts from.
func (r *baselineRig) measureHub(t *testing.T, s *harness.Session, dimension string, loadSeconds float64) {
	t.Helper()
	reps, writesPerRep := s.Repetitions(5), s.Scale(200, 40)
	counts := []int{1, 8}
	if s.Profile() == harness.Full {
		counts = append(counts, 64)
	}
	for _, viewers := range counts {
		var delivered atomic.Int64
		var subs []*watchSubscriber
		var unsubscribe []func()
		for range viewers {
			rows, sub, unsub, err := r.hub.subscribeSnapshot(r.ctx, "", "", labels.Everything())
			require.NoError(t, err)
			require.Len(t, rows, len(r.fixture.Workflows))
			subs, unsubscribe = append(subs, sub), append(unsubscribe, unsub)
			go func() {
				for range sub.ch {
					delivered.Add(1)
				}
			}()
		}
		var written atomic.Int64
		w := r.begin(s, "hub_fanout", "applies one change to the hub, as the reflector does, while viewers watch: the hub reads what the store held, writes it and offers the event to every subscriber",
			map[string]string{"workflows": dimension, "subscribers": strconv.Itoa(viewers)}, loadSeconds)
		w.Repetitions = reps
		err := w.Run(harness.Run{Operations: writesPerRep, Warmup: 2, Probes: []harness.Probe{
			{Name: "events_delivered", Unit: "count/op", Gate: true, Collection: "events the subscribers received, counted as they read them", Read: func() float64 { return float64(delivered.Load()) }},
			{Name: "store_lookups", Unit: "count/op", Gate: true, Collection: "reads by UID the hub made of its store before a write", Read: func() float64 { return float64(r.calls.lookups.Load()) }},
		}, Op: func(_, i int) error {
			changed := r.fixture.Workflows[(i*13)%len(r.fixture.Workflows)].DeepCopy()
			changed.ResourceVersion = "fan-" + strconv.FormatInt(written.Add(1), 10)
			return r.hub.Update(changed)
		}})
		// The hub queues an event under its lock; the subscribers read it after.
		require.Eventually(t, func() bool { return delivered.Load() == written.Load()*int64(viewers) }, 10*time.Second, 10*time.Millisecond,
			"%d events delivered, want %d", delivered.Load(), written.Load()*int64(viewers))
		w.Check("every_subscriber_receives_every_write", err == nil && delivered.Load() == written.Load()*int64(viewers), "%d events delivered, want %d (%v)", delivered.Load(), written.Load()*int64(viewers), err)
		w.Check("no_subscriber_is_detached", r.subscribers() == viewers, "%d subscribers remain of %d", r.subscribers(), viewers)
		for _, unsub := range unsubscribe {
			unsub()
		}
		require.NoError(t, err)
		require.Zero(t, r.subscribers())
	}

	w := r.begin(s, "hub_subscribe", "starts a watch from the present, which reads every workflow of the scope the hub holds for the new subscriber",
		map[string]string{"workflows": dimension}, loadSeconds)
	w.Repetitions = reps
	var rows atomic.Int64
	err := w.Run(harness.Run{Operations: s.Scale(20, 5), Warmup: 1, Probes: []harness.Probe{{
		Name: "rows_returned", Unit: "count/op", Gate: true, Collection: "workflows read for each new subscriber",
		Read: func() float64 { return float64(rows.Load()) },
	}}, Op: func(_, _ int) error {
		initial, _, unsub, err := r.hub.subscribeSnapshot(r.ctx, "", "", labels.Everything())
		if err != nil {
			return err
		}
		defer unsub()
		rows.Add(int64(len(initial)))
		if len(initial) != len(r.fixture.Workflows) {
			return fmt.Errorf("a new subscriber starts from %d workflows, want %d", len(initial), len(r.fixture.Workflows))
		}
		return nil
	}})
	w.Check("a_subscriber_starts_from_every_workflow", err == nil, "%v", err)
	require.NoError(t, err)
	require.Zero(t, r.subscribers())
}

// measureWatches measures the list-then-watch protocol a client follows: with
// changes reaching the hub between the list and the watch, which Kubernetes
// must stream, and without any, which the hub serves.
func (r *baselineRig) measureWatches(t *testing.T, s *harness.Session, dimension string, loadSeconds float64) {
	t.Helper()
	r.measureWatch(t, s, dimension, loadSeconds, "watch_gap", s.Scale(4, 2), baselineGap)
	r.measureWatch(t, s, dimension, loadSeconds, "watch_current", 1, 0)
}

func (r *baselineRig) measureWatch(t *testing.T, s *harness.Session, dimension string, loadSeconds float64, name string, clients, gap int) {
	t.Helper()
	before := r.native.count()
	listRequest := func(namespace string) *workflowpkg.WorkflowListRequest {
		return &workflowpkg.WorkflowListRequest{Namespace: namespace, ListOptions: &metav1.ListOptions{}}
	}
	var watches, replayed atomic.Int64
	description := "lists a namespace and watches it from the list's version with no change in between: the hub serves the stream and delivers the change that follows"
	dimensions := map[string]string{"workflows": dimension, "clients": strconv.Itoa(clients)}
	if gap > 0 {
		description = "lists a namespace and watches it from the list's version after changes reached the hub in between: the server streams the gap from Kubernetes, and the client's set must match a fresh list"
		dimensions["gap"] = strconv.Itoa(gap)
	}
	w := r.begin(s, name, description, dimensions, loadSeconds)
	w.Repetitions = s.Repetitions(5)
	err := w.Run(harness.Run{Operations: clients * 2, Concurrency: clients, Warmup: 0, Probes: []harness.Probe{
		{Name: "native_watch_requests", Unit: "count/op", Gate: true, Collection: "watches the server asked the fake Kubernetes client for, recorded by its watch reactor: the hub's native fallbacks", Read: func() float64 { return float64(r.native.count()) }},
		{Name: "hub_served_watches", Unit: "count/op", Gate: true, Collection: "watches started less native fallbacks", Read: func() float64 { return float64(watches.Load() - int64(r.native.count())) }},
		{Name: "events_replayed", Unit: "count/op", Gate: true, Collection: "events the client received after its list", Read: func() float64 { return float64(replayed.Load()) }},
		{Name: "offload_get_calls", Unit: "count/op", Collection: "single-record reads of the offload repository while hydrating events", Read: r.offloads.reader(&r.offloads.gets)},
	}, Op: func(worker, i int) error {
		// Each client watches its own namespace, so a stream and the watch
		// Kubernetes opened for it are told apart.
		namespace := fmt.Sprintf("team-%02d", worker)
		if _, ok := r.byNamespace[namespace]; !ok {
			return fmt.Errorf("the fixture has no namespace %s", namespace)
		}
		watches.Add(1)
		list, err := r.server.ListWorkflows(r.ctx, listRequest(namespace))
		if err != nil {
			return err
		}
		held := map[string]string{}
		for _, wf := range list.Items {
			held[wf.Name] = wf.ResourceVersion
		}
		// The gap: changes reach the hub after the list.
		changed := make([]*wfv1.Workflow, gap)
		for g := range gap {
			wf := r.byNamespace[namespace][(i*gap+g)%len(r.byNamespace[namespace])].DeepCopy()
			wf.ResourceVersion = fmt.Sprintf("%s-%d-%d", name, i, g)
			wf.Status.Message = "changed between the list and the watch"
			changed[g] = wf
			if err := r.hub.Update(wf); err != nil {
				return err
			}
		}
		watchCtx, cancel := context.WithCancel(r.ctx)
		defer cancel()
		sent := make(chan *workflowpkg.WorkflowWatchEvent, 64)
		done := make(chan error, 1)
		before := r.native.count()
		go func() {
			done <- r.server.WatchWorkflows(&workflowpkg.WatchWorkflowsRequest{
				Namespace:   namespace,
				ListOptions: &metav1.ListOptions{ResourceVersion: list.ResourceVersion},
			}, &baselineServerStream{ctx: watchCtx, sent: sent})
		}()
		if gap == 0 {
			// The hub serves the stream; the change that follows is delivered by it.
			require.Eventually(t, func() bool { return r.subscribers() == 1 }, 10*time.Second, 5*time.Millisecond)
			wf := r.byNamespace[namespace][i%len(r.byNamespace[namespace])].DeepCopy()
			wf.ResourceVersion = fmt.Sprintf("%s-%d", name, i)
			wf.Status.Message = "changed after the watch"
			changed = append(changed, wf)
			if err := r.hub.Update(wf); err != nil {
				return err
			}
		} else {
			scripted := r.native.take(before, namespace)
			if scripted == nil {
				return fmt.Errorf("the server did not open a Kubernetes watch from version %q", list.ResourceVersion)
			}
			for _, wf := range changed {
				scripted.events <- watch.Event{Type: watch.Modified, Object: wf}
			}
		}
		timeout := time.After(10 * time.Second)
		for receivedChanged(held, changed) < len(changed) {
			select {
			case event := <-sent:
				replayed.Add(1)
				held[event.Object.Name] = event.Object.ResourceVersion
			case <-timeout:
				return fmt.Errorf("the stream delivered %d events, want %d", receivedChanged(held, changed), len(changed))
			}
		}
		cancel()
		if err := <-done; err != nil {
			return err
		}
		// The client's set must match a fresh authorized list.
		fresh, err := r.server.ListWorkflows(r.ctx, listRequest(namespace))
		if err != nil {
			return err
		}
		for _, wf := range fresh.Items {
			if held[wf.Name] != wf.ResourceVersion {
				return fmt.Errorf("the client holds %s at %q, a fresh list has it at %q", wf.Name, held[wf.Name], wf.ResourceVersion)
			}
		}
		return nil
	}})
	w.Fact("native_watch_requests_total", strconv.Itoa(r.native.count()-before), "count")
	w.Fact("watches_started_total", strconv.Itoa(int(watches.Load())), "count")
	expectedFallbacks := 0
	if gap > 0 {
		expectedFallbacks = clients * 2 * w.Repetitions
	}
	w.Check("the_client_set_matches_a_fresh_list", err == nil, "%v", err)
	w.Check("native_fallbacks_are_counted", r.native.count()-before == expectedFallbacks, "%d Kubernetes watches for %d watches started, want %d", r.native.count()-before, watches.Load(), expectedFallbacks)
	w.Check("no_stream_is_left_open", r.subscribers() == 0, "%d subscribers remain", r.subscribers())
	require.NoError(t, err)
	require.Equal(t, expectedFallbacks, r.native.count()-before)
	require.Zero(t, r.subscribers())
}

// receivedChanged is how many of the changed workflows the client holds at
// its changed version.
func receivedChanged(held map[string]string, changed []*wfv1.Workflow) int {
	total := 0
	for _, wf := range changed {
		if held[wf.Name] == wf.ResourceVersion {
			total++
		}
	}
	return total
}

var baselineWorkflows = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "workflows"}

// measureJobConflict measures the conflict check a submission makes against
// the history of its Job: every run of the Job the API server returns, with
// on-conflict=reject, which refuses the new run, and with on-conflict=replace,
// which stops the active ones.
func measureJobConflict(t *testing.T, s *harness.Session, size int) {
	t.Helper()
	dimension := strconv.Itoa(size)
	for _, policy := range []string{harness.OnConflictReject, harness.OnConflictReplace} {
		for _, ratio := range []float64{0.05, 0.5} {
			if policy == harness.OnConflictReplace && ratio != 0.05 {
				// A replaced Job holds one active run at a time; a larger share only adds patches.
				continue
			}
			fixture := harness.Generate(harness.FixtureSpec{Workflows: 2 * size, Namespaces: 1, Jobs: 2, InlineNodes: 2, InstanceID: baselineInstanceID}, s.Seed())
			namespace := fixture.Namespaces[0]
			started := time.Now()
			objects := make([]runtime.Object, 0, len(fixture.Workflows))
			var runs []*wfv1.Workflow
			active := int(float64(size) * ratio)
			for _, wf := range fixture.Workflows {
				if wf.Labels[common.LabelKeyWorkflowTemplate] == baselineJob {
					if len(runs) < active {
						wf.Status.Phase, wf.Status.FinishedAt = wfv1.WorkflowRunning, metav1.Time{}
					}
					runs = append(runs, wf)
				}
				objects = append(objects, wf)
			}
			wfClient := wffake.NewSimpleClientset(objects...)
			// Lists honor the label selector, which the fake client ignores, and count what they return.
			var listCalls, listedRows atomic.Int64
			wfClient.PrependReactor("list", "workflows", func(action ktesting.Action) (bool, runtime.Object, error) {
				selector := action.(ktesting.ListAction).GetListRestrictions().Labels
				list := &wfv1.WorkflowList{}
				for _, run := range runs {
					if selector == nil || selector.Matches(labels.Set(run.Labels)) {
						list.Items = append(list.Items, *run.DeepCopy())
					}
				}
				listCalls.Add(1)
				listedRows.Add(int64(len(list.Items)))
				return true, list, nil
			})
			var gets, patches atomic.Int64
			wfClient.PrependReactor("*", "workflows", func(action ktesting.Action) (bool, runtime.Object, error) {
				switch action.GetVerb() {
				case "get":
					gets.Add(1)
				case "patch":
					patches.Add(1)
				}
				return false, nil, nil
			})
			ctx := baselineCaller(t, wfClient)
			server := NewServer(ctx, instanceid.NewService(baselineInstanceID), &baselineOffloads{}, newBaselineArchive(), wfClient, nil, nil,
				workflowtemplate.NewClientStore(), clusterworkflowtemplate.NewClientStore(), nil, nil, nil).(*workflowServer)
			listed := wfv1.Workflows{}
			for _, run := range runs {
				listed = append(listed, *run.DeepCopy())
			}
			listJSON, err := json.Marshal(&wfv1.WorkflowList{Items: listed})
			require.NoError(t, err)

			w := s.Workload("job_conflict", "checks a new run of a Job against the runs of that Job the API server lists, with on-conflict="+policy,
				harness.TrafficSimulatedKubernetes, map[string]string{"workflows": dimension, "other_workflows": dimension, "active_ratio": strconv.FormatFloat(ratio, 'f', -1, 64), "policy": policy})
			w.Repetitions = s.Repetitions(3)
			w.SetupDone(fixture.Digest(), time.Since(started).Seconds())
			w.Fact("runs_of_the_job", strconv.Itoa(len(runs)), "count")
			w.Fact("active_runs", strconv.Itoa(active), "count")
			w.Fact("list_json_bytes_at_setup", strconv.Itoa(len(listJSON)), "bytes")
			var stopped atomic.Int64
			err = w.Run(harness.Run{Operations: s.Scale(10, 3), Warmup: 1, Probes: []harness.Probe{
				{Name: "api_requests", Unit: "count/op", Gate: true, Collection: "get, list and patch requests the server made of the fake Kubernetes client, counted by its reactors", Read: func() float64 { return float64(gets.Load() + listCalls.Load() + patches.Load()) }},
				{Name: "runs_listed", Unit: "count/op", Gate: true, Collection: "runs of the Job the list returned", Read: func() float64 { return float64(listedRows.Load()) }},
				{Name: "stopped_runs", Unit: "count/op", Collection: "previous runs on-conflict=replace patched", Read: func() float64 { return float64(stopped.Load()) }},
			}, Op: func(_, i int) error {
				run := runs[0].DeepCopy()
				run.Name, run.UID, run.ResourceVersion = "run-new-"+strconv.Itoa(i), "", ""
				run.Annotations[common.AnnotationKeyOnConflict] = policy
				run.Annotations[common.AnnotationKeyMaxConcurrentRuns] = "1"
				if policy == harness.OnConflictReject {
					_, err := server.CreateWorkflow(ctx, &workflowpkg.WorkflowCreateRequest{Namespace: namespace, Workflow: run})
					if status.Code(err) != codes.AlreadyExists {
						return fmt.Errorf("on-conflict=reject returned %v, want AlreadyExists", err)
					}
					return nil
				}
				// The run exists: the server stops every older active run of the Job.
				run.CreationTimestamp = metav1.NewTime(time.Now())
				run.UID = "ffffffff-ffff-ffff-ffff-ffffffffffff"
				before := patches.Load()
				server.enforceOnConflictReplace(context.Background(), wfClient, run, newRun)
				stopped.Add(patches.Load() - before)
				return nil
			}, After: func(_, _ int) error {
				if policy != harness.OnConflictReplace {
					return nil
				}
				// Undo the stops, so every operation finds the same active runs.
				for _, previous := range runs {
					if previous.Status.Phase != wfv1.WorkflowRunning {
						continue
					}
					obj, err := wfClient.Tracker().Get(baselineWorkflows, namespace, previous.Name)
					if err != nil {
						return err
					}
					obj.(*wfv1.Workflow).Spec.Shutdown = ""
					if err := wfClient.Tracker().Update(baselineWorkflows, obj, namespace); err != nil {
						return err
					}
				}
				return nil
			}})
			wantStopped := int64(0)
			if policy == harness.OnConflictReplace {
				wantStopped = int64(active)
			}
			w.Check("every_run_of_the_job_is_listed", err == nil && listedRows.Load() == int64(len(runs))*int64(w.Operations*w.Repetitions+w.Warmup), "%d runs listed, want %d (%v)", listedRows.Load(), int64(len(runs))*int64(w.Operations*w.Repetitions+w.Warmup), err)
			w.Check("the_previous_active_runs_are_stopped", err == nil && stopped.Load() == wantStopped*int64(w.Operations*w.Repetitions+w.Warmup), "%d runs stopped, want %d", stopped.Load(), wantStopped*int64(w.Operations*w.Repetitions+w.Warmup))
			require.NoError(t, err)
		}
	}
}
