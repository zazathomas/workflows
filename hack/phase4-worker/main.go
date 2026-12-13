// Command phase4-worker verifies the signed worker protocol in the disposable
// Kind pilot. It never runs user commands, mounts a socket or contacts Kubernetes.
package main

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/pkg/runner/trust"
	"github.com/argoproj/argo-workflows/v4/runner"
)

const endpoint = "https://runner-broker-pilot.runner-system.svc:8443"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("PASS signed pilot claim, credential delivery, heartbeat and result")
}

func run() error {
	if _, err := os.Stat("/var/run/secrets/kubernetes.io/serviceaccount/token"); !os.IsNotExist(err) {
		return errors.New("unexpected Kubernetes credentials")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	tlsConfig, err := trust.Config()
	if err != nil {
		return err
	}
	token, err := os.ReadFile("/pilot/join")
	if err != nil {
		return err
	}
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	client, err := runner.NewClientWithTLS(endpoint, nil, "", tlsConfig)
	if err != nil {
		return err
	}
	info, err := client.Enrol(ctx, pub, strings.TrimSpace(string(token)), "pilot-worker", "lab", "native", nil, nil)
	if err != nil {
		return errors.New("pilot enrollment failed")
	}
	client, err = runner.NewClientWithTLS(endpoint, key, info.RunnerID, tlsConfig)
	if err != nil {
		return err
	}
	claim, err := client.Claim(ctx)
	if err != nil || claim.Job == nil {
		return errors.New("no pilot claim")
	}
	job := claim.Job
	if job.Workflow.UID != "pilot-uid" || job.Attempt != 1 || job.IdentityToken != "" || len(job.Task.Env) != 1 || !job.Task.Env[0].Secret || job.Task.Env[0].Name != "PILOT_MARKER" || job.Task.Env[0].Value != "synthetic-only" {
		return errors.New("unexpected pilot workload or credential")
	}
	heartbeat, err := client.Heartbeat(ctx, job.ID, job.Token)
	if err != nil || !heartbeat.Continue {
		return errors.New("pilot heartbeat failed")
	}
	if err = client.Result(ctx, job.ID, job.Token, api.Result{Phase: api.PhaseSucceeded}); err != nil {
		return errors.New("pilot result failed")
	}
	return nil
}
