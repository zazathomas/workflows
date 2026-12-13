package broker

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/lib/pq"
	"golang.org/x/sync/singleflight"
	"golang.org/x/time/rate"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

const (
	SubmitPath      = "/v1/plugin/submit"
	maxRequest      = 2 << 20
	maxConcurrency  = 4096
	workerKeyTTL    = 10 * time.Second
	workerKeyMaxCap = 4096
)

var pgArray = pq.Array

type cachedWorkerKey struct {
	key     ed25519.PublicKey
	expires time.Time
}

type Config struct {
	Namespace   string
	Pool        string
	PluginToken string
	// Admin authenticates the admin API; nil disables it.
	Admin *AdminAuthorizer
	// CredentialKeys holds the local keys that seal the credential store
	// (AES-256-GCM) and open the rows that name them. A broker without any
	// key and without CredentialKMS serves no credentials and fails jobs that
	// request them.
	CredentialKeys *Keyring
	// CredentialKMS switches writes to envelope encryption under this wrapper,
	// which must also be set to read the rows it sealed.
	CredentialKMS KeyWrapper
	// Identity enables opt-in verification of every plugin submission against
	// an external issuer. Nil keeps the legacy behaviour (no external check).
	Identity    *IdentityConfig
	Concurrency int
	// InterestSeconds is how long after Argo's last poll a remote step may
	// run before the broker fails it. Zero or less selects
	// DefaultInterestSeconds.
	InterestSeconds int
	// MaxQueued caps the number of unfinished jobs in this pool. Zero or less
	// selects defaultMaxQueued.
	MaxQueued int
	// MaxClaimWaiters caps concurrent /claim long-poll waiters. Zero or less
	// selects defaultMaxClaimWaiters.
	MaxClaimWaiters int
	// RetentionHours prunes finished jobs older than this many hours during
	// Maintain. Zero disables pruning.
	RetentionHours int
	// AuditRetentionDays retains administrative events and attempt metadata
	// for this many days during Maintain. Zero or less selects
	// DefaultAuditRetentionDays. It is independent of RetentionHours.
	AuditRetentionDays int
}

// Server is one broker pool. The credential cipher is nil when the broker
// runs without a key.
type Server struct {
	db                                  *sql.DB
	auditSink                           auditWriter
	scope, namespace, pool, pluginToken string
	notifyChannel                       string
	admin                               *AdminAuthorizer
	cipher                              atomic.Pointer[credentialCipher]
	identity                            *IdentityVerifier
	scheduling                          schedulingCounters
	concurrency                         int
	interestSeconds                     int
	maxQueued                           int
	retentionHours                      int
	auditRetentionDays                  int
	slots                               chan struct{}
	claimSlots                          chan struct{}
	adminSlots                          chan struct{}
	enrolSlots                          chan struct{}
	enrolLimit                          *rate.Limiter
	fleetMu                             sync.Mutex
	fleetSnap                           *FleetSnapshot
	fleetJSON                           []byte
	fleetExpiry                         time.Time
	fleetGroup                          singleflight.Group
	healthMu                            sync.Mutex
	healthSnap                          *ComponentHealthReport
	healthExpiry                        time.Time
	healthGroup                         singleflight.Group
	workMu                              sync.Mutex
	workCh                              chan struct{}
	keyMu                               sync.RWMutex
	workerKeys                          map[string]cachedWorkerKey
}

func NewServer(db *sql.DB, cfg Config) (*Server, error) {
	if db == nil || len(validation.IsDNS1123Label(cfg.Namespace)) != 0 || len(validation.IsDNS1123Label(cfg.Pool)) != 0 || !validCredential(cfg.PluginToken) || cfg.Concurrency < 1 || cfg.Concurrency > maxConcurrency {
		return nil, fmt.Errorf("broker requires a database, DNS-label namespace and pool, random plugin token and concurrency between 1 and %d", maxConcurrency)
	}
	maxQ := cfg.MaxQueued
	if maxQ <= 0 {
		maxQ = defaultMaxQueued
	}
	claimWaiters := cfg.MaxClaimWaiters
	if claimWaiters <= 0 {
		claimWaiters = defaultMaxClaimWaiters
	}
	scope := cfg.Namespace + "/" + cfg.Pool
	auditDays := cfg.AuditRetentionDays
	if auditDays <= 0 {
		auditDays = DefaultAuditRetentionDays
	}
	s := &Server{
		db:                 db,
		auditSink:          auditSinkFor(db),
		scope:              scope,
		namespace:          cfg.Namespace,
		pool:               cfg.Pool,
		notifyChannel:      "runner_broker_work_" + api.HashToken(scope)[:16],
		pluginToken:        cfg.PluginToken,
		admin:              cfg.Admin,
		concurrency:        cfg.Concurrency,
		interestSeconds:    interestSeconds(cfg.InterestSeconds),
		maxQueued:          maxQ,
		retentionHours:     max(cfg.RetentionHours, 0),
		auditRetentionDays: auditDays,
		slots:              make(chan struct{}, 128),
		claimSlots:         make(chan struct{}, claimWaiters),
		// Admin requests (fleet views and log tails) have their own slots, so
		// viewers can never crowd out worker heartbeats, claims and results.
		adminSlots: make(chan struct{}, 64),
		enrolSlots: make(chan struct{}, 16),
		enrolLimit: rate.NewLimiter(rate.Limit(4), 16),
		workCh:     make(chan struct{}),
		workerKeys: make(map[string]cachedWorkerKey),
	}
	if err := s.installCipher(cfg.CredentialKeys, cfg.CredentialKMS); err != nil {
		return nil, err
	}
	if cfg.Identity != nil {
		verifier, err := NewIdentityVerifier(*cfg.Identity)
		if err != nil {
			return nil, err
		}
		s.identity = verifier
	}
	return s, nil
}

// workWaitChan returns the current wakeup channel for idle /claim waiters.
func (s *Server) workWaitChan() <-chan struct{} {
	s.workMu.Lock()
	ch := s.workCh
	s.workMu.Unlock()
	return ch
}

// notifyWork wakes all local /claim waiters immediately.
func (s *Server) notifyWork() {
	s.workMu.Lock()
	close(s.workCh)
	s.workCh = make(chan struct{})
	s.workMu.Unlock()
}

// notifyWorkCluster wakes local /claim waiters and broadcasts a PostgreSQL
// NOTIFY so peer broker replicas wake their idle workers too.
func (s *Server) notifyWorkCluster(ctx context.Context) {
	s.notifyWork()
	if s.db != nil {
		_, _ = s.db.ExecContext(ctx, `SELECT pg_notify($1, '')`, s.notifyChannel)
	}
}

// StartNotifier subscribes to PostgreSQL LISTEN/NOTIFY for this pool so
// multi-replica brokers wake idle /claim waiters as soon as another replica
// inserts a job or frees a concurrency slot. It stops when ctx is cancelled.
func (s *Server) StartNotifier(ctx context.Context, dsn string) {
	if dsn == "" {
		return
	}
	listener := pq.NewListener(dsn, time.Second, 30*time.Second, nil)
	if err := listener.Listen(s.notifyChannel); err != nil {
		_ = listener.Close()
		return
	}
	go func() {
		defer func() { _ = listener.Close() }()
		for {
			select {
			case <-ctx.Done():
				return
			case n, ok := <-listener.Notify:
				if !ok {
					return
				}
				if n != nil {
					s.notifyWork()
				}
			}
		}
	}()
}

func (s *Server) invalidateWorkerKey(id string) {
	s.keyMu.Lock()
	delete(s.workerKeys, id)
	s.keyMu.Unlock()
}

func (s *Server) lookupWorkerKey(ctx context.Context, id string, skipCache bool) (ed25519.PublicKey, error) {
	now := time.Now()
	if !skipCache {
		s.keyMu.RLock()
		entry, ok := s.workerKeys[id]
		s.keyMu.RUnlock()
		if ok && now.Before(entry.expires) {
			return entry.key, nil
		}
	}
	var key []byte
	err := s.db.QueryRowContext(ctx, `SELECT key FROM runner_broker_workers WHERE id=$1 AND scope=$2 AND active`, id, s.scope).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && len(key) != ed25519.PublicKeySize) {
		s.invalidateWorkerKey(id)
		return nil, errProof
	}
	if err != nil {
		return nil, err
	}
	pub := ed25519.PublicKey(key)
	s.keyMu.Lock()
	if len(s.workerKeys) >= workerKeyMaxCap {
		for k, v := range s.workerKeys {
			if !now.Before(v.expires) {
				delete(s.workerKeys, k)
			}
		}
		if len(s.workerKeys) >= workerKeyMaxCap {
			clear(s.workerKeys)
		}
	}
	s.workerKeys[id] = cachedWorkerKey{key: pub, expires: now.Add(workerKeyTTL)}
	s.keyMu.Unlock()
	return pub, nil
}

// installCipher builds the credential cipher from the keyring and the KMS
// wrapper, and stores it. Both may be nil, which disables the credential store.
func (s *Server) installCipher(keys *Keyring, kms KeyWrapper) error {
	if keys == nil && kms == nil {
		s.cipher.Store(nil)
		return nil
	}
	c, err := newCredentialCipher(s.scope, keys, kms)
	if err != nil {
		return err
	}
	// The cipher reports remote wrap and unwrap latency to this pool's
	// scheduling counters; a keyring reload keeps the same counters.
	c.scheduling = &s.scheduling
	s.cipher.Store(c)
	return nil
}

// ReloadCredentialKeys swaps the keyring the broker seals credentials with,
// keeping the KMS wrapper: the broker's half of an online key rotation, once
// the keyring file names the new current key. A failure leaves the current
// cipher in place.
func (s *Server) ReloadCredentialKeys(keys *Keyring) error {
	if keys == nil {
		return ErrCredentialKey
	}
	return s.installCipher(keys, s.kms())
}

func interestSeconds(configured int) int {
	if configured <= 0 {
		return DefaultInterestSeconds
	}
	return configured
}

func validCredential(token string) bool {
	return len(token) >= 32 && len(token) <= 128 && !strings.ContainsAny(token, " \t\r\n\x00")
}

// Mint provisions a single-use token for this broker's pool.
func (s *Server) Mint(ctx context.Context, ttl time.Duration) (string, error) {
	if ttl < time.Second || ttl > time.Hour {
		return "", errors.New("join token TTL must be between one second and one hour")
	}
	token := "ajt_" + api.RandomHex(32)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.lock(ctx, tx); err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM runner_broker_tokens WHERE scope=$1 AND expires<=clock_timestamp()`, s.scope); err != nil {
		return "", err
	}
	var outstanding int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM runner_broker_tokens WHERE scope=$1`, s.scope).Scan(&outstanding); err != nil {
		return "", err
	}
	if outstanding >= 256 {
		return "", errCapacity
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO runner_broker_tokens(hash,scope,expires) VALUES($1,$2,clock_timestamp()+make_interval(secs=>$3))`, api.HashToken(token), s.scope, ttl.Seconds()); err != nil {
		return "", err
	}
	attr := auditAttributionFrom(ctx)
	if err = recordAuditEvent(ctx, tx, s.scope, auditEvent{
		operation: opTokenMint, outcome: outcomeSuccess, identity: identityBrokerAdmin,
		actor: attr.actor, correlation: attr.correlation, target: api.HashToken(token),
	}); err != nil {
		return "", err
	}
	return token, tx.Commit()
}

func (s *Server) Revoke(ctx context.Context, id string) error {
	_, err := s.revokeWorker(ctx, id)
	return err
}

// Drain marks an active worker as draining (or resumes it when draining is false).
// Draining workers cannot claim new jobs but may finish their current attempt.
func (s *Server) Drain(ctx context.Context, id string, draining bool) error {
	_, err := s.setWorkerDraining(ctx, id, draining)
	return err
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path == api.APIPathPrefix+"/enrol" {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", 405)
			return
		}
		if !s.enrolLimit.Allow() {
			http.Error(w, "enrollment rate limit exceeded", 429)
			return
		}
		select {
		case s.enrolSlots <- struct{}{}:
			defer func() { <-s.enrolSlots }()
		default:
			http.Error(w, "broker busy", 429)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		s.enrol(w, r.WithContext(ctx))
		return
	}
	if strings.HasPrefix(r.URL.Path, AdminPathPrefix) {
		select {
		case s.adminSlots <- struct{}{}:
			defer func() { <-s.adminSlots }()
		default:
			http.Error(w, "broker busy", 429)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		s.serveAdmin(w, r.WithContext(ctx))
		return
	}
	// Long-polling /claim requests use their own claimSlots semaphore so
	// hundreds of idle workers never consume active-request slots needed by
	// heartbeats, results, logs, and plugin submits.
	if r.URL.Path == api.APIPathPrefix+"/claim" {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", 405)
			return
		}
		select {
		case s.claimSlots <- struct{}{}:
			defer func() { <-s.claimSlots }()
		default:
			writeError(w, errCapacity)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		r = r.WithContext(ctx)
		worker, raw, err := s.authenticate(w, r)
		if err != nil {
			writeError(w, err)
			return
		}
		if err := s.recordClaim(ctx, worker, raw, r.RemoteAddr); err != nil {
			writeError(w, err)
			return
		}
		// Wait on push notifications from submit/complete/LISTEN instead of
		// polling PostgreSQL every second while idle.
		deadline := time.NewTimer(4 * time.Second)
		defer deadline.Stop()
		for {
			waitCh := s.workWaitChan()
			job, err := s.claim(ctx, worker)
			if err != nil {
				writeError(w, err)
				return
			}
			if job != nil {
				reply(w, 200, api.ClaimResponse{Job: job})
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-deadline.C:
				reply(w, 200, api.ClaimResponse{})
				return
			case <-waitCh:
			}
		}
	}
	// Bound required-identity polling separately: an issuer outage must not
	// crowd out worker heartbeats, logs or results.
	slots := s.slots
	if r.URL.Path == SubmitPath && s.identity != nil {
		slots = s.identity.slots
	}
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		if s.identity != nil && r.URL.Path == SubmitPath {
			s.identity.stats.busy.Add(1)
		}
		http.Error(w, "broker busy", 429)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	if r.URL.Path == SubmitPath {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", 405)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.pluginToken)) != 1 {
			http.Error(w, "forbidden", 403)
			return
		}
		var in submission
		// The raw body is kept so the identity assertion binds the exact bytes
		// validation accepted before any queue state changes.
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequest))
		if err != nil || !decodeBody(body, &in) {
			http.Error(w, "invalid or unsupported remote step", 400)
			return
		}
		// A validation failure names the rule broken (never a submitted value)
		// so the template author can fix it from the node message alone.
		if err := s.validate(in); err != nil {
			writeError(w, err)
			return
		}
		// Verification happens after the bearer and shape checks and before
		// any insert, refresh or expiry: a rejected assertion leaves the queue
		// untouched and never falls back to unverified operation.
		if err := s.verifyIdentity(ctx, body, in); err != nil {
			writeError(w, err)
			return
		}
		out, err := s.submit(ctx, in)
		if err != nil {
			writeError(w, err)
			return
		}
		reply(w, 200, out)
		return
	}
	endpoint, ok := strings.CutPrefix(r.URL.Path, api.APIPathPrefix)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if (endpoint == api.ArtifactInputPath && r.Method != http.MethodGet) || (endpoint != api.ArtifactInputPath && r.Method != http.MethodPost) {
		http.Error(w, "method not allowed", 405)
		return
	}
	worker, raw, err := s.authenticate(w, r)
	if err != nil {
		writeError(w, err)
		return
	}
	switch endpoint {
	case "/heartbeat":
		var in api.HeartbeatRequest
		if json.Unmarshal(raw, &in) != nil || !validJobCredential(in.JobID, in.Token) {
			http.Error(w, "invalid heartbeat", 400)
			return
		}
		if err := s.touchWorker(ctx, worker); err != nil {
			writeError(w, err)
			return
		}
		active, err := s.heartbeat(ctx, worker, in)
		if err != nil {
			writeError(w, err)
			return
		}
		reply(w, 200, api.HeartbeatResponse{Continue: active})
	case "/result":
		var in api.ResultRequest
		if json.Unmarshal(raw, &in) != nil || !validJobCredential(in.JobID, in.Token) || in.Result.Validate() != nil {
			http.Error(w, "invalid result", 400)
			return
		}
		if err := s.complete(ctx, worker, in); err != nil {
			// A stale completion is discarded. A cancelled attempt must not stop the worker's claim loop.
			if !errors.Is(err, errConflict) {
				writeError(w, err)
				return
			}
		}
		w.WriteHeader(204)
	case "/update":
		if err := s.updateMetadata(ctx, worker, raw); err != nil {
			writeError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case "/rotate":
		var in api.RotateRequest
		if json.Unmarshal(raw, &in) != nil {
			http.Error(w, "invalid rotation", 400)
			return
		}
		key, err := verifyRotation(worker, in, time.Now())
		if errors.Is(err, errInvalidRotation) {
			http.Error(w, err.Error(), 400)
			return
		}
		if err != nil {
			writeError(w, err)
			return
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			writeError(w, err)
			return
		}
		defer func() { _ = tx.Rollback() }()
		res, err := tx.ExecContext(ctx, `UPDATE runner_broker_workers SET key=$3 WHERE id=$1 AND scope=$2 AND active`, worker, s.scope, []byte(key))
		if err != nil {
			var pqErr *pq.Error
			if errors.As(err, &pqErr) && pqErr.Code == "23505" {
				writeError(w, errConflict)
				return
			}
			writeError(w, err)
			return
		}
		if n, err := res.RowsAffected(); err != nil {
			writeError(w, err)
			return
		} else if n != 1 {
			writeError(w, errProof)
			return
		}
		if err := recordAuditEvent(ctx, tx, s.scope, auditEvent{
			operation: opWorkerRotate, outcome: outcomeSuccess, identity: identityWorker,
			target: worker, correlation: api.RandomHex(16),
		}); err != nil {
			writeError(w, err)
			return
		}
		if err := tx.Commit(); err != nil {
			writeError(w, err)
			return
		}
		s.invalidateWorkerKey(worker)
		w.WriteHeader(204)
	case api.LogsEndpoint, api.ArtifactInputPath, api.ArtifactOutputPath:
		s.transfer(w, r, worker, endpoint, raw)
	default:
		http.NotFound(w, r)
	}
}

// validationError names the submission rule that failed. It carries field and
// artifact names and numeric limits only, never a submitted value: the plugin
// copies it into the workflow node message, which anyone with access to the
// Workflow can read.
type validationError struct{ msg string }

func (e validationError) Error() string { return e.msg }

func invalidf(format string, args ...any) error {
	return validationError{fmt.Sprintf(format, args...)}
}

func (s *Server) validate(in submission) error {
	n := in.Workflow
	switch {
	case n.Namespace != s.namespace:
		return invalidf("workflow namespace must be %q", s.namespace)
	case len(validation.IsDNS1123Subdomain(n.Name)) != 0:
		return validationError{"workflow name must be a DNS subdomain"}
	case len(n.UID) == 0 || len(n.UID) > 128 || strings.ContainsRune(n.UID, 0):
		return validationError{"workflow UID must be 1 to 128 bytes without NUL"}
	case len(in.Node) == 0 || len(in.Node) > 1024 || strings.ContainsRune(in.Node, 0):
		return validationError{"node must be 1 to 1024 bytes without NUL"}
	case in.Node != n.Name && !strings.HasPrefix(in.Node, n.Name+".") && !strings.HasPrefix(in.Node, n.Name+"["):
		return validationError{"node must be the workflow name or a child of it"}
	case !in.validRetry():
		return validationError{"invalid retry policy or operation key; manual and none require Argo retries disabled"}
	case s.identity != nil && in.OperationKey == "":
		return validationError{"operationKey is required when identity verification is enabled"}
	case in.Retry < 0 || in.Retry > 1000:
		return validationError{"retry must be between 0 and 1000"}
	case in.TimeoutSeconds < 1 || in.TimeoutSeconds > 3600:
		return validationError{"timeoutSeconds must be between 1 and 3600"}
	case !api.IsDigestPinned(in.Task.Image):
		return validationError{"image must pin a digest"}
	case len(in.ServiceAccount) > maxIdentityBytes || strings.ContainsFunc(in.ServiceAccount, unicode.IsControl):
		return invalidf("serviceAccount must be at most %d bytes without control characters", maxIdentityBytes)
	case len(in.Template) > maxIdentityBytes || strings.ContainsFunc(in.Template, unicode.IsControl):
		return invalidf("template must be at most %d bytes without control characters", maxIdentityBytes)
	case len(in.Creator) > maxIdentityBytes || strings.ContainsFunc(in.Creator, unicode.IsControl):
		return invalidf("creator must be at most %d bytes without control characters", maxIdentityBytes)
	}
	// spec.Validate also checks the requested credential names (DNS labels,
	// unique, at most api.MaxCredentialsPerJob). Its messages carry names and
	// limits only.
	spec := api.RunnerTemplate{Pool: s.pool, Image: in.Task.Image, Command: in.Task.Command, Args: in.Task.Args, Env: in.Task.Env, Resources: in.Task.Resources, RunsOn: in.Capabilities, Credentials: in.Credentials}
	if err := spec.Validate(); err != nil {
		return validationError{err.Error()}
	}
	for _, v := range in.Task.Env {
		// Only the broker marks the values it injects; a submission must not
		// pass off its own variables as credential-derived.
		if v.SecretKeyRef != nil || v.Credential != "" {
			return invalidf("env var %q must not set secretKeyRef or credential", v.Name)
		}
	}
	if len(in.Task.Inputs.Artifacts)+len(in.Task.Outputs.Artifacts) > 4 {
		return validationError{"a job declares at most 4 artifacts"}
	}
	if len(in.Task.Inputs.Artifacts) != len(in.Inputs) {
		return validationError{"every input artifact needs inline data, and nothing else may be supplied"}
	}
	var total int
	for _, list := range [][]api.JobArtifact{in.Task.Inputs.Artifacts, in.Task.Outputs.Artifacts} {
		seen := map[string]bool{}
		for _, a := range list {
			switch {
			case seen[a.Name]:
				return invalidf("artifact %q is declared twice", a.Name)
			case len(validation.IsDNS1123Label(a.Name)) != 0:
				return validationError{"artifact names must be DNS labels"}
			case api.ValidateArtifactPath(a) != nil:
				return invalidf("artifact %q has an invalid path", a.Name)
			}
			seen[a.Name] = true
		}
	}
	for _, a := range in.Task.Inputs.Artifacts {
		data, ok := in.Inputs[a.Name]
		if !ok {
			return invalidf("input artifact %q has no data", a.Name)
		}
		total += len(data)
	}
	if total > maxInlineBytes {
		return invalidf("inline input artifacts total at most %d bytes", maxInlineBytes)
	}
	seen := map[string]bool{}
	for _, p := range in.Task.Outputs.Parameters {
		switch {
		case seen[p.Name]:
			return invalidf("output parameter %q is declared twice", p.Name)
		case api.ValidateOutputPath(p) != nil:
			return invalidf("output parameter %q has an invalid path", p.Name)
		}
		seen[p.Name] = true
	}
	return nil
}

func (s *Server) enrol(w http.ResponseWriter, r *http.Request) {
	var in api.EnrolRequest
	if !decode(w, r, &in) || !validCredential(in.JoinToken) || api.ValidateRunnerLabels(in.Labels) != nil || in.Attestation != nil {
		http.Error(w, "invalid enrollment", 400)
		return
	}
	key, err := api.DecodePublicKey(in.PublicKey)
	if err != nil {
		http.Error(w, "invalid enrollment", 400)
		return
	}
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeError(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()
	n, err := tx.ExecContext(r.Context(), `DELETE FROM runner_broker_tokens WHERE hash=$1 AND scope=$2 AND expires>clock_timestamp()`, api.HashToken(in.JoinToken), s.scope)
	if err != nil {
		writeError(w, err)
		return
	}
	total, err := n.RowsAffected()
	if err != nil {
		writeError(w, err)
		return
	}
	if total != 1 {
		http.Error(w, "invalid enrollment", 401)
		return
	}
	id := "r-" + api.RandomHex(16)
	if _, err = tx.ExecContext(r.Context(), `INSERT INTO runner_broker_workers(id,scope,key,labels,hostname,version,flavour,last_seen) VALUES($1,$2,$3,$4,$5,$6,$7,clock_timestamp())`, id, s.scope, []byte(key), textArray(in.Labels), trimMeta(in.Hostname), trimMeta(in.Version), trimMeta(in.Flavour)); err != nil {
		writeError(w, err)
		return
	}
	// Enrollment is authenticated by the join token alone, so the identity is
	// the token and no operator attribution applies.
	if err = recordAuditEvent(r.Context(), tx, s.scope, auditEvent{
		operation: opWorkerEnrol, outcome: outcomeSuccess, identity: identityJoinToken, target: id,
	}); err != nil {
		writeError(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		writeError(w, err)
		return
	}
	s.invalidateFleet()
	reply(w, 200, api.EnrolResponse{RunnerID: id, Pool: s.pool, HeartbeatInterval: api.DefaultHeartbeatInterval.String()})
}

var (
	errProof           = errors.New("invalid runner proof")
	errInvalidRotation = errors.New("invalid rotation key")
)

// verifyRotation checks a key rotation before the new key is stored: a
// well-formed key, a timestamp inside api.ProofTimestampWindow of now (so an
// old request cannot be replayed) and a proof of possession made with the
// new private key. The request itself is signed with the current key, so a
// runner can neither lock itself out with an unusable key nor register one
// that belongs to someone else.
func verifyRotation(worker string, in api.RotateRequest, now time.Time) (ed25519.PublicKey, error) {
	key, err := api.DecodePublicKey(in.PublicKey)
	if err != nil {
		return nil, errInvalidRotation
	}
	stamp, err := api.ParseProofTimestamp(in.Timestamp)
	if err != nil || now.Sub(stamp) > api.ProofTimestampWindow || stamp.Sub(now) > api.ProofTimestampWindow {
		return nil, errProof
	}
	if api.VerifyRotateProof(worker, key, stamp, in.Proof) != nil {
		return nil, errProof
	}
	return key, nil
}

func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (string, []byte, error) {
	id := r.Header.Get(api.RunnerIDHeader)
	proof := r.Header.Get(api.ProofHeader)
	if len(id) != 34 || !strings.HasPrefix(id, "r-") || len(proof) > 4096 {
		return "", nil, errProof
	}
	parts := strings.Fields(proof)
	if len(parts) != 3 || len(parts[2]) > 128 {
		return "", nil, errProof
	}
	stamp, err := api.ParseProofTimestamp(parts[1])
	if err != nil || time.Since(stamp) > api.ProofTimestampWindow || time.Until(stamp) > api.ProofTimestampWindow {
		return "", nil, errProof
	}
	key, err := s.lookupWorkerKey(r.Context(), id, false)
	if err != nil {
		return "", nil, err
	}
	payload, err := api.VerifyProofJWS(parts[0], key)
	if err != nil {
		// Retry once without cache in case the worker rotated its key on a peer replica.
		key, err = s.lookupWorkerKey(r.Context(), id, true)
		if err != nil {
			return "", nil, err
		}
		payload, err = api.VerifyProofJWS(parts[0], key)
		if err != nil {
			return "", nil, errProof
		}
	}
	limit := int64(maxRequest)
	if r.URL.Path == api.APIPathPrefix+api.ArtifactOutputPath {
		limit = maxArtifactBytes
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return "", nil, errProof
	}
	digest := api.BodyHash(raw)
	if r.URL.Path == api.APIPathPrefix+api.ArtifactOutputPath && r.Header.Get(api.BodyDigestHeader) != digest {
		return "", nil, errProof
	}
	if !bytes.Equal(payload, []byte(api.ProofCanonical(r.Method, r.URL.Path, r.URL.RawQuery, digest, parts[1], parts[2]))) {
		return "", nil, errProof
	}
	result, err := s.db.ExecContext(r.Context(), `INSERT INTO runner_broker_proofs(worker,nonce,expires) SELECT id,$2,$3 FROM runner_broker_workers WHERE id=$1 AND key=$4 AND active ON CONFLICT DO NOTHING`, id, parts[2], stamp.Add(api.ProofTimestampWindow+time.Minute), []byte(key))
	if err != nil {
		return "", nil, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return "", nil, err
	}
	if n != 1 {
		return "", nil, errProof
	}
	return id, raw, nil
}

func (s *Server) transfer(w http.ResponseWriter, r *http.Request, worker, endpoint string, raw []byte) {
	q := r.URL.Query()
	job, token, name := q.Get("job"), q.Get("token"), q.Get("name")
	if !validJobCredential(job, token) {
		http.Error(w, "invalid job credentials", 400)
		return
	}
	ctx := r.Context()
	args := []any{s.scope, job, worker, api.HashToken(token)}
	if endpoint == api.LogsEndpoint {
		var in api.LogChunkRequest
		if json.Unmarshal(raw, &in) != nil || in.Offset < 0 || in.Offset > maxLogBytes || len(in.Data) > api.MaxLogChunkBytes || in.Offset+int64(len(in.Data)) > maxLogBytes {
			http.Error(w, "invalid or oversized log chunk", 400)
			return
		}
		if err := s.appendLog(ctx, job, worker, token, in.Offset, in.Data); err != nil {
			writeError(w, err)
			return
		}
		w.WriteHeader(204)
		return
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		writeError(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()
	var data []byte
	var attempt int
	err = tx.QueryRowContext(ctx, `SELECT request,attempt FROM runner_broker_jobs WHERE `+live+` FOR UPDATE`, args...).Scan(&data, &attempt)
	if errors.Is(err, sql.ErrNoRows) {
		err = errConflict
	}
	if err != nil {
		writeError(w, err)
		return
	}
	var in submission
	if err = json.Unmarshal(data, &in); err != nil {
		writeError(w, err)
		return
	}
	if endpoint == api.ArtifactInputPath {
		content, ok := in.Inputs[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprint(len(content)))
		_, _ = w.Write(content)
		return
	}
	found := false
	for _, a := range in.Task.Outputs.Artifacts {
		found = found || a.Name == name
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	if !utf8.Valid(raw) {
		http.Error(w, "only UTF-8 inline output artifacts are supported", 400)
		return
	}
	var saved []byte
	err = tx.QueryRowContext(ctx, `INSERT INTO runner_broker_outputs(job,attempt,name,content) VALUES($1,$2,$3,$4) ON CONFLICT(job,attempt,name) DO UPDATE SET content=runner_broker_outputs.content RETURNING content`, job, attempt, name, raw).Scan(&saved)
	if err != nil {
		writeError(w, err)
		return
	}
	if !bytes.Equal(saved, raw) {
		writeError(w, errConflict)
		return
	}
	if err = tx.Commit(); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(204)
}

func validJobCredential(id, token string) bool { return len(id) == 64 && len(token) == 64 }
func textArray(list []string) any {
	if list == nil {
		list = []string{}
	}
	return pgArray(list)
}
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequest))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(new(any)) == io.EOF
}

// decodeBody is decode for a request body that was already read and bounded,
// so its exact bytes remain available for the identity digest.
func decodeBody(raw []byte, v any) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(new(any)) == io.EOF
}
func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func writeError(w http.ResponseWriter, err error) {
	var invalid validationError
	switch {
	case errors.Is(err, errCapacity):
		http.Error(w, "broker capacity reached", 429)
	case errors.Is(err, errConflict):
		http.Error(w, "job state conflict", 409)
	case errors.Is(err, errProof):
		http.Error(w, "unauthorized runner", 401)
	case errors.Is(err, errIdentityRejected):
		http.Error(w, errIdentityRejected.Error(), http.StatusForbidden)
	case errors.Is(err, errIdentityUnavailable):
		http.Error(w, errIdentityUnavailable.Error(), http.StatusServiceUnavailable)
	case errors.As(err, &invalid):
		http.Error(w, invalid.Error(), http.StatusBadRequest)
	case errors.Is(err, ErrInvalidCredential):
		// Validation messages carry names and limits only, never a value.
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, errCredentialLimit):
		http.Error(w, errCredentialLimit.Error(), http.StatusConflict)
	case errors.Is(err, errCredentialsUnavailable):
		http.Error(w, errCredentialsUnavailable.Error(), http.StatusServiceUnavailable)
	default:
		http.Error(w, "broker temporarily unavailable", 503)
	}
}

// Maintain expires abandoned jobs, removes expired proof and join records in
// bounded batches, and optionally prunes finished jobs past RetentionHours.
func (s *Server) Maintain(ctx context.Context) error {
	for range 10 {
		r, err := s.db.ExecContext(ctx, `DELETE FROM runner_broker_proofs WHERE ctid IN (SELECT ctid FROM runner_broker_proofs WHERE expires<=clock_timestamp() LIMIT 10000)`)
		if err != nil {
			return err
		}
		n, _ := r.RowsAffected()
		if n < 10000 {
			break
		}
	}
	for range 10 {
		r, err := s.db.ExecContext(ctx, `DELETE FROM runner_broker_identity_nonces WHERE ctid IN (SELECT ctid FROM runner_broker_identity_nonces WHERE expires<=clock_timestamp() LIMIT 10000)`)
		if err != nil {
			return err
		}
		n, _ := r.RowsAffected()
		if n < 10000 {
			break
		}
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM runner_broker_tokens WHERE scope=$1 AND expires<=clock_timestamp()`, s.scope); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	expired, err := s.expire(ctx, tx)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if expired > 0 {
		s.notifyWorkCluster(ctx)
	}
	if s.retentionHours > 0 {
		for range 10 {
			r, err := s.db.ExecContext(ctx, `DELETE FROM runner_broker_jobs WHERE id IN (
				SELECT id FROM runner_broker_jobs WHERE scope=$1 AND finished IS NOT NULL AND finished < clock_timestamp() - make_interval(hours=>$2) LIMIT 500
			)`, s.scope, s.retentionHours)
			if err != nil {
				return err
			}
			n, _ := r.RowsAffected()
			if n < 500 {
				break
			}
		}
	}
	// Audit retention runs after the job retention and independently of it:
	// attempt history is kept even when the jobs and logs it describes are gone.
	return s.pruneAudit(ctx)
}
