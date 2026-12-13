package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/argoproj/argo-workflows/v4/runner/broker"
	"github.com/argoproj/argo-workflows/v4/server/runnerfleet"
)

// The decoders below are plain wire structs, not the peer packages. A schema
// change that a reader silently ignored would therefore be reported instead of
// decoded into a zero value.

type fleetResponse struct {
	Configured bool        `json:"configured"`
	Pools      []fleetPool `json:"pools"`
}

type fleetPool struct {
	Namespace   string      `json:"namespace"`
	Pool        string      `json:"pool"`
	Concurrency int         `json:"concurrency"`
	Health      fleetHealth `json:"health"`
	Workers     []fleetItem `json:"workers"`
	ActiveJobs  []fleetJob  `json:"activeJobs"`
	Error       string      `json:"error"`
}

type fleetHealth struct {
	Status          string `json:"status"`
	EnrolledWorkers int    `json:"enrolledWorkers"`
	OnlineWorkers   int    `json:"onlineWorkers"`
}

type fleetItem struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	State   string `json:"state"`
}

type fleetJob struct {
	WorkflowUID  string `json:"workflowUID"`
	WorkflowName string `json:"workflowName"`
	Namespace    string `json:"namespace"`
	NodeName     string `json:"nodeName"`
	State        string `json:"state"`
}

func runFleetCheck(args []string) error {
	fs := newFlagSet("fleetcheck")
	target := fs.String("url", "", "server fleet base URL (required)")
	namespace := fs.String("namespace", "", "expected pool namespace (required)")
	pool := fs.String("pool", "", "expected pool name (required)")
	revision := fs.String("revision", "", "harness revision (required)")
	expectConcurrency := fs.Int("expect-concurrency", -1, "expected pool concurrency; -1 skips")
	expectWorkers := fs.Int("expect-workers", -1, "expected worker count; -1 skips")
	expectWorkerVersion := fs.String("expect-worker-version", "", "every worker must report this version")
	expectActiveJobs := fs.Int("expect-active-jobs", -1, "expected active job count; -1 skips")
	expectWorkflowUID := fs.String("expect-workflow-uid", "", "expected first active job workflow UID")
	expectWorkflowName := fs.String("expect-workflow-name", "", "expected first active job workflow name")
	expectNode := fs.String("expect-node", "", "expected first active job node name")
	lifecycle := fs.String("lifecycle", "", "exercise worker drain, resume and revoke")
	expectError := fs.Bool("expect-error", false, "expect the pool to report a connectivity or authentication error")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := checkRevision(*revision); err != nil {
		return err
	}
	if *target == "" || *namespace == "" || *pool == "" {
		return errors.New("-url, -namespace and -pool are required")
	}
	endpoint := strings.TrimRight(*target, "/") + runnerfleet.PathPrefix + "?namespace=" + url.QueryEscape(*namespace)
	res, err := (&http.Client{Timeout: 20 * time.Second}).Get(endpoint)
	if err != nil {
		return fmt.Errorf("reading server fleet: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("server fleet answered HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	var response fleetResponse
	if err := json.Unmarshal(raw, &response); err != nil {
		return fmt.Errorf("decoding server fleet: %w", err)
	}
	if !response.Configured {
		return errors.New("server reported no configured brokers")
	}
	var found *fleetPool
	for i := range response.Pools {
		if response.Pools[i].Namespace == *namespace && response.Pools[i].Pool == *pool {
			found = &response.Pools[i]
			break
		}
	}
	if found == nil {
		return fmt.Errorf("server fleet did not include %s/%s", *namespace, *pool)
	}
	if *expectError {
		if found.Error == "" {
			return fmt.Errorf("expected an error for %s/%s, decoded none (health %q)", *namespace, *pool, found.Health.Status)
		}
		fmt.Printf("fleetcheck %s: %s/%s refused as expected: %s\n", *revision, *namespace, *pool, found.Error)
		return nil
	}
	if found.Error != "" {
		return fmt.Errorf("server reported %s/%s unavailable: %s", *namespace, *pool, found.Error)
	}
	if *expectConcurrency >= 0 && found.Concurrency != *expectConcurrency {
		return fmt.Errorf("decoded concurrency %d, expected %d", found.Concurrency, *expectConcurrency)
	}
	if *expectWorkers >= 0 && len(found.Workers) != *expectWorkers {
		return fmt.Errorf("decoded %d workers, expected %d", len(found.Workers), *expectWorkers)
	}
	for _, worker := range found.Workers {
		if *expectWorkerVersion != "" && worker.Version != *expectWorkerVersion {
			return fmt.Errorf("worker %s reports version %q, expected %q", worker.ID, worker.Version, *expectWorkerVersion)
		}
	}
	if *expectActiveJobs >= 0 && len(found.ActiveJobs) != *expectActiveJobs {
		return fmt.Errorf("decoded %d active jobs, expected %d", len(found.ActiveJobs), *expectActiveJobs)
	}
	if *expectActiveJobs > 0 {
		job := found.ActiveJobs[0]
		for _, mismatch := range []struct {
			field, got, want string
		}{
			{"workflowUID", job.WorkflowUID, *expectWorkflowUID},
			{"workflowName", job.WorkflowName, *expectWorkflowName},
			{"namespace", job.Namespace, *namespace},
			{"nodeName", job.NodeName, *expectNode},
			{"state", job.State, "queued"},
		} {
			if mismatch.want != "" && mismatch.got != mismatch.want {
				return fmt.Errorf("active job %s=%q, expected %q", mismatch.field, mismatch.got, mismatch.want)
			}
		}
	}
	if *lifecycle != "" {
		if err := lifecycleCheck(*target, *namespace, *pool, *lifecycle); err != nil {
			return err
		}
	}
	fmt.Printf("fleetcheck %s: %s/%s concurrency=%d workers=%d activeJobs=%d\n",
		*revision, *namespace, *pool, found.Concurrency, len(found.Workers), len(found.ActiveJobs))
	return nil
}

func runConfigCheck(args []string) error {
	fs := newFlagSet("configcheck")
	config := fs.String("config", "", "broker configuration JSON array (required)")
	revision := fs.String("revision", "", "source revision this peer was built from (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := checkRevision(*revision); err != nil {
		return err
	}
	if *config == "" {
		return errors.New("-config is required")
	}
	endpoints, err := runnerfleet.ParseBrokers(*config)
	if err != nil {
		return err
	}
	fmt.Printf("configcheck %s: parsed %d broker entries\n", *revision, len(endpoints))
	return nil
}

func runBrokerCheck(args []string) error {
	fs := newFlagSet("brokercheck")
	target := fs.String("url", "", "broker HTTPS base URL (required)")
	adminToken := fs.String("admin-token", "", "broker admin token (required)")
	caFile := fs.String("ca", "", "broker CA file (required)")
	namespace := fs.String("namespace", "", "expected pool namespace (required)")
	pool := fs.String("pool", "", "expected pool name (required)")
	revision := fs.String("revision", "", "harness revision (required)")
	expectStatus := fs.Int("expect-status", http.StatusOK, "expected HTTP status")
	completed := fs.String("completed-uid", "", "verify log and attempt lookup")
	node := fs.String("completed-node", "", "completed node name")
	previous := fs.Bool("previous", false, "expect the previous broker surface")
	expectConcurrency := fs.Int("expect-concurrency", -1, "expected pool concurrency; -1 skips")
	expectWorkers := fs.Int("expect-workers", -1, "expected worker count; -1 skips")
	expectWorkerVersion := fs.String("expect-worker-version", "", "every worker must report this version")
	expectActiveJobs := fs.Int("expect-active-jobs", -1, "expected active job count; -1 skips")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := checkRevision(*revision); err != nil {
		return err
	}
	if *target == "" || *adminToken == "" || *caFile == "" || *namespace == "" || *pool == "" {
		return errors.New("-url, -admin-token, -ca, -namespace and -pool are required")
	}
	client, err := tlsClient(*caFile)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(*target, "/")+broker.AdminPathPrefix+"fleet", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+*adminToken)
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("reading broker fleet: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if res.StatusCode != *expectStatus {
		return fmt.Errorf("broker fleet answered HTTP %d, expected %d: %s", res.StatusCode, *expectStatus, strings.TrimSpace(string(raw)))
	}
	if *expectStatus != http.StatusOK {
		fmt.Printf("brokercheck %s: %s/%s refused with HTTP %d as expected\n", *revision, *namespace, *pool, res.StatusCode)
		return nil
	}
	var snapshot struct {
		Namespace   string      `json:"namespace"`
		Pool        string      `json:"pool"`
		Concurrency int         `json:"concurrency"`
		Health      fleetHealth `json:"health"`
		Workers     []fleetItem `json:"workers"`
		ActiveJobs  []fleetJob  `json:"activeJobs"`
	}
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return fmt.Errorf("decoding broker fleet: %w", err)
	}
	if snapshot.Namespace != *namespace || snapshot.Pool != *pool {
		return fmt.Errorf("broker reported pool %q/%q, expected %q/%q", snapshot.Namespace, snapshot.Pool, *namespace, *pool)
	}
	if *expectConcurrency >= 0 && snapshot.Concurrency != *expectConcurrency {
		return fmt.Errorf("decoded concurrency %d, expected %d", snapshot.Concurrency, *expectConcurrency)
	}
	if *expectWorkers >= 0 && len(snapshot.Workers) != *expectWorkers {
		return fmt.Errorf("decoded %d workers, expected %d", len(snapshot.Workers), *expectWorkers)
	}
	for _, worker := range snapshot.Workers {
		if *expectWorkerVersion != "" && worker.Version != *expectWorkerVersion {
			return fmt.Errorf("worker %s reports version %q, expected %q", worker.ID, worker.Version, *expectWorkerVersion)
		}
	}
	if *expectActiveJobs >= 0 && len(snapshot.ActiveJobs) != *expectActiveJobs {
		return fmt.Errorf("decoded %d active jobs, expected %d", len(snapshot.ActiveJobs), *expectActiveJobs)
	}
	if *completed != "" {
		q := url.Values{"workflowUID": {*completed}, "node": {*node}}
		for _, path := range []string{"logs", "attempts", "retry"} {
			method := http.MethodGet
			expected := http.StatusOK
			if path == "retry" {
				method = http.MethodPost
				expected = http.StatusBadRequest
			}
			if *previous && path != "logs" {
				expected = http.StatusNotFound
			}
			request, err := http.NewRequest(method, *target+broker.AdminPathPrefix+path+"?"+q.Encode(), strings.NewReader("{}"))
			if err != nil {
				return err
			}
			request.Header.Set("Authorization", "Bearer "+*adminToken)
			reply, err := client.Do(request)
			if err != nil {
				return err
			}
			var data struct {
				Data     string
				Finished bool
				Attempts []struct {
					Attempt int
					Outcome string
				}
			}
			if expected == 200 {
				err = json.NewDecoder(reply.Body).Decode(&data)
			}
			_ = reply.Body.Close()
			if reply.StatusCode != expected || err != nil {
				return fmt.Errorf("%s: got HTTP %d, want %d, decode %v", path, reply.StatusCode, expected, err)
			}
			if path == "logs" && (data.Data != "pair-log" || !data.Finished) {
				return errors.New("broker log readback failed")
			}
			if path == "attempts" && !*previous && (len(data.Attempts) != 1 || data.Attempts[0].Attempt != 1 || data.Attempts[0].Outcome != "Succeeded") {
				return errors.New("attempt history mismatch")
			}
		}
	}
	fmt.Printf("brokercheck %s: %s/%s concurrency=%d workers=%d activeJobs=%d\n",
		*revision, *namespace, *pool, snapshot.Concurrency, len(snapshot.Workers), len(snapshot.ActiveJobs))
	return nil
}

func runJobCheck(args []string) error {
	fs := newFlagSet("jobcheck")
	dsn := fs.String("dsn", "", "PostgreSQL DSN (required)")
	namespace := fs.String("namespace", "", "expected workflow namespace (required)")
	pool := fs.String("pool", "", "expected pool name (required)")
	workflowUID := fs.String("workflow-uid", "", "expected workflow UID (required)")
	revision := fs.String("revision", "", "harness revision (required)")
	expectPhase := fs.String("expect-phase", "Succeeded", "expected stored result phase")
	expectMessage := fs.String("expect-message", "", "expected stored result message")
	expectOutput := fs.String("expect-output", "", "expected output parameter as name=value")
	expectWorker := fs.String("expect-worker", "", "expected claiming worker ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := checkRevision(*revision); err != nil {
		return err
	}
	if *dsn == "" || *namespace == "" || *pool == "" || *workflowUID == "" {
		return errors.New("-dsn, -namespace, -pool and -workflow-uid are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, err := sql.Open("postgres", *dsn)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	var (
		attempt  int
		worker   string
		finished sql.NullTime
		raw      []byte
	)
	err = db.QueryRowContext(ctx, `SELECT attempt, worker, finished, result FROM runner_broker_jobs
		WHERE scope=$1 AND request->'workflow'->>'uid'=$2 ORDER BY created DESC LIMIT 1`,
		*namespace+"/"+*pool, *workflowUID).Scan(&attempt, &worker, &finished, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("no broker job for workflow %q", *workflowUID)
	}
	if err != nil {
		return fmt.Errorf("reading broker job: %w", err)
	}
	var artifact, logs string
	err = db.QueryRowContext(ctx, `SELECT convert_from(o.content,'UTF8'),convert_from(l.data,'UTF8') FROM runner_broker_jobs j
 JOIN runner_broker_outputs o ON o.job=j.id AND o.attempt=j.attempt AND o.name='report'
 JOIN runner_broker_log_chunks l ON l.job_id=j.id AND l.attempt=j.attempt AND l.offset_bytes=0
 WHERE j.scope=$1 AND j.request->'workflow'->>'uid'=$2`, *namespace+"/"+*pool, *workflowUID).Scan(&artifact, &logs)
	if err != nil || artifact != "pair-output" || logs != "pair-log" {
		return errors.New("stored output artifact or log mismatch")
	}
	if !finished.Valid {
		return errors.New("broker job has no finished timestamp")
	}
	if len(raw) == 0 {
		// A completion the broker dropped (for example an undeclared output
		// parameter) is answered with 204 and leaves no result.
		return errors.New("broker job has no stored result")
	}
	var stored struct {
		Phase            string `json:"phase"`
		Message          string `json:"message"`
		OutputParameters []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"outputParameters"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		return fmt.Errorf("decoding stored result: %w", err)
	}
	if stored.Phase != *expectPhase {
		return fmt.Errorf("stored phase %q, expected %q", stored.Phase, *expectPhase)
	}
	if *expectMessage != "" && stored.Message != *expectMessage {
		return fmt.Errorf("stored message %q, expected %q", stored.Message, *expectMessage)
	}
	if *expectWorker != "" && worker != *expectWorker {
		return fmt.Errorf("job worker %q, expected %q", worker, *expectWorker)
	}
	if attempt < 1 {
		return fmt.Errorf("job attempt %d", attempt)
	}
	if *expectOutput != "" {
		name, value, ok := strings.Cut(*expectOutput, "=")
		if !ok {
			return fmt.Errorf("invalid -expect-output %q: use name=value", *expectOutput)
		}
		found := false
		for _, p := range stored.OutputParameters {
			if p.Name == name && p.Value == value {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("stored output parameters %v do not contain %s=%s", stored.OutputParameters, name, value)
		}
	}
	fmt.Printf("jobcheck %s: workflow=%s attempt=%d worker=%s phase=%s outputs=%d\n",
		*revision, *workflowUID, attempt, worker, stored.Phase, len(stored.OutputParameters))
	return nil
}

func tlsClient(caFile string) (*http.Client, error) {
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("reading broker CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, errors.New("broker CA file contains no certificate")
	}
	return &http.Client{
		Timeout: 20 * time.Second,
		Transport: &http.Transport{
			Proxy:           nil,
			TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		},
	}, nil
}

var schemaPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

func runDBInit(args []string) error {
	fs := newFlagSet("dbinit")
	dsn := fs.String("dsn", "", "base PostgreSQL DSN (required)")
	schema := fs.String("schema", "", "schema to create (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dsn == "" || *schema == "" {
		return errors.New("-dsn and -schema are required")
	}
	if !schemaPattern.MatchString(*schema) {
		return fmt.Errorf("invalid schema %q", *schema)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, err := sql.Open("postgres", *dsn)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(ctx, "CREATE SCHEMA IF NOT EXISTS "+pq.QuoteIdentifier(*schema)); err != nil {
		return fmt.Errorf("creating schema: %w", err)
	}
	separator := "?"
	if strings.Contains(*dsn, "?") {
		separator = "&"
	}
	fmt.Println(*dsn + separator + "options=" + url.QueryEscape("-c search_path="+*schema))
	return nil
}
