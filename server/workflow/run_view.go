package workflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/server/auth"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
	"github.com/argoproj/argo-workflows/v4/util/logging"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
)

const (
	runViewSummary         = "summary"
	runViewPageSize        = 160
	runViewCursorVersion   = 1
	runViewCursorMaxLength = 1024
)

var (
	runViewLatency = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name: "argo_fork_run_view_duration_seconds",
		Help: "Latency of authorized fork run-view requests.",
	}, []string{"view"})
	errInvalidRunViewCursor = errors.New("invalid run view cursor")
)

// RunView returns a compact summary projection from the server's reflected
// Workflow store. Projections omit Workflow specs, parameters, and node status.
// Pages continue from an opaque keyset cursor rather than a numeric offset, so
// a concurrent insert cannot shift a row across a page boundary.
type RunView struct {
	store store.WorkflowLister
	slots chan struct{}
}

func NewRunView(lister store.WorkflowLister) *RunView {
	return &RunView{store: lister, slots: make(chan struct{}, 64)}
}

func (h *RunView) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	if !auth.CanUseParameterSources(r.Context()) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	q := r.URL.Query()
	namespace := q.Get("namespace")
	if namespace != "" && len(validation.IsDNS1123Label(namespace)) != 0 {
		http.Error(w, "invalid namespace", http.StatusBadRequest)
		return
	}
	view := q.Get("view")
	if view != runViewSummary {
		http.Error(w, "invalid view", http.StatusBadRequest)
		return
	}
	var after *store.RunViewPosition
	if raw := q.Get("continue"); raw != "" {
		decoded, err := decodeRunViewCursor(raw, view, namespace)
		if err != nil {
			http.Error(w, "invalid cursor", http.StatusBadRequest)
			return
		}
		after = decoded
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		http.Error(w, "run view is busy", http.StatusTooManyRequests)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	allowed, err := auth.CanI(ctx, "list", "workflows", namespace, "")
	if err != nil {
		http.Error(w, "could not check Workflow access", http.StatusServiceUnavailable)
		return
	}
	if !allowed {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	started := time.Now()
	defer func() { runViewLatency.WithLabelValues(view).Observe(time.Since(started).Seconds()) }()
	var (
		items   wfv1.Workflows
		hasMore bool
	)
	if pager, ok := h.store.(store.RunViewPager); ok {
		page, err := pager.ListRunViewPage(ctx, namespace, after, runViewPageSize)
		if err != nil {
			logging.RequireLoggerFromContext(ctx).WithError(err).Warn(ctx, "run view failed")
			http.Error(w, "run view unavailable", http.StatusServiceUnavailable)
			return
		}
		items, hasMore = page.Items, page.HasMore
	} else {
		// A store without a keyset pager still serves a bounded live page; the
		// position is applied to the sorted in-memory list.
		list, err := h.store.ListWorkflows(ctx, namespace, "", "", "", metav1.ListOptions{})
		if err != nil {
			logging.RequireLoggerFromContext(ctx).WithError(err).Warn(ctx, "run view failed")
			http.Error(w, "run view unavailable", http.StatusServiceUnavailable)
			return
		}
		items, hasMore = fallbackRunViewPage(list.Items, after, runViewPageSize)
		for i := range items {
			items[i] = projectWorkflow(&items[i])
		}
	}
	out := wfv1.WorkflowList{Items: make(wfv1.Workflows, 0, len(items))}
	out.Items = append(out.Items, items...)
	if hasMore && len(out.Items) > 0 {
		last := out.Items[len(out.Items)-1]
		out.Continue = encodeRunViewCursor(view, namespace, store.RunViewPosition{StartedAt: last.Status.StartedAt, UID: last.UID})
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(out)
}

// fallbackRunViewPage orders a live list the way the keyset pager does and takes
// the rows strictly after the cursor. It exists for a store without a keyset
// pager; the SQLite store always uses ListRunViewPage.
func fallbackRunViewPage(workflows wfv1.Workflows, after *store.RunViewPosition, limit int) (wfv1.Workflows, bool) {
	sort.SliceStable(workflows, func(i, j int) bool {
		return runViewCompare(workflows[i].Status.StartedAt, workflows[i].UID, workflows[j].Status.StartedAt, workflows[j].UID) < 0
	})
	start := 0
	if after != nil {
		for start < len(workflows) && runViewCompare(after.StartedAt, after.UID, workflows[start].Status.StartedAt, workflows[start].UID) >= 0 {
			start++
		}
	}
	rest := workflows[start:]
	if len(rest) > limit {
		return rest[:limit], true
	}
	return rest, false
}

// runViewCompare orders runs by startedat descending, runs that never started
// last, and then by UID descending. It returns -1 when a sorts before b.
func runViewCompare(aStart metav1.Time, aUID k8stypes.UID, bStart metav1.Time, bUID k8stypes.UID) int {
	aMissing, bMissing := aStart.IsZero(), bStart.IsZero()
	if aMissing != bMissing {
		if aMissing {
			return 1
		}
		return -1
	}
	if !aMissing {
		if aStart.Time.After(bStart.Time) {
			return -1
		}
		if bStart.Time.After(aStart.Time) {
			return 1
		}
	}
	switch {
	case aUID > bUID:
		return -1
	case aUID < bUID:
		return 1
	}
	return 0
}

// runViewCursor is the opaque payload of a run-view continuation token. The
// view and namespace bind a cursor to the filters it was issued for; the
// checksum rejects a corrupted or hand-edited token.
type runViewCursor struct {
	Version   int    `json:"v"`
	View      string `json:"view"`
	Namespace string `json:"ns"`
	StartedAt string `json:"sa,omitempty"`
	UID       string `json:"uid"`
}

func encodeRunViewCursor(view, namespace string, position store.RunViewPosition) string {
	cursor := runViewCursor{Version: runViewCursorVersion, View: view, Namespace: namespace, UID: string(position.UID)}
	if !position.StartedAt.IsZero() {
		cursor.StartedAt = position.StartedAt.UTC().Format(time.RFC3339Nano)
	}
	// The payload holds only strings and an int, so marshaling cannot fail.
	payload, _ := json.Marshal(cursor)
	sum := sha256.Sum256(payload)
	return base64.RawURLEncoding.EncodeToString(payload) + "." + hex.EncodeToString(sum[:16])
}

func decodeRunViewCursor(raw, view, namespace string) (*store.RunViewPosition, error) {
	if len(raw) > runViewCursorMaxLength {
		return nil, errInvalidRunViewCursor
	}
	encoded, signature, ok := strings.Cut(raw, ".")
	if !ok || encoded == "" || signature == "" {
		return nil, errInvalidRunViewCursor
	}
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, errInvalidRunViewCursor
	}
	sum := sha256.Sum256(payload)
	if subtle.ConstantTimeCompare([]byte(signature), []byte(hex.EncodeToString(sum[:16]))) != 1 {
		return nil, errInvalidRunViewCursor
	}
	var cursor runViewCursor
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cursor); err != nil {
		return nil, errInvalidRunViewCursor
	}
	if cursor.Version != runViewCursorVersion || cursor.View != view || cursor.Namespace != namespace || cursor.UID == "" {
		return nil, errInvalidRunViewCursor
	}
	var startedAt metav1.Time
	if cursor.StartedAt != "" {
		parsed, err := time.Parse(time.RFC3339Nano, cursor.StartedAt)
		if err != nil || parsed.IsZero() {
			return nil, errInvalidRunViewCursor
		}
		startedAt = metav1.NewTime(parsed.UTC())
	}
	return &store.RunViewPosition{StartedAt: startedAt, UID: k8stypes.UID(cursor.UID)}, nil
}

func projectWorkflow(wf *wfv1.Workflow) wfv1.Workflow {
	out := wfv1.Workflow{
		ObjectMeta: metav1.ObjectMeta{Name: wf.Name, Namespace: wf.Namespace, UID: wf.UID, CreationTimestamp: wf.CreationTimestamp},
		Status:     wfv1.WorkflowStatus{Phase: wf.Status.Phase, StartedAt: wf.Status.StartedAt, FinishedAt: wf.Status.FinishedAt},
	}
	for _, key := range []string{common.LabelKeyWorkflowTemplate, common.LabelKeyClusterWorkflowTemplate, common.LabelKeyCronWorkflow} {
		if value := wf.Labels[key]; value != "" {
			if out.Labels == nil {
				out.Labels = make(map[string]string, 3)
			}
			out.Labels[key] = value
		}
	}
	return out
}
