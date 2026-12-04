package runnerfleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/runner/broker"
	"github.com/argoproj/argo-workflows/v4/server/auth"
	authutil "github.com/argoproj/argo-workflows/v4/util/auth"
)

const (
	// PathPrefix is the HTTP route prefix mounted on argo-server.
	PathPrefix = "/api/v1/extensions/runner-fleet"
	// actorHeader records who made a change in the broker's audit metadata.
	actorHeader = "X-Argo-Actor"
	// maxActorBytes caps the actor header the same way the broker caps the value it stores.
	maxActorBytes        = 128
	maxBrokerResponse    = 2 << 20
	maxCredentialRequest = 512 << 10
	defaultPollInterval  = time.Second
	maxMissingJobRetries = 30
)

// PoolSnapshot extends broker.FleetSnapshot with an optional connectivity error so one
// unreachable broker does not block healthy pools from rendering.
type PoolSnapshot struct {
	broker.FleetSnapshot
	Error string `json:"error,omitempty"`
}

// FleetResponse is returned by GET /api/v1/extensions/runner-fleet.
type FleetResponse struct {
	Configured bool           `json:"configured"`
	Pools      []PoolSnapshot `json:"pools"`
}

// Handler serves operator-scoped Runner Fleet APIs, live remote step log streams, and
// proxies credential management to each pool's broker.
type Handler struct {
	brokers          []BrokerEndpoint
	byKey            map[string]BrokerEndpoint
	managedNamespace string
	canOperate       func(ctx context.Context, namespace string) (bool, error)
	// canManageCredentials gates credential writes in addition to canOperate.
	canManageCredentials func(ctx context.Context, namespace string) (bool, error)
	pollInterval         time.Duration
}

// NewHandler constructs a Runner Fleet HTTP handler backed by the configured broker endpoints.
func NewHandler(brokers []BrokerEndpoint, managedNamespace string) *Handler {
	byKey := make(map[string]BrokerEndpoint, len(brokers))
	copied := make([]BrokerEndpoint, len(brokers))
	copy(copied, brokers)
	for _, ep := range copied {
		byKey[ep.Namespace+"/"+ep.Pool] = ep
	}
	return &Handler{
		brokers:          copied,
		byKey:            byKey,
		managedNamespace: managedNamespace,
		canOperate: func(ctx context.Context, namespace string) (bool, error) {
			return auth.CanI(ctx, "update", "workflowtasksets", namespace, "")
		},
		canManageCredentials: func(ctx context.Context, namespace string) (bool, error) {
			// auth.CanI checks the argoproj.io group; secrets are a core resource.
			return authutil.CanI(ctx, auth.GetKubeClient(ctx), []string{"update"}, "", namespace, "secrets")
		},
		pollInterval: defaultPollInterval,
	}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	rest := strings.TrimPrefix(r.URL.Path, PathPrefix)
	rest = strings.TrimPrefix(rest, "/")

	switch {
	case rest == "" || rest == "pools":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		h.handleFleet(w, r)
	case rest == "logs":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		h.handleLogs(w, r)
	case strings.HasPrefix(rest, "pools/"):
		h.servePool(w, r, strings.TrimPrefix(rest, "pools/"))
	default:
		writeJSONError(w, http.StatusNotFound, "not found")
	}
}

func (h *Handler) handleFleet(w http.ResponseWriter, r *http.Request) {
	if len(h.brokers) == 0 {
		writeJSON(w, http.StatusOK, FleetResponse{Configured: false, Pools: []PoolSnapshot{}})
		return
	}
	nsFilter := strings.TrimSpace(r.URL.Query().Get("namespace"))
	if h.managedNamespace != "" {
		if nsFilter != "" && nsFilter != h.managedNamespace {
			writeJSONError(w, http.StatusNotFound, "namespace not managed by this server")
			return
		}
		nsFilter = h.managedNamespace
	}

	candidates := make([]BrokerEndpoint, 0, len(h.brokers))
	for _, ep := range h.brokers {
		if nsFilter == "" || ep.Namespace == nsFilter {
			candidates = append(candidates, ep)
		}
	}
	if len(candidates) == 0 {
		writeJSON(w, http.StatusOK, FleetResponse{Configured: true, Pools: []PoolSnapshot{}})
		return
	}

	allowedCache := map[string]bool{}
	authorized := make([]BrokerEndpoint, 0, len(candidates))
	for _, ep := range candidates {
		ok, seen := allowedCache[ep.Namespace]
		if !seen {
			var err error
			ok, err = h.canOperate(r.Context(), ep.Namespace)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "could not verify operator permissions")
				return
			}
			allowedCache[ep.Namespace] = ok
		}
		if ok {
			authorized = append(authorized, ep)
		}
	}
	if len(authorized) == 0 {
		writeJSONError(w, http.StatusForbidden, "operator permission required (update workflowtasksets)")
		return
	}

	pools := make([]PoolSnapshot, 0, len(authorized))
	for _, ep := range authorized {
		snap, err := fetchFleet(r.Context(), ep)
		if err != nil {
			pools = append(pools, PoolSnapshot{
				FleetSnapshot: broker.FleetSnapshot{
					Namespace:  ep.Namespace,
					Pool:       ep.Pool,
					Health:     broker.PoolHealth{Status: "offline"},
					Workers:    []broker.WorkerStatus{},
					ActiveJobs: []broker.ActiveJob{},
					ServerTime: time.Now().UTC(),
				},
				Error: err.Error(),
			})
			continue
		}
		pools = append(pools, PoolSnapshot{FleetSnapshot: snap})
	}
	writeJSON(w, http.StatusOK, FleetResponse{Configured: true, Pools: pools})
}

func (h *Handler) handleWorkerAction(w http.ResponseWriter, r *http.Request, rest string) {
	// Expected: {namespace}/{pool}/workers/{workerID}/{drain|revoke}
	parts := strings.Split(rest, "/")
	if len(parts) != 5 || parts[2] != "workers" {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	namespace, pool, workerID, action := parts[0], parts[1], parts[3], parts[4]
	if h.managedNamespace != "" && namespace != h.managedNamespace {
		writeJSONError(w, http.StatusNotFound, "namespace not managed by this server")
		return
	}
	if len(workerID) != 34 || !strings.HasPrefix(workerID, "r-") || (action != "drain" && action != "revoke") {
		writeJSONError(w, http.StatusBadRequest, "invalid worker action")
		return
	}
	// Unlike the credential routes below, worker actions validate the worker ID and
	// resolve the pool before the RBAC check, so a malformed ID fails fast.
	ep, ok := h.byKey[namespace+"/"+pool]
	if !ok {
		writeJSONError(w, http.StatusNotFound, "runner pool is not configured")
		return
	}
	if !h.authorize(w, r, h.canOperate, namespace, "update workflowtasksets") {
		return
	}

	var body []byte
	if action == "drain" {
		var req broker.DrainRequest
		if r.Body != nil {
			dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
				writeJSONError(w, http.StatusBadRequest, "invalid drain request")
				return
			}
		}
		body, _ = json.Marshal(req)
	}

	target := fmt.Sprintf("%s%sworkers/%s/%s", ep.BaseURL, broker.AdminPathPrefix, url.PathEscape(workerID), action)
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not construct broker request")
		return
	}
	req.Header.Set("Authorization", "Bearer "+ep.Token)
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := ep.Client.Do(req)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "runner broker unreachable")
		return
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, maxBrokerResponse))
	if res.StatusCode != http.StatusOK {
		status := res.StatusCode
		if status >= 500 {
			status = http.StatusBadGateway
		}
		msg := strings.TrimSpace(string(raw))
		if msg == "" {
			msg = http.StatusText(res.StatusCode)
		}
		writeJSONError(w, status, msg)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

// servePool routes pools/{namespace}/{pool}/... paths. Credential management is
// served here; every other shape is a worker action.
func (h *Handler) servePool(w http.ResponseWriter, r *http.Request, rest string) {
	parts := strings.Split(rest, "/")
	if len(parts) < 3 || parts[2] != "credentials" {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		h.handleWorkerAction(w, r, rest)
		return
	}
	namespace, pool := parts[0], parts[1]
	switch len(parts) {
	case 3: // pools/{namespace}/{pool}/credentials
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		h.handleCredentials(w, r, namespace, pool, "")
	case 4: // pools/{namespace}/{pool}/credentials/{name}
		if r.Method != http.MethodGet && r.Method != http.MethodPut && r.Method != http.MethodDelete {
			w.Header().Set("Allow", "GET, PUT, DELETE")
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if parts[3] == "" {
			writeJSONError(w, http.StatusNotFound, "not found")
			return
		}
		h.handleCredentials(w, r, namespace, pool, parts[3])
	default:
		writeJSONError(w, http.StatusNotFound, "not found")
	}
}

// handleCredentials proxies the broker's credential admin API. Reads need the fleet
// gate; PUT and DELETE additionally need update on secrets in the pool's namespace.
// The caller is authorized before the pool is resolved, so a 403 versus 404 does not
// reveal which pools are configured to someone without the fleet permission.
func (h *Handler) handleCredentials(w http.ResponseWriter, r *http.Request, namespace, pool, name string) {
	if h.managedNamespace != "" && namespace != h.managedNamespace {
		writeJSONError(w, http.StatusNotFound, "namespace not managed by this server")
		return
	}
	if !h.authorize(w, r, h.canOperate, namespace, "update workflowtasksets") {
		return
	}
	if r.Method != http.MethodGet && !h.authorize(w, r, h.canManageCredentials, namespace, "update secrets") {
		return
	}
	ep, ok := h.byKey[namespace+"/"+pool]
	if !ok {
		writeJSONError(w, http.StatusNotFound, "runner pool is not configured")
		return
	}
	h.proxyCredentials(w, r, ep, name)
}

// authorize runs one RBAC gate and writes the response itself when the caller fails it.
func (h *Handler) authorize(w http.ResponseWriter, r *http.Request, check func(context.Context, string) (bool, error), namespace, permission string) bool {
	allowed, err := check(r.Context(), namespace)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not verify operator permissions")
		return false
	}
	if !allowed {
		writeJSONError(w, http.StatusForbidden, "operator permission required ("+permission+")")
		return false
	}
	return true
}

// proxyCredentials forwards one credential request to the broker's admin API. A PUT
// body is streamed through without being buffered or logged, and only the broker's
// status and message are relayed: the broker never returns credential values.
func (h *Handler) proxyCredentials(w http.ResponseWriter, r *http.Request, ep BrokerEndpoint, name string) {
	target := ep.BaseURL + broker.AdminPathPrefix + "credentials"
	if name != "" {
		target += "/" + url.PathEscape(name)
	}
	var body io.Reader
	var limited *limitedBody
	if r.Method == http.MethodPut {
		limited = &limitedBody{Reader: http.MaxBytesReader(w, r.Body, maxCredentialRequest)}
		body = limited
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target, body)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not construct broker request")
		return
	}
	req.Header.Set("Authorization", "Bearer "+ep.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if actor := sanitizeActor(claimsSubject(r.Context())); actor != "" {
		req.Header.Set(actorHeader, actor)
	}
	res, err := ep.Client.Do(req)
	if err != nil {
		if limited != nil && limited.tooLarge.Load() {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeJSONError(w, http.StatusBadGateway, "runner broker unreachable")
		return
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxBrokerResponse+1))
	switch {
	case err != nil:
		writeJSONError(w, http.StatusBadGateway, "runner broker unreachable")
	case len(raw) > maxBrokerResponse:
		writeJSONError(w, http.StatusBadGateway, "invalid broker response")
	case res.StatusCode >= 200 && res.StatusCode < 300:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(res.StatusCode)
		_, _ = w.Write(raw)
	case res.StatusCode == http.StatusServiceUnavailable || (res.StatusCode >= 400 && res.StatusCode < 500):
		msg := strings.TrimSpace(string(raw))
		if msg == "" {
			msg = http.StatusText(res.StatusCode)
		}
		writeJSONError(w, res.StatusCode, msg)
	default:
		writeJSONError(w, http.StatusBadGateway, "runner broker unreachable")
	}
}

// limitedBody wraps a PUT body's MaxBytesReader so a body that exceeds the limit is
// reported as too large instead of as an unreachable broker. The transport reads the
// body on its own goroutine, hence the atomic flag.
type limitedBody struct {
	io.Reader
	tooLarge atomic.Bool
}

func (b *limitedBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	var limitErr *http.MaxBytesError
	if errors.As(err, &limitErr) {
		b.tooLarge.Store(true)
	}
	return n, err
}

func claimsSubject(ctx context.Context) string {
	if claims := auth.GetClaims(ctx); claims != nil {
		return claims.Subject
	}
	return ""
}

// sanitizeActor trims an actor the way the broker trims the value it stores (see
// trimMeta in runner/broker): surrounding space and control characters are dropped
// and the result is capped at 128 bytes. It also keeps the header value valid.
func sanitizeActor(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) {
			continue
		}
		if b.Len() >= maxActorBytes {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (h *Handler) handleLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	namespace := strings.TrimSpace(q.Get("namespace"))
	workflowName := strings.TrimSpace(q.Get("workflow"))
	nodeID := strings.TrimSpace(q.Get("nodeId"))
	if namespace == "" || workflowName == "" || nodeID == "" {
		writeJSONError(w, http.StatusBadRequest, "namespace, workflow, and nodeId are required")
		return
	}
	if h.managedNamespace != "" && namespace != h.managedNamespace {
		writeJSONError(w, http.StatusNotFound, "namespace not managed by this server")
		return
	}
	retry := 0
	if rawRetry := q.Get("retry"); rawRetry != "" {
		parsed, err := strconv.Atoi(rawRetry)
		if err != nil || parsed < 0 || parsed > 1000 {
			writeJSONError(w, http.StatusBadRequest, "invalid retry")
			return
		}
		retry = parsed
	}
	var grepRe *regexp.Regexp
	if rawGrep := q.Get("grep"); rawGrep != "" {
		var err error
		grepRe, err = regexp.Compile(rawGrep)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid grep expression")
			return
		}
	}

	wfClient := auth.GetWfClient(r.Context())
	if wfClient == nil {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	wf, err := wfClient.ArgoprojV1alpha1().Workflows(namespace).Get(r.Context(), workflowName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsForbidden(err) {
			writeJSONError(w, http.StatusForbidden, "forbidden")
			return
		}
		if apierrors.IsNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "workflow not found")
			return
		}
		writeJSONError(w, http.StatusBadGateway, "could not fetch workflow")
		return
	}

	node, ok := findNode(wf, nodeID)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "workflow node not found")
		return
	}
	pool, ok := resolveRunnerPool(wf, node)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "node is not a remote runner step")
		return
	}
	ep, ok := h.byKey[namespace+"/"+pool]
	if !ok {
		writeJSONError(w, http.StatusNotFound, fmt.Sprintf("no runner broker configured for %s/%s", namespace, pool))
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	displayName := node.DisplayName
	if displayName == "" {
		displayName = node.Name
	}

	var offset int64
	var pending string
	missingCount := 0

	emitLine := func(line string) {
		if grepRe != nil && !grepRe.MatchString(line) {
			return
		}
		payload, err := json.Marshal(map[string]any{
			"result": map[string]string{
				"content": line,
				"podName": displayName,
			},
		})
		if err != nil {
			return
		}
		_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
		flusher.Flush()
	}

	for {
		chunk, status, err := fetchLogChunk(r.Context(), ep, string(wf.UID), node.Name, retry, offset)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return
			}
			if status == http.StatusNotFound && !node.Completed() && missingCount < maxMissingJobRetries {
				missingCount++
				if !sleepContext(r.Context(), h.pollInterval) {
					return
				}
				continue
			}
			_, _ = fmt.Fprint(w, "event: done\ndata: {}\n\n")
			flusher.Flush()
			return
		}
		missingCount = 0

		if chunk.NextOffset < offset {
			// Attempt restarted and cleared logs; reset buffer and rewind.
			pending = ""
			offset = chunk.NextOffset
		} else {
			offset = chunk.NextOffset
		}

		if chunk.Data != "" {
			pending += chunk.Data
			for {
				idx := strings.IndexByte(pending, '\n')
				if idx == -1 {
					break
				}
				line := strings.TrimSuffix(pending[:idx], "\r")
				pending = pending[idx+1:]
				emitLine(line)
			}
		}

		if chunk.Finished {
			if pending != "" {
				emitLine(strings.TrimSuffix(pending, "\r"))
			}
			_, _ = fmt.Fprint(w, "event: done\ndata: {}\n\n")
			flusher.Flush()
			return
		}

		if !sleepContext(r.Context(), h.pollInterval) {
			return
		}
	}
}

func findNode(wf *wfv1.Workflow, nodeID string) (wfv1.NodeStatus, bool) {
	if node, ok := wf.Status.Nodes[nodeID]; ok {
		return node, true
	}
	for _, node := range wf.Status.Nodes {
		if node.Name == nodeID {
			return node, true
		}
	}
	return wfv1.NodeStatus{}, false
}

func resolveRunnerPool(wf *wfv1.Workflow, node wfv1.NodeStatus) (string, bool) {
	if node.Type != wfv1.NodeTypePlugin {
		return "", false
	}
	tmpl := findTemplateForNode(wf, node)
	if tmpl == nil || tmpl.Plugin == nil {
		return "", false
	}
	var plugins map[string]json.RawMessage
	if json.Unmarshal(tmpl.Plugin.Object.Value, &plugins) != nil {
		return "", false
	}
	raw, ok := plugins[api.PluginKey]
	if !ok {
		return "", false
	}
	var cfg struct {
		Pool string `json:"pool"`
	}
	if json.Unmarshal(raw, &cfg) != nil || cfg.Pool == "" {
		return "", false
	}
	return cfg.Pool, true
}

func findTemplateForNode(wf *wfv1.Workflow, node wfv1.NodeStatus) *wfv1.Template {
	if node.TemplateRef != nil {
		for _, stored := range wf.Status.StoredTemplates {
			if stored.Name == node.TemplateRef.Template {
				copyTmpl := stored
				return &copyTmpl
			}
		}
	}
	if node.TemplateName != "" {
		for i := range wf.Spec.Templates {
			if wf.Spec.Templates[i].Name == node.TemplateName {
				return &wf.Spec.Templates[i]
			}
		}
	}
	return nil
}

func fetchFleet(ctx context.Context, ep BrokerEndpoint) (broker.FleetSnapshot, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep.BaseURL+broker.AdminPathPrefix+"fleet", nil)
	if err != nil {
		return broker.FleetSnapshot{}, err
	}
	req.Header.Set("Authorization", "Bearer "+ep.Token)
	res, err := ep.Client.Do(req)
	if err != nil {
		return broker.FleetSnapshot{}, errors.New("runner broker unreachable")
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return broker.FleetSnapshot{}, fmt.Errorf("broker returned status %d", res.StatusCode)
	}
	var snap broker.FleetSnapshot
	if err := json.NewDecoder(io.LimitReader(res.Body, maxBrokerResponse)).Decode(&snap); err != nil {
		return broker.FleetSnapshot{}, errors.New("invalid broker response")
	}
	return snap, nil
}

func fetchLogChunk(ctx context.Context, ep BrokerEndpoint, workflowUID, node string, retry int, offset int64) (broker.LogChunkResponse, int, error) {
	q := url.Values{}
	q.Set("workflowUID", workflowUID)
	q.Set("node", node)
	q.Set("retry", strconv.Itoa(retry))
	q.Set("offset", strconv.FormatInt(offset, 10))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep.BaseURL+broker.AdminPathPrefix+"logs?"+q.Encode(), nil)
	if err != nil {
		return broker.LogChunkResponse{}, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+ep.Token)
	res, err := ep.Client.Do(req)
	if err != nil {
		return broker.LogChunkResponse{}, 0, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return broker.LogChunkResponse{}, res.StatusCode, fmt.Errorf("broker returned status %d", res.StatusCode)
	}
	var chunk broker.LogChunkResponse
	if err := json.NewDecoder(io.LimitReader(res.Body, maxBrokerResponse)).Decode(&chunk); err != nil {
		return broker.LogChunkResponse{}, res.StatusCode, err
	}
	return chunk, http.StatusOK, nil
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"message": msg})
}
