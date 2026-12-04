package broker

import (
	"context"
	"crypto/subtle"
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
}

// WorkerStatus describes an enrolled worker and its current workload.
type WorkerStatus struct {
	ID            string     `json:"id"`
	Hostname      string     `json:"hostname,omitempty"`
	Version       string     `json:"version,omitempty"`
	Flavour       string     `json:"flavour,omitempty"`
	Labels        []string   `json:"labels"`
	State         string     `json:"state"`
	Active        bool       `json:"active"`
	Draining      bool       `json:"draining"`
	EnrolledAt    time.Time  `json:"enrolledAt"`
	LastHeartbeat *time.Time `json:"lastHeartbeat,omitempty"`
	ActiveJob     *ActiveJob `json:"activeJob,omitempty"`
}

// ActiveJob describes a running or queued remote job in the broker.
type ActiveJob struct {
	ID           string     `json:"id"`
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
}

// DrainRequest toggles a worker's draining state.
type DrainRequest struct {
	Draining *bool `json:"draining,omitempty"`
}

// LogChunkResponse is returned by GET /v1/admin/logs.
type LogChunkResponse struct {
	Data       string `json:"data"`
	Offset     int64  `json:"offset"`
	NextOffset int64  `json:"nextOffset"`
	Finished   bool   `json:"finished"`
	Phase      string `json:"phase,omitempty"`
	WorkerID   string `json:"workerID,omitempty"`
}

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

func (s *Server) serveAdmin(w http.ResponseWriter, r *http.Request) {
	if s.adminToken == "" {
		http.NotFound(w, r)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.adminToken)) != 1 {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, AdminPathPrefix)
	if !ok {
		http.NotFound(w, r)
		return
	}
	switch {
	case rest == "fleet":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		snap, err := s.Fleet(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
		reply(w, http.StatusOK, snap)
	case rest == "logs":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		s.serveAdminLogs(w, r)
	case rest == "credentials" || strings.HasPrefix(rest, "credentials/"):
		s.serveAdminCredentials(w, r, strings.TrimPrefix(rest, "credentials"))
	case strings.HasPrefix(rest, "workers/"):
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		s.serveAdminWorkerAction(w, r, strings.TrimPrefix(rest, "workers/"))
	default:
		http.NotFound(w, r)
	}
}

// serveAdminCredentials serves the credential store: GET lists or reads
// metadata, PUT creates or replaces, and DELETE removes. Every method
// answers 503 while the broker runs without a key, and no response carries a
// value. rest is empty for the collection and "/{name}" for one credential.
func (s *Server) serveAdminCredentials(w http.ResponseWriter, r *http.Request, rest string) {
	if s.cipher == nil {
		writeError(w, errCredentialsUnavailable)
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
		meta, err := s.PutCredential(r.Context(), name, req.Entries, r.Header.Get(actorHeader))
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
	reply(w, http.StatusOK, chunk)
}

// Fleet returns the current workers, active/queued jobs, and pool health for this broker's scope.
func (s *Server) Fleet(ctx context.Context) (FleetSnapshot, error) {
	now := time.Now().UTC()
	snap := FleetSnapshot{
		Namespace:   s.namespace,
		Pool:        s.pool,
		Concurrency: s.concurrency,
		Workers:     []WorkerStatus{},
		ActiveJobs:  []ActiveJob{},
		ServerTime:  now,
	}

	jobRows, err := s.db.QueryContext(ctx, `SELECT id, request, capabilities, created, deadline, attempt, worker, lease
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
			id, worker string
			rawReq     []byte
			caps       pq.StringArray
			created    time.Time
			deadline   time.Time
			attempt    int
			lease      sql.NullTime
		)
		if err := jobRows.Scan(&id, &rawReq, &caps, &created, &deadline, &attempt, &worker, &lease); err != nil {
			return snap, err
		}
		var sub submission
		if err := json.Unmarshal(rawReq, &sub); err != nil {
			return snap, err
		}
		job := ActiveJob{
			ID:           id,
			WorkflowUID:  sub.Workflow.UID,
			WorkflowName: sub.Workflow.Name,
			Namespace:    sub.Workflow.Namespace,
			NodeName:     sub.Node,
			Retry:        sub.Retry,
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
		snap.ActiveJobs = append(snap.ActiveJobs, job)
	}
	if err := jobRows.Err(); err != nil {
		return snap, err
	}

	workerRows, err := s.db.QueryContext(ctx, `SELECT id, labels, active, draining, hostname, version, flavour, enrolled, last_seen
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
		if err := workerRows.Scan(&ws.ID, &labels, &ws.Active, &ws.Draining, &ws.Hostname, &ws.Version, &ws.Flavour, &enrolled, &lastSeen); err != nil {
			return snap, err
		}
		ws.Labels = []string(labels)
		if ws.Labels == nil {
			ws.Labels = []string{}
		}
		ws.EnrolledAt = enrolled.UTC()
		if lastSeen.Valid {
			t := lastSeen.Time.UTC()
			ws.LastHeartbeat = &t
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
		case "revoked":
			snap.Health.RevokedWorkers++
		}
		snap.Workers = append(snap.Workers, ws)
	}
	if err := workerRows.Err(); err != nil {
		return snap, err
	}

	snap.Health.Concurrency = s.concurrency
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
	err := s.db.QueryRowContext(ctx, `UPDATE runner_broker_workers SET draining=$3
		WHERE id=$1 AND scope=$2 AND active
		RETURNING id, labels, active, draining, hostname, version, flavour, enrolled, last_seen`, id, s.scope, draining).
		Scan(&ws.ID, &labels, &ws.Active, &ws.Draining, &ws.Hostname, &ws.Version, &ws.Flavour, &enrolled, &lastSeen)
	if errors.Is(err, sql.ErrNoRows) {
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
	ws.Labels = []string(labels)
	if ws.Labels == nil {
		ws.Labels = []string{}
	}
	ws.EnrolledAt = enrolled.UTC()
	if lastSeen.Valid {
		t := lastSeen.Time.UTC()
		ws.LastHeartbeat = &t
	}
	ws.State = computeWorkerState(ws, time.Now().UTC())
	return ws, nil
}

func (s *Server) revokeWorker(ctx context.Context, id string) (WorkerStatus, error) {
	var (
		ws       WorkerStatus
		labels   pq.StringArray
		enrolled time.Time
		lastSeen sql.NullTime
	)
	err := s.db.QueryRowContext(ctx, `UPDATE runner_broker_workers SET active=false, draining=false
		WHERE id=$1 AND scope=$2
		RETURNING id, labels, active, draining, hostname, version, flavour, enrolled, last_seen`, id, s.scope).
		Scan(&ws.ID, &labels, &ws.Active, &ws.Draining, &ws.Hostname, &ws.Version, &ws.Flavour, &enrolled, &lastSeen)
	if errors.Is(err, sql.ErrNoRows) {
		return ws, errNotFound
	}
	if err != nil {
		return ws, err
	}
	ws.Labels = []string(labels)
	if ws.Labels == nil {
		ws.Labels = []string{}
	}
	ws.EnrolledAt = enrolled.UTC()
	if lastSeen.Valid {
		t := lastSeen.Time.UTC()
		ws.LastHeartbeat = &t
	}
	ws.State = computeWorkerState(ws, time.Now().UTC())
	return ws, nil
}

// JobLogs reads remote step logs starting at byte offset for one workflow node attempt.
func (s *Server) JobLogs(ctx context.Context, workflowUID, node string, retry int, offset int64) (LogChunkResponse, error) {
	id := api.HashToken(fmt.Sprintf("%s\x00%s\x00%s\x00%d", s.scope, workflowUID, node, retry))
	var (
		chunk     []byte
		totalLen  int64
		rawResult []byte
		worker    string
	)
	err := s.db.QueryRowContext(ctx, `SELECT substring(logs FROM ($3::int + 1)), octet_length(logs), result, worker
		FROM runner_broker_jobs
		WHERE id=$1 AND scope=$2`, id, s.scope, int(offset)).
		Scan(&chunk, &totalLen, &rawResult, &worker)
	if errors.Is(err, sql.ErrNoRows) {
		return LogChunkResponse{}, errNotFound
	}
	if err != nil {
		return LogChunkResponse{}, err
	}
	nextOffset := offset + int64(len(chunk))
	if totalLen < offset {
		// A newer attempt reset logs to empty; rewind so the caller can resync.
		nextOffset = totalLen
	}
	resp := LogChunkResponse{
		Data:       string(chunk),
		Offset:     offset,
		NextOffset: nextOffset,
		Finished:   len(rawResult) > 0,
		WorkerID:   worker,
	}
	if len(rawResult) > 0 {
		var res api.Result
		if json.Unmarshal(rawResult, &res) == nil {
			resp.Phase = res.Phase
		}
	}
	return resp, nil
}
