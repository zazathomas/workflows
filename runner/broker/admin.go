package broker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/lib/pq"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

const (
	// AdminPathPrefix is the broker HTTP prefix for operator fleet management and remote log reads.
	AdminPathPrefix = "/v1/admin/"
	// workerOnlineWindow is how recently a worker must have polled or heartbeated to be considered online.
	workerOnlineWindow = 90 * time.Second
)

// FleetSnapshot is returned by GET /v1/admin/fleet.
type FleetSnapshot struct {
	Namespace   string         `json:"namespace"`
	Pool        string         `json:"pool"`
	Concurrency int            `json:"concurrency"`
	Health      PoolHealth     `json:"health"`
	Workers     []WorkerStatus `json:"workers"`
	ActiveJobs  []ActiveJob    `json:"activeJobs"`
	ServerTime  time.Time      `json:"serverTime"`
	// Scheduling is absent from a reply of a broker that predates the
	// measurements; a reader then falls back to the pool's configured values.
	Scheduling *SchedulingDiagnostics `json:"scheduling,omitempty"`
}

// PoolHealth summarizes the operational health of one broker pool.
type PoolHealth struct {
	Status          string `json:"status"`
	EnrolledWorkers int    `json:"enrolledWorkers"`
	OnlineWorkers   int    `json:"onlineWorkers"`
	DrainingWorkers int    `json:"drainingWorkers"`
	RevokedWorkers  int    `json:"revokedWorkers"`
	ActiveJobs      int    `json:"activeJobs"`
	QueuedJobs      int    `json:"queuedJobs"`
	Concurrency     int    `json:"concurrency"`
	// EffectiveCapacity is how many jobs the pool can run now: its
	// concurrency limited by the active, online, non-draining workers.
	EffectiveCapacity int `json:"effectiveCapacity"`
	// QueueAgeSeconds is the age of the oldest queued job, on the broker's
	// clock. Zero means no job is queued.
	QueueAgeSeconds float64 `json:"queueAgeSeconds"`
}

// WorkerStatus describes an enrolled worker and its current workload.
type WorkerStatus struct {
	ID       string `json:"id"`
	Hostname string `json:"hostname,omitempty"`
	api.RunnerNetwork
	PeerIP        string     `json:"peerIP,omitempty"`
	Version       string     `json:"version,omitempty"`
	Flavour       string     `json:"flavour,omitempty"`
	Labels        []string   `json:"labels"`
	State         string     `json:"state"`
	Active        bool       `json:"active"`
	Draining      bool       `json:"draining"`
	EnrolledAt    time.Time  `json:"enrolledAt"`
	LastSeen      *time.Time `json:"lastSeen,omitempty"`
	LastHeartbeat *time.Time `json:"lastHeartbeat,omitempty"`
	ActiveJob     *ActiveJob `json:"activeJob,omitempty"`
}

// ActiveJob describes a running or queued remote job in the broker.
type ActiveJob struct {
	ID           string     `json:"id"`
	ExecutionID  string     `json:"executionID,omitempty"`
	RetryPolicy  string     `json:"retryPolicy,omitempty"`
	RetryState   string     `json:"retryState,omitempty"`
	WorkflowUID  string     `json:"workflowUID"`
	WorkflowName string     `json:"workflowName"`
	Namespace    string     `json:"namespace"`
	NodeName     string     `json:"nodeName"`
	Retry        int        `json:"retry"`
	Attempt      int        `json:"attempt"`
	WorkerID     string     `json:"workerID,omitempty"`
	Capabilities []string   `json:"capabilities,omitempty"`
	CreatedAt    time.Time  `json:"createdAt"`
	Deadline     time.Time  `json:"deadline"`
	LeaseUntil   *time.Time `json:"leaseUntil,omitempty"`
	State        string     `json:"state"`
	// BlockedReason is set while the job waits for its credentials to become
	// readable again, such as during a key management outage, and RetryAt is
	// when the broker tries them next. A blocked job counts and reads as
	// queued; see docs/runner-credential-retry.md.
	BlockedReason string     `json:"blockedReason,omitempty"`
	RetryAt       *time.Time `json:"retryAt,omitempty"`
	// SchedulingReason is why a queued job is not claimable now, from the
	// bounded set in scheduling.go. A job a compatible idle worker could take
	// carries none.
	SchedulingReason string `json:"schedulingReason,omitempty"`
}

// DrainRequest toggles a worker's draining state.
type DrainRequest struct {
	Draining *bool `json:"draining,omitempty"`
}

// LogChunkResponse is returned by GET /v1/admin/logs. Data is the page as
// UTF-8 text and Raw the same bytes (base64 in JSON): Data serves readers
// that predate Raw, such as an argo-server rolling upgrade, and Raw carries
// exact bytes. Both end on a character boundary whenever more of the log is
// still to come.
type LogChunkResponse struct {
	Data       string `json:"data"`
	Raw        []byte `json:"raw,omitempty"`
	Offset     int64  `json:"offset"`
	NextOffset int64  `json:"nextOffset"`
	Finished   bool   `json:"finished"`
	Phase      string `json:"phase,omitempty"`
	WorkerID   string `json:"workerID,omitempty"`
}

// fleetCacheTTL is how long one computed snapshot serves every viewer of the
// pool; worker mutations invalidate it at once.
const fleetCacheTTL = 3 * time.Second

var errNotFound = errors.New("not found")

func trimMeta(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) {
			continue
		}
		if b.Len() >= 128 {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// adminRoute names the scope an admin route needs. The status is 0 for a
// route the method supports, 404 when no route matches and 405 when the route
// does not take the method.
func adminRoute(rest, method string) (Scope, int) {
	switch {
	case rest == "retry":
		if method != http.MethodPost {
			return "", http.StatusMethodNotAllowed
		}
		return ScopeRetryWrite, 0
	case rest == "tokens":
		switch method {
		case http.MethodPost:
			return ScopeTokensWrite, 0
		case http.MethodGet:
			return ScopeFleetRead, 0
		}
		return "", http.StatusMethodNotAllowed
	case strings.HasPrefix(rest, "tokens/"):
		if method != http.MethodDelete {
			return "", http.StatusMethodNotAllowed
		}
		return ScopeTokensWrite, 0
	case rest == "rekey":
		if method != http.MethodPost {
			return "", http.StatusMethodNotAllowed
		}
		return ScopeCredentialsWrite, 0
	case rest == "fleet", rest == "logs", rest == "health", rest == "attempts":
		if method != http.MethodGet {
			return "", http.StatusMethodNotAllowed
		}
		if rest == "logs" || rest == "attempts" {
			return ScopeLogsRead, 0
		}
		return ScopeFleetRead, 0
	case rest == "audit", strings.HasPrefix(rest, "audit/"):
		if method != http.MethodGet {
			return "", http.StatusMethodNotAllowed
		}
		if rest != "audit" && rest != "audit/events" && rest != "audit/attempts" {
			return "", http.StatusNotFound
		}
		return ScopeAuditRead, 0
	case rest == "credentials" || strings.HasPrefix(rest, "credentials/"):
		switch method {
		case http.MethodGet:
			return ScopeCredentialsRead, 0
		case http.MethodPut, http.MethodDelete:
			return ScopeCredentialsWrite, 0
		}
		return "", http.StatusMethodNotAllowed
	case strings.HasPrefix(rest, "workers/"):
		if method != http.MethodPost {
			return "", http.StatusMethodNotAllowed
		}
		return ScopeFleetWrite, 0
	}
	return "", http.StatusNotFound
}

func (s *Server) serveAdmin(w http.ResponseWriter, r *http.Request) {
	if s.admin == nil {
		http.NotFound(w, r)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, AdminPathPrefix)
	if !ok {
		http.NotFound(w, r)
		return
	}
	// Authentication precedes routing, so a request without a valid token
	// learns nothing; an authenticated request then gets 404, 405 or, when
	// its token lacks the scope the route needs, a 403 naming the scope.
	scopes, err := s.admin.Authenticate(r)
	if err != nil {
		writeAdminAuthError(w, err)
		return
	}
	// The sanitized actor and correlation travel with the request from here
	// on, so an event and a denial both read the same attribution.
	r = r.WithContext(withAuditAttribution(r.Context(), r))
	scope, status := adminRoute(rest, r.Method)
	if status == http.StatusNotFound {
		http.NotFound(w, r)
		return
	}
	if status != 0 {
		http.Error(w, "method not allowed", status)
		return
	}
	if err = scopes.require(scope); err != nil {
		// A denial is kept apart from the mutation it refused, and never
		// changes the answer the caller receives.
		s.recordDenial(r.Context(), r, scope)
		writeAdminAuthError(w, err)
		return
	}
	switch {
	case rest == "retry":
		s.serveRetry(w, r)
	case rest == "rekey":
		moved, err := s.RekeyCredentials(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
		reply(w, 200, moved)
	case rest == "tokens" || strings.HasPrefix(rest, "tokens/"):
		s.serveAdminTokens(w, r, rest)
	case rest == "fleet":
		raw, err := s.fleetJSONBytes(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
	case rest == "health":
		reply(w, http.StatusOK, s.ComponentHealth(r.Context()))
	case rest == "logs":
		s.serveAdminLogs(w, r)
	case rest == "attempts":
		s.serveNodeAttempts(w, r)
	case rest == "audit" || strings.HasPrefix(rest, "audit/"):
		s.serveAdminAudit(w, r, strings.TrimPrefix(rest, "audit"))
	case rest == "credentials" || strings.HasPrefix(rest, "credentials/"):
		s.serveAdminCredentials(w, r, strings.TrimPrefix(rest, "credentials"))
	case strings.HasPrefix(rest, "workers/"):
		s.serveAdminWorkerAction(w, r, strings.TrimPrefix(rest, "workers/"))
	default:
		http.NotFound(w, r)
	}
}

// writeAdminAuthError answers a request that failed authorization: 401 with
// WWW-Authenticate: Bearer for a missing or unknown token, 403 for a token
// without the scope.
func writeAdminAuthError(w http.ResponseWriter, err error) {
	if errors.Is(err, errForbidden) {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	w.Header().Set("WWW-Authenticate", "Bearer")
	http.Error(w, errUnauthorized.Error(), http.StatusUnauthorized)
}

// serveAdminCredentials serves the credential store: GET lists or reads
// metadata, PUT creates or replaces (entries and allowlists together), and
// DELETE removes. Every method answers 503 while the broker runs without a
// key, and no response carries a value. rest is empty for the collection
// and "/{name}" for one credential.
func (s *Server) serveAdminCredentials(w http.ResponseWriter, r *http.Request, rest string) {
	if _, err := s.credentialCipher(); err != nil {
		writeError(w, err)
		return
	}
	name := strings.TrimPrefix(rest, "/")
	if strings.Contains(name, "/") {
		http.NotFound(w, r)
		return
	}
	if name == "" {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		list, err := s.ListCredentials(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
		reply(w, http.StatusOK, list)
		return
	}
	switch r.Method {
	case http.MethodGet:
		meta, err := s.GetCredential(r.Context(), name)
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			writeError(w, err)
			return
		}
		reply(w, http.StatusOK, meta)
	case http.MethodPut:
		var req PutCredentialRequest
		if !decode(w, r, &req) {
			http.Error(w, "invalid credential request", http.StatusBadRequest)
			return
		}
		meta, err := s.PutCredential(r.Context(), name, req, r.Header.Get(actorHeader))
		if err != nil {
			writeError(w, err)
			return
		}
		reply(w, http.StatusOK, meta)
	case http.MethodDelete:
		if err := s.DeleteCredential(r.Context(), name); err != nil {
			if errors.Is(err, errNotFound) {
				http.NotFound(w, r)
				return
			}
			writeError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) serveAdminWorkerAction(w http.ResponseWriter, r *http.Request, rest string) {
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || len(parts[0]) != 34 || !strings.HasPrefix(parts[0], "r-") {
		http.NotFound(w, r)
		return
	}
	workerID, action := parts[0], parts[1]
	switch action {
	case "delete":
		if err := s.DeleteRevokedWorker(r.Context(), workerID); errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		} else if err != nil {
			writeError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case "drain":
		draining := true
		if r.Body != nil {
			var req DrainRequest
			dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
				http.Error(w, "invalid drain request", http.StatusBadRequest)
				return
			}
			if req.Draining != nil {
				draining = *req.Draining
			}
		}
		worker, err := s.setWorkerDraining(r.Context(), workerID, draining)
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			writeError(w, err)
			return
		}
		reply(w, http.StatusOK, worker)
	case "revoke":
		worker, err := s.revokeWorker(r.Context(), workerID)
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			writeError(w, err)
			return
		}
		reply(w, http.StatusOK, worker)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) serveAdminLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	workflowUID := q.Get("workflowUID")
	node := q.Get("node")
	if workflowUID == "" || node == "" {
		http.Error(w, "workflowUID and node are required", http.StatusBadRequest)
		return
	}
	retry := 0
	if rawRetry := q.Get("retry"); rawRetry != "" {
		parsed, err := strconv.Atoi(rawRetry)
		if err != nil || parsed < 0 || parsed > 1000 {
			http.Error(w, "invalid retry", http.StatusBadRequest)
			return
		}
		retry = parsed
	}
	var offset int64
	if rawOffset := q.Get("offset"); rawOffset != "" {
		parsed, err := strconv.ParseInt(rawOffset, 10, 64)
		if err != nil || parsed < 0 {
			http.Error(w, "invalid offset", http.StatusBadRequest)
			return
		}
		offset = parsed
	}
	chunk, err := s.JobLogs(r.Context(), workflowUID, node, retry, offset)
	if errors.Is(err, errNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		writeError(w, err)
		return
	}
	if q.Get("format") == "raw" {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Log-Offset", strconv.FormatInt(chunk.Offset, 10))
		w.Header().Set("X-Log-Next-Offset", strconv.FormatInt(chunk.NextOffset, 10))
		w.Header().Set("X-Log-Finished", strconv.FormatBool(chunk.Finished))
		if chunk.Phase != "" {
			w.Header().Set("X-Log-Phase", chunk.Phase)
		}
		if chunk.WorkerID != "" {
			w.Header().Set("X-Log-Worker-ID", chunk.WorkerID)
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(chunk.Raw)))
		w.WriteHeader(http.StatusOK)
		if len(chunk.Raw) > 0 {
			_, _ = w.Write(chunk.Raw)
		}
		return
	}
	reply(w, http.StatusOK, chunk)
}

type cachedFleetValue struct {
	snap FleetSnapshot
	raw  []byte
}

// Fleet returns the current workers, active/queued jobs, and pool health for
// this broker's scope. Snapshots are shared for fleetCacheTTL and deduplicated
// via singleflight so concurrent polls never stampede PostgreSQL.
func (s *Server) Fleet(ctx context.Context) (FleetSnapshot, error) {
	v, err := s.loadFleet(ctx)
	return v.snap, err
}

func (s *Server) fleetJSONBytes(ctx context.Context) ([]byte, error) {
	v, err := s.loadFleet(ctx)
	return v.raw, err
}

func (s *Server) loadFleet(ctx context.Context) (cachedFleetValue, error) {
	if v, ok := s.cachedFleet(); ok {
		return v, nil
	}
	// Detach from any single caller's short cancel so one cancelled HTTP request
	// does not abort the shared singleflight compute for other waiters.
	res, err, _ := s.fleetGroup.Do("fleet", func() (any, error) {
		if v, ok := s.cachedFleet(); ok {
			return v, nil
		}
		computeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		snap, err := s.computeFleet(computeCtx)
		if err != nil {
			return cachedFleetValue{}, err
		}
		raw, err := json.Marshal(snap)
		if err != nil {
			return cachedFleetValue{}, err
		}
		v := cachedFleetValue{snap: snap, raw: raw}
		s.fleetMu.Lock()
		s.fleetSnap = &snap
		s.fleetJSON = raw
		s.fleetExpiry = time.Now().Add(fleetCacheTTL)
		s.fleetMu.Unlock()
		return v, nil
	})
	if err != nil {
		return cachedFleetValue{}, err
	}
	return res.(cachedFleetValue), nil
}

func (s *Server) cachedFleet() (cachedFleetValue, bool) {
	s.fleetMu.Lock()
	defer s.fleetMu.Unlock()
	if s.fleetSnap == nil || !time.Now().Before(s.fleetExpiry) {
		return cachedFleetValue{}, false
	}
	return cachedFleetValue{snap: *s.fleetSnap, raw: s.fleetJSON}, true
}

// invalidateFleet drops the cached snapshot after a change the next Runner
// Fleet poll must show.
func (s *Server) invalidateFleet() {
	s.fleetMu.Lock()
	s.fleetSnap = nil
	s.fleetJSON = nil
	s.fleetMu.Unlock()
}

func (s *Server) computeFleet(ctx context.Context) (FleetSnapshot, error) {
	now := time.Now().UTC()
	snap := FleetSnapshot{
		Namespace:   s.namespace,
		Pool:        s.pool,
		Concurrency: s.concurrency,
		Workers:     []WorkerStatus{},
		ActiveJobs:  []ActiveJob{},
		ServerTime:  now,
	}

	// Only the identity of each job is projected: the request also holds
	// inline input artifacts, which a fleet view has no use for.
	jobRows, err := s.db.QueryContext(ctx, `SELECT id, coalesce(request->'workflow'->>'uid',''), coalesce(request->'workflow'->>'name',''),
		coalesce(request->'workflow'->>'namespace',''), coalesce(request->>'node',''), coalesce((request->>'retry')::int, 0),
		capabilities, created, deadline, attempt, worker, lease, blocked_reason, retry_at, execution_id, coalesce(request->>'retryPolicy','automatic'), retry_grant
		FROM runner_broker_jobs
		WHERE scope=$1 AND result IS NULL AND deadline>clock_timestamp() AND interest>clock_timestamp()
		ORDER BY created, id`, s.scope)
	if err != nil {
		return snap, err
	}
	defer func() { _ = jobRows.Close() }()

	workerActiveJob := map[string]ActiveJob{}
	for jobRows.Next() {
		var (
			id, worker     string
			uid, name, ns  string
			node           string
			caps           pq.StringArray
			created        time.Time
			deadline       time.Time
			retry, attempt int
			lease          sql.NullTime
			blocked        string
			retryAt        sql.NullTime
		)
		var execution, policy string
		var grant int
		if err := jobRows.Scan(&id, &uid, &name, &ns, &node, &retry, &caps, &created, &deadline, &attempt, &worker, &lease, &blocked, &retryAt, &execution, &policy, &grant); err != nil {
			return snap, err
		}
		job := ActiveJob{
			ID:           id,
			WorkflowUID:  uid,
			WorkflowName: name,
			Namespace:    ns,
			NodeName:     node,
			Retry:        retry,
			Attempt:      attempt,
			Capabilities: []string(caps),
			CreatedAt:    created.UTC(),
			Deadline:     deadline.UTC(),
			State:        "queued",
		}
		if lease.Valid && lease.Time.After(now) && worker != "" {
			t := lease.Time.UTC()
			job.LeaseUntil = &t
			job.WorkerID = worker
			job.State = "running"
			workerActiveJob[worker] = job
			snap.Health.ActiveJobs++
		} else {
			snap.Health.QueuedJobs++
		}
		if policy != "automatic" {
			job.ExecutionID = execution
			job.RetryPolicy = policy
		}
		if job.State == "queued" && attempt > 0 {
			job.RetryState = lostRetryState(policy, attempt, grant, false)
			if job.RetryState == reasonManualRetry {
				job.SchedulingReason = reasonManualRetry
			}
		}
		job.BlockedReason = blocked
		if retryAt.Valid {
			t := retryAt.Time.UTC()
			job.RetryAt = &t
		}
		snap.ActiveJobs = append(snap.ActiveJobs, job)
	}
	if err := jobRows.Err(); err != nil {
		return snap, err
	}

	workerRows, err := s.db.QueryContext(ctx, `SELECT id, labels, active, draining, hostname, version, flavour, enrolled, last_seen,
        coalesce(network->>'privateIP',''),coalesce(network->>'macAddress',''),coalesce(network->>'natIP',''),peer_ip
        FROM runner_broker_workers
		WHERE scope=$1
		ORDER BY active DESC, draining ASC, enrolled DESC, id ASC`, s.scope)
	if err != nil {
		return snap, err
	}
	defer func() { _ = workerRows.Close() }()

	for workerRows.Next() {
		var (
			ws       WorkerStatus
			labels   pq.StringArray
			enrolled time.Time
			lastSeen sql.NullTime
		)
		if err := workerRows.Scan(&ws.ID, &labels, &ws.Active, &ws.Draining, &ws.Hostname, &ws.Version, &ws.Flavour, &enrolled, &lastSeen, &ws.PrivateIP, &ws.MACAddress, &ws.NATIP, &ws.PeerIP); err != nil {
			return snap, err
		}
		if !ws.Active {
			snap.Health.RevokedWorkers++
			continue
		}
		ws.Labels = []string(labels)
		if ws.Labels == nil {
			ws.Labels = []string{}
		}
		ws.EnrolledAt = enrolled.UTC()
		if lastSeen.Valid {
			t := lastSeen.Time.UTC()
			ws.LastHeartbeat, ws.LastSeen = &t, &t
		}
		if job, ok := workerActiveJob[ws.ID]; ok {
			j := job
			ws.ActiveJob = &j
		}
		ws.State = computeWorkerState(ws, now)
		snap.Health.EnrolledWorkers++
		switch ws.State {
		case "online":
			snap.Health.OnlineWorkers++
		case "draining":
			snap.Health.DrainingWorkers++
		}
		snap.Workers = append(snap.Workers, ws)
	}
	if err := workerRows.Err(); err != nil {
		return snap, err
	}

	// The queue age and the reasons are evaluated after both reads, on the
	// broker's clock, so they agree with the snapshot's server time.
	evaluatedAt := time.Now().UTC()
	snap.ServerTime = evaluatedAt
	snap.Health.Concurrency = s.concurrency
	snap.Health.EffectiveCapacity = effectiveCapacity(s.concurrency, snap.Workers)
	snap.Health.QueueAgeSeconds = queueAgeSeconds(snap.ActiveJobs, evaluatedAt)
	reasons := newReasonCounts()
	for i := range snap.ActiveJobs {
		job := &snap.ActiveJobs[i]
		if job.State != "queued" {
			continue
		}
		if job.SchedulingReason == "" && job.RetryState != "retry-disabled" && job.RetryState != "attempts-exhausted" {
			job.SchedulingReason = jobSchedulingReason(*job, snap.Workers, s.concurrency, snap.Health.ActiveJobs, evaluatedAt)
		}
		if job.SchedulingReason != "" {
			reasons[job.SchedulingReason]++
		}
	}
	diagnostics := s.schedulingDiagnostics(snap.Health.ActiveJobs, reasons)
	snap.Scheduling = &diagnostics
	snap.Health.Status = computePoolHealth(snap.Health)
	return snap, nil
}

func computeWorkerState(ws WorkerStatus, now time.Time) string {
	if !ws.Active {
		return "revoked"
	}
	if ws.Draining {
		return "draining"
	}
	if ws.LastHeartbeat != nil && now.Sub(*ws.LastHeartbeat) <= workerOnlineWindow {
		return "online"
	}
	return "offline"
}

func computePoolHealth(h PoolHealth) string {
	if h.OnlineWorkers > 0 {
		return "healthy"
	}
	if h.DrainingWorkers > 0 || h.ActiveJobs > 0 {
		return "degraded"
	}
	return "offline"
}

func (s *Server) setWorkerDraining(ctx context.Context, id string, draining bool) (WorkerStatus, error) {
	var (
		ws       WorkerStatus
		labels   pq.StringArray
		enrolled time.Time
		lastSeen sql.NullTime
	)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ws, err
	}
	defer func() { _ = tx.Rollback() }()
	err = tx.QueryRowContext(ctx, `UPDATE runner_broker_workers SET draining=$3
		WHERE id=$1 AND scope=$2 AND active
		RETURNING id, labels, active, draining, hostname, version, flavour, enrolled, last_seen`, id, s.scope, draining).
		Scan(&ws.ID, &labels, &ws.Active, &ws.Draining, &ws.Hostname, &ws.Version, &ws.Flavour, &enrolled, &lastSeen)
	if errors.Is(err, sql.ErrNoRows) {
		_ = tx.Rollback()
		var exists bool
		if qErr := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runner_broker_workers WHERE id=$1 AND scope=$2)`, id, s.scope).Scan(&exists); qErr != nil {
			return ws, qErr
		}
		if exists {
			return ws, errConflict
		}
		return ws, errNotFound
	}
	if err != nil {
		return ws, err
	}
	// The state change and the event that records it commit together, so a
	// rolled-back drain leaves neither a draining worker nor a success.
	op := opWorkerResume
	if draining {
		op = opWorkerDrain
	}
	attr := auditAttributionFrom(ctx)
	if err := recordAuditEvent(ctx, tx, s.scope, auditEvent{
		operation: op, outcome: outcomeSuccess, identity: identityBrokerAdmin,
		actor: attr.actor, correlation: attr.correlation, target: id,
	}); err != nil {
		return ws, err
	}
	if err := tx.Commit(); err != nil {
		return ws, err
	}
	ws.Labels = []string(labels)
	if ws.Labels == nil {
		ws.Labels = []string{}
	}
	ws.EnrolledAt = enrolled.UTC()
	if lastSeen.Valid {
		t := lastSeen.Time.UTC()
		ws.LastHeartbeat, ws.LastSeen = &t, &t
	}
	ws.State = computeWorkerState(ws, time.Now().UTC())
	s.invalidateFleet()
	return ws, nil
}

func (s *Server) revokeWorker(ctx context.Context, id string) (WorkerStatus, error) {
	var (
		ws       WorkerStatus
		labels   pq.StringArray
		enrolled time.Time
		lastSeen sql.NullTime
	)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ws, err
	}
	defer func() { _ = tx.Rollback() }()
	err = tx.QueryRowContext(ctx, `UPDATE runner_broker_workers SET active=false, draining=false
		WHERE id=$1 AND scope=$2
		RETURNING id, labels, active, draining, hostname, version, flavour, enrolled, last_seen`, id, s.scope).
		Scan(&ws.ID, &labels, &ws.Active, &ws.Draining, &ws.Hostname, &ws.Version, &ws.Flavour, &enrolled, &lastSeen)
	if errors.Is(err, sql.ErrNoRows) {
		return ws, errNotFound
	}
	if err != nil {
		return ws, err
	}
	attr := auditAttributionFrom(ctx)
	if err := recordAuditEvent(ctx, tx, s.scope, auditEvent{
		operation: opWorkerRevoke, outcome: outcomeSuccess, identity: identityBrokerAdmin,
		actor: attr.actor, correlation: attr.correlation, target: id,
	}); err != nil {
		return ws, err
	}
	if err := tx.Commit(); err != nil {
		return ws, err
	}
	ws.Labels = []string(labels)
	if ws.Labels == nil {
		ws.Labels = []string{}
	}
	ws.EnrolledAt = enrolled.UTC()
	if lastSeen.Valid {
		t := lastSeen.Time.UTC()
		ws.LastHeartbeat, ws.LastSeen = &t, &t
	}
	ws.State = computeWorkerState(ws, time.Now().UTC())
	s.invalidateWorkerKey(id)
	s.invalidateFleet()
	return ws, nil
}

// JobLogs reads one bounded chunk of remote step logs starting at byte offset
// for one workflow node attempt. Chunks live in runner_broker_log_chunks; an
// attempt that began before that table existed falls back to the legacy
// logs column until its next chunk arrives.
func (s *Server) JobLogs(ctx context.Context, workflowUID, node string, retry int, offset int64) (LogChunkResponse, error) {
	id := api.HashToken(fmt.Sprintf("%s\x00%s\x00%s\x00%d", s.scope, workflowUID, node, retry))
	var (
		attempt  int
		result   []byte
		worker   string
		logBytes int64
	)
	// The job row is read first: a finished job's chunks all committed before
	// its result, so the tail of a finished log is never held back.
	err := s.db.QueryRowContext(ctx, `SELECT attempt, result, worker, log_bytes FROM runner_broker_jobs WHERE id=$1 AND scope=$2`, id, s.scope).
		Scan(&attempt, &result, &worker, &logBytes)
	if errors.Is(err, sql.ErrNoRows) {
		return LogChunkResponse{}, errNotFound
	}
	if err != nil {
		return LogChunkResponse{}, err
	}
	data, total, err := s.logRange(ctx, id, attempt, logBytes, offset, maxLogReadBytes)
	if err != nil {
		return LogChunkResponse{}, err
	}
	finished := len(result) > 0
	resp := logPage(offset, data, total, finished)
	resp.WorkerID = worker
	if finished {
		var res api.Result
		if json.Unmarshal(result, &res) == nil {
			resp.Phase = res.Phase
		}
	}
	return resp, nil
}

// logPage shapes one read of a job's log. More output may follow while the
// job is running, or when the page stopped at maxLogReadBytes short of a
// finished log's end; in either case a multi-byte character split at the page
// boundary is held back for the next read, so Data and Raw never end inside
// one. The last page of a finished log is delivered as it is.
func logPage(offset int64, data []byte, total int64, finished bool) LogChunkResponse {
	if !finished || offset+int64(len(data)) < total {
		data = trimIncompleteUTF8(data)
	}
	if len(data) == 0 {
		data = nil
	}
	next := offset + int64(len(data))
	if total < offset {
		// A newer attempt started with an empty log; rewind so the caller resyncs.
		next = total
	}
	return LogChunkResponse{Data: string(data), Raw: data, Offset: offset, NextOffset: next, Finished: finished}
}

// trimIncompleteUTF8 removes a trailing multi-byte sequence that a later chunk
// completes, so a chunk never ends inside a rune. At most three bytes (the
// longest sequence minus its lead byte) are held back; a complete rune, an
// invalid lead byte or stray continuation bytes are left as they are.
func trimIncompleteUTF8(data []byte) []byte {
	for n := 1; n <= 3 && n <= len(data); n++ {
		b := data[len(data)-n]
		if b&0xC0 == 0x80 {
			continue
		}
		if b&0x80 == 0 {
			return data
		}
		var size int
		switch {
		case b&0xE0 == 0xC0:
			size = 2
		case b&0xF0 == 0xE0:
			size = 3
		case b&0xF8 == 0xF0:
			size = 4
		default:
			return data
		}
		if n < size {
			return data[:len(data)-n]
		}
		return data
	}
	return data
}
