package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/runner"
)

// runRunner drives the real runner client through enrollment, a signed claim,
// a signed heartbeat and a signed completion. Controls fail the lane when the
// broker accepts an unknown join token or an unsigned claim/result.
func runRunner(args []string) error {
	fs := newFlagSet("runner")
	brokerURL := fs.String("broker-url", "", "broker HTTPS base URL (required)")
	caFile := fs.String("ca", "", "broker CA file (required)")
	joinToken := fs.String("join-token", "", "join token minted by the broker (required)")
	namespace := fs.String("namespace", "", "workflow namespace (required)")
	pool := fs.String("pool", "", "pool name (required)")
	workflowUID := fs.String("workflow-uid", "", "expected workflow UID (required)")
	workflowName := fs.String("workflow-name", "", "expected workflow name (required)")
	node := fs.String("node", "", "expected node ID (required)")
	image := fs.String("image", "", "expected digest-pinned image (required)")
	outputParam := fs.String("output-param", "", "declared output parameter (required)")
	outputValue := fs.String("output-value", "pairs-ok", "output parameter value to report")
	message := fs.String("message", "phase4-pairs completion", "result message to report")
	revision := fs.String("revision", "", "source revision this peer was built from (required)")
	idOut := fs.String("id-out", "", "file to receive the enrolled runner ID (required)")
	timeout := fs.Duration("timeout", 30*time.Second, "how long to wait for a claim")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := checkRevision(*revision); err != nil {
		return err
	}
	if *brokerURL == "" || *caFile == "" || *joinToken == "" || *namespace == "" || *pool == "" ||
		*workflowUID == "" || *workflowName == "" || *node == "" || *image == "" || *outputParam == "" || *idOut == "" {
		return errors.New("all peer identity, workflow and output flags are required")
	}
	tlsConfig, err := runnerTLS(*caFile)
	if err != nil {
		return err
	}

	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	unsigned, err := runner.NewClientWithTLS(*brokerURL, nil, "", tlsConfig)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	// Control: an unknown join token must not enroll a worker.
	unknownToken := "ajt_" + strings.Repeat("0", 64)
	if _, err := unsigned.Enrol(ctx, public, unknownToken, "phase4-pairs", *revision, "native", nil, nil); err == nil {
		return errors.New("broker enrolled a worker with an unknown join token")
	} else if err := expectHTTPStatus(err, http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden); err != nil {
		return fmt.Errorf("unknown join token: %w", err)
	}

	info, err := unsigned.Enrol(ctx, public, *joinToken, "phase4-pairs", *revision, "native", nil, nil)
	if err != nil {
		return fmt.Errorf("enrolling: %w", err)
	}
	switch {
	case info.Pool != *pool:
		return fmt.Errorf("enrolled into pool %q, expected %q", info.Pool, *pool)
	case len(info.RunnerID) != 34 || !strings.HasPrefix(info.RunnerID, "r-"):
		return fmt.Errorf("broker returned an invalid runner ID %q", info.RunnerID)
	}
	if _, err := time.ParseDuration(info.HeartbeatInterval); err != nil {
		return fmt.Errorf("broker returned an invalid heartbeat interval %q: %w", info.HeartbeatInterval, err)
	}
	if err := os.WriteFile(*idOut, []byte(info.RunnerID), 0o600); err != nil {
		return err
	}

	signed, err := runner.NewClientWithTLS(*brokerURL, private, info.RunnerID, tlsConfig)
	if err != nil {
		return err
	}

	// Control: enrollment and metadata are separate; the job endpoints require
	// a per-request proof.
	probeClient := &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{Proxy: nil, TLSClientConfig: tlsConfig},
	}
	if err := probeUnsigned(ctx, probeClient, *brokerURL, "/claim", []byte("{}")); err != nil {
		return fmt.Errorf("unsigned claim: %w", err)
	}
	unsignedResult, err := json.Marshal(api.ResultRequest{
		JobID: "job-not-real",
		Token: strings.Repeat("0", 32),
		Result: api.Result{
			Phase:   api.PhaseSucceeded,
			Message: "unsigned",
		},
	})
	if err != nil {
		return err
	}
	if err := probeUnsigned(ctx, probeClient, *brokerURL, "/result", unsignedResult); err != nil {
		return fmt.Errorf("unsigned result: %w", err)
	}

	_, rotated, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	if err = signed.Rotate(ctx, rotated); err != nil {
		return fmt.Errorf("rotating worker key: %w", err)
	}
	signed, err = runner.NewClientWithTLS(*brokerURL, rotated, info.RunnerID, tlsConfig)
	if err != nil {
		return err
	}
	job, err := claim(ctx, signed)
	if err != nil {
		return err
	}
	if err := verifyClaim(job, *namespace, *pool, *workflowUID, *workflowName, *node, *image, *outputParam, info.RunnerID); err != nil {
		return err
	}
	if len(job.Task.Env) != 1 || job.Task.Env[0].Name != "PAIR_MARKER" || job.Task.Env[0].Value != "fixture-only" || !job.Task.Env[0].Secret {
		return errors.New("credential injection mismatch")
	}
	var input bytes.Buffer
	if err := signed.DownloadArtifact(ctx, job.ID, job.Token, "source", &input); err != nil {
		return err
	}
	if input.String() != "pair-input" {
		return errors.New("input artifact mismatch")
	}
	if err := signed.AppendLog(ctx, job.ID, job.Token, 0, []byte("pair-log")); err != nil {
		return fmt.Errorf("appending log: %w", err)
	}
	const resultBody = "pair-output"
	if err := signed.UploadArtifact(ctx, job.ID, job.Token, "report", strings.NewReader(resultBody), int64(len(resultBody))); err != nil {
		return fmt.Errorf("uploading artifact: %w", err)
	}
	heartbeat, err := signed.Heartbeat(ctx, job.ID, job.Token)
	if err != nil {
		return fmt.Errorf("heartbeating: %w", err)
	}
	if !heartbeat.Continue {
		return fmt.Errorf("broker stopped the claim during its first heartbeat: %s", heartbeat.Reason)
	}
	result := api.Result{
		Phase:            api.PhaseSucceeded,
		Message:          *message,
		OutputParameters: []api.OutputParameter{{Name: *outputParam, Value: *outputValue}},
	}
	if err := signed.Result(ctx, job.ID, job.Token, result); err != nil {
		return fmt.Errorf("reporting the completion: %w", err)
	}
	fmt.Printf("runner %s completed job %s attempt %d as %s\n", *revision, job.ID, job.Attempt, info.RunnerID)
	return nil
}

func runnerTLS(caFile string) (*tls.Config, error) {
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("reading broker CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, errors.New("broker CA file contains no certificate")
	}
	return &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, nil
}

func claim(ctx context.Context, client *runner.Client) (*api.JobSpec, error) {
	for {
		response, err := client.Claim(ctx)
		if err != nil {
			return nil, fmt.Errorf("claiming: %w", err)
		}
		if response.Job != nil {
			return response.Job, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("no job became claimable: %w", err)
		}
	}
}

// verifyClaim fails on any value the submission did not ask for. A different
// field set would otherwise let a silently corrupted claim pass as success.
func verifyClaim(job *api.JobSpec, namespace, pool, workflowUID, workflowName, node, image, outputParam, runnerID string) error {
	var problems []string
	check := func(field, got, want string) {
		if got != want {
			problems = append(problems, fmt.Sprintf("%s=%q want %q", field, got, want))
		}
	}
	check("workflow.namespace", job.Workflow.Namespace, namespace)
	check("workflow.uid", job.Workflow.UID, workflowUID)
	check("workflow.name", job.Workflow.Name, workflowName)
	check("nodeID", job.NodeID, node)
	check("task.image", job.Task.Image, image)
	check("pool", job.Pool, pool)
	check("runnerID", job.RunnerID, runnerID)
	if job.ID == "" {
		problems = append(problems, "id is empty")
	}
	if job.Token == "" {
		problems = append(problems, "job token is empty")
	}
	if job.Attempt < 1 {
		problems = append(problems, fmt.Sprintf("attempt=%d", job.Attempt))
	}
	declared := false
	for _, p := range job.Task.Outputs.Parameters {
		if p.Name == outputParam {
			declared = true
		}
	}
	if !declared {
		problems = append(problems, fmt.Sprintf("output parameter %q is not declared", outputParam))
	}
	if len(problems) > 0 {
		return fmt.Errorf("claim did not match the submission: %s", strings.Join(problems, ", "))
	}
	return nil
}

// probeUnsigned posts a request without a runner proof and requires the broker
// to refuse it.
func probeUnsigned(ctx context.Context, client *http.Client, baseURL, path string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+api.APIPathPrefix+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, res.Body)
	switch res.StatusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
		return nil
	default:
		return fmt.Errorf("broker answered HTTP %d", res.StatusCode)
	}
}

func expectHTTPStatus(err error, statuses ...int) error {
	var httpErr *runner.HTTPError
	if !errors.As(err, &httpErr) {
		return fmt.Errorf("expected an HTTP rejection, got %w", err)
	}
	for _, status := range statuses {
		if httpErr.Status == status {
			return nil
		}
	}
	return fmt.Errorf("broker answered HTTP %d: %s", httpErr.Status, httpErr.Body)
}
