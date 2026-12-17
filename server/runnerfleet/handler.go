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
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/runner/broker"
	"github.com/argoproj/argo-workflows/v4/server/auth"
	"github.com/argoproj/argo-workflows/v4/workflow/hydrator"
)

const (
	// PathPrefix is the HTTP route prefix mounted on argo-server.
	PathPrefix = "/api/v1/extensions/runner-fleet"
	// actorHeader records who made a change in the broker's audit metadata.
	actorHeader = "X-Argo-Actor"
	// correlationHeader ties a forwarded change to the broker event it
	// produced, so an operator can follow one request across both processes.
	correlationHeader = "X-Argo-Correlation-ID"
	// maxCorrelationBytes bounds the correlation identifier the broker records.
	maxCorrelationBytes = 64
	// maxLogStreamsEnv bounds how many remote log streams one argo-server replica serves at once.
	maxLogStreamsEnv = "ARGO_SERVER_MAX_REMOTE_LOG_STREAMS"
	// DefaultMaxLogStreams is the stream cap used when maxLogStreamsEnv is unset.
	DefaultMaxLogStreams = 64
	// maxActorBytes caps the actor header the same way the broker caps the value it stores.
	maxActorBytes        = 128
	maxBrokerResponse    = 2 << 20
	maxCredentialRequest = 512 << 10
	defaultPollInterval  = time.Second
	// maxPollInterval caps the delay an idle log stream waits between two polls.
	maxPollInterval      = 5 * time.Second
	maxMissingJobRetries = 30
	// defaultFleetTimeout bounds one broker fleet request, so a slow broker delays the
	// Runner Fleet page by at most this long; fleetConcurrency brokers are asked at once.
	defaultFleetTimeout = 4 * time.Second
	defaultFleetFetches = 16
	fleetSnapCacheTTL   = 2 * time.Second
)

type cachedPoolSnapshot struct {
	snap    PoolSnapshot
	expires time.Time
}

// PoolSnapshot extends broker.FleetSnapshot with an optional connectivity error so one
// unreachable broker does not block healthy pools from rendering.
type PoolSnapshot struct {
	broker.FleetSnapshot
	// Permissions belongs to the caller of the response this snapshot is written to. The cache
	// keeps its copies without them.
	Permissions Permissions `json:"permissions"`
	Error       string      `json:"error,omitempty"`
}

// FleetResponse is returned by GET /api/v1/extensions/runner-fleet.
type FleetResponse struct {
	Configured bool           `json:"configured"`
	Pools      []PoolSnapshot `json:"pools"`
}

// Handler serves operator-scoped Runner Fleet APIs, live remote step log streams, and
// proxies credential management to each pool's broker. It shows a pool and lets the caller
// change it only as far as that caller's Kubernetes permissions on the virtual runner resources
// go, and it sends a broker a change only when that broker's entry is in managed mode. Remote
// step logs need no fleet permission: the caller's own Kubernetes access to the Workflow
// decides who reads them.
type Handler struct {
	brokers          []BrokerEndpoint
	byKey            map[string]BrokerEndpoint
	managedNamespace string
	// can answers whether the caller may run one fleet action in one namespace; see grantsIn for
	// the actions a request asks about.
	can canFunc
	// hydrator expands compressed and offloaded node status before a Workflow is read; nil
	// leaves the Workflow as fetched.
	hydrator hydrator.Interface
	// pollInterval is the delay between two log polls once the log is caught up, and
	// maxPollInterval the delay that empty polls back off to.
	pollInterval    time.Duration
	maxPollInterval time.Duration
	// logStreams admits at most cap remote log streams at a time.
	logStreams chan struct{}
	// fleetTimeout bounds each broker request made for the fleet, and fleetConcurrency
	// limits how many brokers are asked at once.
	fleetTimeout     time.Duration
	fleetConcurrency int
	fleetGroup       singleflight.Group
	fleetCacheMu     sync.RWMutex
	fleetCache       map[string]cachedPoolSnapshot
	// logHub shares one upstream broker poller across concurrent viewers of the same job.
	logHub *remoteLogHub
}

// Option tunes a Handler. The defaults suit production; the options exist so tests can
// shrink delays and limits.
type Option func(*Handler)

// WithMaxLogStreams bounds how many remote log streams the handler serves at once.
// A value of zero or less selects DefaultMaxLogStreams.
func WithMaxLogStreams(n int) Option {
	return func(h *Handler) {
		if n > 0 {
			h.logStreams = make(chan struct{}, n)
		}
	}
}

// WithPollInterval sets the delay between two log polls once the log is caught up and
// the delay that empty polls back off to. Values of zero or less are ignored.
func WithPollInterval(base, max time.Duration) Option {
	return func(h *Handler) {
		if base > 0 {
			h.pollInterval = base
		}
		if max > 0 {
			h.maxPollInterval = max
		}
	}
}

// WithFleetTimeout bounds each broker request made for the fleet.
func WithFleetTimeout(d time.Duration) Option {
	return func(h *Handler) {
		if d > 0 {
			h.fleetTimeout = d
		}
	}
}

// MaxLogStreamsFromEnv reads the per-replica cap on remote log streams.
func MaxLogStreamsFromEnv() (int, error) {
	raw := strings.TrimSpace(os.Getenv(maxLogStreamsEnv))
	if raw == "" {
		return DefaultMaxLogStreams, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer; got %q", maxLogStreamsEnv, raw)
	}
	return n, nil
}

// NewHandler constructs a Runner Fleet HTTP handler backed by the configured broker
// endpoints. The hydrator expands compressed and offloaded node status before a
// Workflow is read and may be nil.
func NewHandler(brokers []BrokerEndpoint, managedNamespace string, hydrator hydrator.Interface, opts ...Option) *Handler {
	byKey := make(map[string]BrokerEndpoint, len(brokers))
	copied := make([]BrokerEndpoint, len(brokers))
	copy(copied, brokers)
	for _, ep := range copied {
		byKey[ep.Namespace+"/"+ep.Pool] = ep
	}
	h := &Handler{
		brokers:          copied,
		byKey:            byKey,
		managedNamespace: managedNamespace,
		// auth.CanI checks the argoproj.io group, where the virtual runner resources live.
		can: func(ctx context.Context, verb, resource, namespace string) (bool, error) {
			return auth.CanI(ctx, verb, resource, namespace, "")
		},
		hydrator:         hydrator,
		pollInterval:     defaultPollInterval,
		maxPollInterval:  maxPollInterval,
		fleetTimeout:     defaultFleetTimeout,
		fleetConcurrency: defaultFleetFetches,
		logStreams:       make(chan struct{}, DefaultMaxLogStreams),
		fleetCache:       make(map[string]cachedPoolSnapshot),
		logHub:           newRemoteLogHub(),
	}
	for _, opt := range opts {
		opt(h)
	}
	return h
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
	case rest == "logs" || rest == "attempts":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		h.handleRemoteNode(w, r, rest == "attempts")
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

	// The caller's permissions are asked of the API server once per namespace for this request,
	// so pools that share a namespace cost one review per action. A pool the caller may not view
	// is left out, which tells the caller nothing about it.
	type visiblePool struct {
		ep          BrokerEndpoint
		permissions Permissions
	}
	grants := map[string]fleetGrants{}
	visible := make([]visiblePool, 0, len(candidates))
	for _, ep := range candidates {
		g, known := grants[ep.Namespace]
		if !known {
			var err error
			g, err = h.grantsIn(r.Context(), ep.Namespace)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "could not verify operator permissions")
				return
			}
			grants[ep.Namespace] = g
		}
		if g.view {
			visible = append(visible, visiblePool{ep: ep, permissions: g.permissions(ep)})
		}
	}
	if len(visible) == 0 {
		writeJSONError(w, http.StatusForbidden, "operator permission required (get "+resourceRunnerPools+")")
		return
	}

	pools := make([]PoolSnapshot, len(visible))
	// Every broker is asked at once, up to fleetConcurrency at a time, and each answer
	// lands at its pool's position so the response keeps the configured order.
	group, groupCtx := errgroup.WithContext(r.Context())
	group.SetLimit(h.fleetConcurrency)
	for i, pool := range visible {
		group.Go(func() error {
			pools[i] = h.fleetSnapshot(groupCtx, pool.ep)
			return nil
		})
	}
	// A broker that cannot be reached is reported in its own pool, not as a failed request.
	_ = group.Wait()
	for i, pool := range visible {
		// Written to the response's copy of the snapshot, never to the cached one other callers
		// share.
		pools[i].Permissions = pool.permissions
	}
	writeJSON(w, http.StatusOK, FleetResponse{Configured: true, Pools: pools})
}

func (h *Handler) invalidateFleetCache(key string) {
	h.fleetCacheMu.Lock()
	delete(h.fleetCache, key)
	h.fleetCacheMu.Unlock()
}

// fleetSnapshot fetches one pool's snapshot with a bounded wait. Concurrent
// callers share one broker fetch via singleflight, and healthy snapshots are
// cached briefly so dozens of open Runner Fleet tabs do not stampede brokers.
func (h *Handler) fleetSnapshot(ctx context.Context, ep BrokerEndpoint) PoolSnapshot {
	offline := func(reason string) PoolSnapshot {
		return PoolSnapshot{
			FleetSnapshot: broker.FleetSnapshot{
				Namespace:  ep.Namespace,
				Pool:       ep.Pool,
				Health:     broker.PoolHealth{Status: "offline"},
				Workers:    []broker.WorkerStatus{},
				ActiveJobs: []broker.ActiveJob{},
				ServerTime: time.Now().UTC(),
			},
			Error: reason,
		}
	}
	key := ep.Namespace + "/" + ep.Pool
	now := time.Now()
	h.fleetCacheMu.RLock()
	if cached, ok := h.fleetCache[key]; ok && now.Before(cached.expires) {
		h.fleetCacheMu.RUnlock()
		return cached.snap
	}
	h.fleetCacheMu.RUnlock()

	v, _, _ := h.fleetGroup.Do(key, func() (any, error) {
		h.fleetCacheMu.RLock()
		if cached, ok := h.fleetCache[key]; ok && time.Now().Before(cached.expires) {
			h.fleetCacheMu.RUnlock()
			return cached.snap, nil
		}
		h.fleetCacheMu.RUnlock()

		callCtx, cancel := context.WithTimeout(ctx, h.fleetTimeout)
		defer cancel()
		snap, err := fetchFleet(callCtx, ep)
		if err != nil {
			if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
				return offline("runner broker did not respond in time"), nil
			}
			return offline(err.Error()), nil
		}
		normalizeFleetSnapshot(&snap)
		// Older brokers include revoked identities in both workers and enrolledWorkers.
		snap.Workers = slices.DeleteFunc(snap.Workers, func(w broker.WorkerStatus) bool { return w.State == "revoked" })
		snap.Health.EnrolledWorkers = len(snap.Workers)
		ps := PoolSnapshot{FleetSnapshot: snap}
		h.fleetCacheMu.Lock()
		h.fleetCache[key] = cachedPoolSnapshot{snap: ps, expires: time.Now().Add(fleetSnapCacheTTL)}
		h.fleetCacheMu.Unlock()
		return ps, nil
	})
	return v.(PoolSnapshot)
}

// normalizeFleetSnapshot fills what a broker that predates the scheduling
// diagnostics leaves out, so an older pool still reports an age and a
// capacity. A broker that sends diagnostics states both itself, including a
// zero that means no online worker or an empty queue.
func normalizeFleetSnapshot(snap *broker.FleetSnapshot) {
	if snap.Scheduling != nil {
		return
	}
	if snap.Health.EffectiveCapacity == 0 {
		snap.Health.EffectiveCapacity = snap.Health.Concurrency
		if snap.Health.EffectiveCapacity == 0 {
			snap.Health.EffectiveCapacity = snap.Concurrency
		}
	}
	if snap.Health.QueueAgeSeconds == 0 {
		snap.Health.QueueAgeSeconds = oldestQueueAge(snap.ActiveJobs, snap.ServerTime)
	}
}

// oldestQueueAge is the age of the oldest queued job at reference, or zero
// when no job is queued or the timestamps cannot be read.
func oldestQueueAge(jobs []broker.ActiveJob, reference time.Time) float64 {
	now := reference
	if now.IsZero() {
		now = time.Now()
	}
	var oldest time.Time
	for _, job := range jobs {
		if job.State != "queued" || job.CreatedAt.IsZero() {
			continue
		}
		if oldest.IsZero() || job.CreatedAt.Before(oldest) {
			oldest = job.CreatedAt
		}
	}
	if oldest.IsZero() || now.Before(oldest) {
		return 0
	}
	return now.Sub(oldest).Seconds()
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
	// The request is validated first, so a malformed ID fails fast with 400. The caller is
	// then authorized in the path's namespace before the pool is resolved, as on the credential
	// routes: a 403 versus 404 would otherwise reveal which pools exist to someone without
	// the permission.
	if !h.authorize(w, r, "update", resourceRunnerPools, namespace) {
		return
	}
	ep, ok := h.byKey[namespace+"/"+pool]
	if !ok {
		writeJSONError(w, http.StatusNotFound, "runner pool is not configured")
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
	req, err := ep.adminRequest(r.Context(), http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		writeBrokerRequestError(w, err)
		return
	}
	forwardAttribution(req, r)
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
		writeBrokerError(w, res.StatusCode, raw)
		return
	}
	h.invalidateFleetCache(namespace + "/" + pool)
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

// handleCredentials proxies the broker's credential admin API. Listing and reading need `get`
// on runnercredentials in the pool's namespace, and a write needs `update` on it. The caller
// is authorized in the path's namespace before the pool is resolved, so a 403 versus 404 does
// not reveal which pools are configured to someone without the permission.
func (h *Handler) handleCredentials(w http.ResponseWriter, r *http.Request, namespace, pool, name string) {
	if h.managedNamespace != "" && namespace != h.managedNamespace {
		writeJSONError(w, http.StatusNotFound, "namespace not managed by this server")
		return
	}
	verb := "get"
	if r.Method != http.MethodGet {
		verb = "update"
	}
	if !h.authorize(w, r, verb, resourceRunnerCredentials, namespace) {
		return
	}
	ep, ok := h.byKey[namespace+"/"+pool]
	if !ok {
		writeJSONError(w, http.StatusNotFound, "runner pool is not configured")
		return
	}
	h.proxyCredentials(w, r, ep, name)
}

// authorize runs the review for one fleet action in namespace and writes the response itself
// when the caller lacks it. The message names the virtual resource, so an operator can grant
// the one permission that is missing.
func (h *Handler) authorize(w http.ResponseWriter, r *http.Request, verb, resource, namespace string) bool {
	allowed, err := h.can(r.Context(), verb, resource, namespace)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not verify operator permissions")
		return false
	}
	if !allowed {
		writeJSONError(w, http.StatusForbidden, "operator permission required ("+verb+" "+resource+")")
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
	req, err := ep.adminRequest(r.Context(), r.Method, target, body)
	if err != nil {
		writeBrokerRequestError(w, err)
		return
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	forwardAttribution(req, r)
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
	default:
		writeBrokerError(w, res.StatusCode, raw)
	}
}

// writeBrokerRequestError answers a change that never left argo-server, because the pool's
// broker entry forbids it or has no token for it. A read-only broker is a deployment choice, so
// the refusal is safe to state; a managed broker without its write token cannot come from a
// parsed configuration.
func writeBrokerRequestError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errReadOnly):
		writeJSONError(w, http.StatusForbidden, errReadOnly.Error())
	case errors.Is(err, errNoWriteToken):
		writeJSONError(w, http.StatusInternalServerError, errNoWriteToken.Error())
	default:
		writeJSONError(w, http.StatusInternalServerError, "could not construct broker request")
	}
}

// writeBrokerError relays a failed broker admin reply to the caller. The broker never
// authenticates the caller, so a 401 or 403 means argo-server's own admin token was
// rejected or lacks the scope for the call: both become a 502 that names the cause
// without the broker's body, as a 401 passed through would send the UI to the login
// page. 5xx replies other than 503 are hidden the same way, since they describe an
// upstream fault rather than anything the caller did.
func writeBrokerError(w http.ResponseWriter, status int, body []byte) {
	msg := strings.TrimSpace(string(body))
	if reason, refused := brokerRefusal(status); refused {
		status, msg = http.StatusBadGateway, reason
	} else if status >= 500 && status != http.StatusServiceUnavailable {
		status, msg = http.StatusBadGateway, "runner broker unreachable"
	}
	if msg == "" {
		msg = http.StatusText(status)
	}
	writeJSONError(w, status, msg)
}

// brokerRefusal explains a 401 or 403 from the broker. The broker authenticates only
// argo-server's admin token, never the caller, so either status is a server-side token
// problem; refused is false for every other status.
func brokerRefusal(status int) (reason string, refused bool) {
	switch status {
	case http.StatusUnauthorized:
		return "runner broker rejected the admin token configured on this server", true
	case http.StatusForbidden:
		return "the admin token configured on this server is not allowed to do that on the runner broker", true
	}
	return "", false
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

// forwardAttribution adds the caller's sanitized identity and a correlation
// identifier to a request that changes broker state. The broker records both
// and nothing else from the incoming request: no body, header or credential.
func forwardAttribution(req, r *http.Request) {
	if actor := sanitizeActor(claimsSubject(r.Context())); actor != "" {
		req.Header.Set(actorHeader, actor)
	}
	req.Header.Set(correlationHeader, correlationFor(r))
}

// correlationFor keeps a caller's bounded identifier, so a request can be
// followed from the caller's tooling, and otherwise names one for this request.
func correlationFor(r *http.Request) string {
	if v := sanitizeCorrelation(r.Header.Get(correlationHeader)); v != "" {
		return v
	}
	return "srv-" + api.RandomHex(8)
}

// sanitizeCorrelation accepts letters, digits, dots, dashes, underscores and
// colons only. A malformed value is replaced rather than truncated.
func sanitizeCorrelation(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > maxCorrelationBytes {
		return ""
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '-', r == '_', r == ':':
		default:
			return ""
		}
	}
	return s
}

func (h *Handler) handleRemoteNode(w http.ResponseWriter, r *http.Request, history bool) {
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

	// Refuse the stream before any Kubernetes or broker call when this replica is already
	// serving its cap.
	select {
	case h.logStreams <- struct{}{}:
		defer func() { <-h.logStreams }()
	default:
		w.Header().Set("Retry-After", "5")
		writeJSONError(w, http.StatusTooManyRequests, "too many remote log streams are open on this server, retry shortly")
		return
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
	// The controller compresses large node status and offloads what is still too big;
	// the node only exists in the Workflow once either has been expanded.
	if h.hydrator != nil {
		if err := h.hydrator.Hydrate(r.Context(), wf); err != nil {
			writeJSONError(w, http.StatusBadGateway, "could not read workflow node status")
			return
		}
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

	if history {
		if wf.UID == "" || string(wf.UID) != q.Get("uid") {
			writeJSONError(w, http.StatusConflict, "workflow identity changed")
			return
		}
		serveNodeAttempts(w, r.Context(), ep, string(wf.UID), node.Name)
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

	// pending holds the bytes of the line being assembled. Lines are cut on the newline
	// byte, which can never occur inside a multi-byte UTF-8 sequence, so a character split
	// across two polls is written whole once its remaining bytes arrive.
	var (
		pending []byte
		gen     uint64
		pos     int64
	)

	emitLine := func(line []byte) bool {
		if grepRe != nil && !grepRe.Match(line) {
			return false
		}
		payload, err := json.Marshal(map[string]any{
			"result": map[string]string{
				"content": string(line),
				"podName": displayName,
			},
		})
		if err != nil {
			return false
		}
		_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
		return true
	}

	stream, unsubscribe := h.logHub.subscribe(ep, string(wf.UID), node.Name, retry, node.Completed(), h.pollInterval, h.maxPollInterval)
	defer unsubscribe()

	for {
		data, nextGen, nextPos, rewound, done, waitCh := stream.snapshot(gen, pos)
		gen, pos = nextGen, nextPos
		if rewound {
			pending = nil
		}
		wrote := false
		if len(data) > 0 {
			pending = append(pending, data...)
			for {
				idx := bytes.IndexByte(pending, '\n')
				if idx == -1 {
					break
				}
				line := bytes.TrimSuffix(pending[:idx], []byte("\r"))
				pending = pending[idx+1:]
				if emitLine(line) {
					wrote = true
				}
			}
		}
		if done {
			if len(pending) > 0 {
				emitLine(bytes.TrimSuffix(pending, []byte("\r")))
			}
			_, _ = fmt.Fprint(w, "event: done\ndata: {}\n\n")
			flusher.Flush()
			return
		}
		if wrote {
			// Flush once per batch of lines rather than per line.
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
			return
		case <-waitCh:
		}
	}
}

// chunkBytes returns one log page as the exact bytes the runner wrote. Current brokers
// send them in Raw; Data is the same bytes as text for older readers and is all a broker
// predating Raw sends.
func chunkBytes(chunk broker.LogChunkResponse) []byte {
	if len(chunk.Raw) > 0 {
		return chunk.Raw
	}
	return []byte(chunk.Data)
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

// BlockedRuns returns only workflow identities for the server's background
// notification observer. The observer verifies each UID and controller instance
// in Kubernetes before recording a delivery.
func (ep BrokerEndpoint) BlockedRuns(ctx context.Context) (map[string]string, error) {
	snapshot, err := fetchFleet(ctx, ep)
	if err != nil {
		return nil, err
	}
	if snapshot.Namespace != ep.Namespace || snapshot.Pool != ep.Pool {
		return nil, errors.New("broker scope mismatch")
	}
	runs := map[string]string{}
	for _, job := range snapshot.ActiveJobs {
		if job.Namespace == ep.Namespace && job.State == "queued" && (job.SchedulingReason != "" || job.BlockedReason != "") && job.WorkflowUID != "" {
			runs[job.WorkflowName] = job.WorkflowUID
		}
	}
	return runs, nil
}

func fetchFleet(ctx context.Context, ep BrokerEndpoint) (broker.FleetSnapshot, error) {
	req, err := ep.adminRequest(ctx, http.MethodGet, ep.BaseURL+broker.AdminPathPrefix+"fleet", nil)
	if err != nil {
		return broker.FleetSnapshot{}, err
	}
	res, err := ep.Client.Do(req)
	if err != nil {
		return broker.FleetSnapshot{}, errors.New("runner broker unreachable")
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		if reason, refused := brokerRefusal(res.StatusCode); refused {
			return broker.FleetSnapshot{}, errors.New(reason)
		}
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
	q.Set("format", "raw")
	req, err := ep.adminRequest(ctx, http.MethodGet, ep.BaseURL+broker.AdminPathPrefix+"logs?"+q.Encode(), nil)
	if err != nil {
		return broker.LogChunkResponse{}, 0, err
	}
	res, err := ep.Client.Do(req)
	if err != nil {
		return broker.LogChunkResponse{}, 0, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return broker.LogChunkResponse{}, res.StatusCode, fmt.Errorf("broker returned status %d", res.StatusCode)
	}
	if strings.HasPrefix(res.Header.Get("Content-Type"), "application/octet-stream") {
		raw, err := io.ReadAll(io.LimitReader(res.Body, maxBrokerResponse))
		if err != nil {
			return broker.LogChunkResponse{}, res.StatusCode, err
		}
		off, _ := strconv.ParseInt(res.Header.Get("X-Log-Offset"), 10, 64)
		nextOff, err := strconv.ParseInt(res.Header.Get("X-Log-Next-Offset"), 10, 64)
		if err != nil {
			nextOff = offset + int64(len(raw))
		}
		finished, _ := strconv.ParseBool(res.Header.Get("X-Log-Finished"))
		return broker.LogChunkResponse{
			Raw:        raw,
			Offset:     off,
			NextOffset: nextOff,
			Finished:   finished,
			Phase:      res.Header.Get("X-Log-Phase"),
			WorkerID:   res.Header.Get("X-Log-Worker-ID"),
		}, http.StatusOK, nil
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
