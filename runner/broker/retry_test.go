package broker

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	argo "github.com/argoproj/argo-workflows/v4/pkg/plugins/executor"
	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

func TestPluginRetryStrategy(t *testing.T) {
	p := &Plugin{pool: "build", namespace: "builds"}
	var args argo.ExecuteTemplateArgs
	raw := []byte(`{"workflow":{"metadata":{"name":"workflow","namespace":"builds","uid":"wf"}},"template":{"retryStrategy":{}}}`)
	require.NoError(t, json.Unmarshal(raw, &args))
	for _, policy := range []string{"manual", "none", "automatic", "invalid"} {
		cfg := []byte(fmt.Sprintf(`{"pool":"build","image":%q,"node":"workflow.remote","retryPolicy":%q,"operationKey":"publish"}`, testImage, policy))
		in, err := p.submission(args, raw, cfg)
		if policy == "automatic" {
			require.NoError(t, err)
			require.Equal(t, "publish", in.OperationKey)
		} else {
			require.ErrorContains(t, err, "retry policy")
		}
	}
	args.Template.RetryStrategy = nil
	in, err := p.submission(args, raw, []byte(fmt.Sprintf(`{"pool":"build","image":%q,"node":"workflow.remote","retryPolicy":"manual"}`, testImage)))
	require.NoError(t, err)
	require.Equal(t, "manual", in.RetryPolicy)
	require.Contains(t, in.evidence("scope", "id", 0, false, true, ""), "before execution")
}

func TestLostRetryState(t *testing.T) {
	require.Equal(t, "expired", lostRetryState("manual", 1, 0, true))
	require.Equal(t, "attempts-exhausted", lostRetryState("manual", api.MaxAttempts, 0, false))
	require.Equal(t, "retry-disabled", lostRetryState("none", 1, 0, false))
	require.Equal(t, reasonManualRetry, lostRetryState("manual", 2, 1, false))
}

func TestPostgresManualRetryExhaustion(t *testing.T) {
	db, ctx := postgresDB(t)
	s := postgresServer(t, db, "exhaust-")
	h := httptest.NewTLSServer(s)
	defer h.Close()
	_, _, worker := enrollWorker(t, ctx, s, h)
	in := validSubmission()
	in.Workflow.Namespace, in.RetryPolicy = s.namespace, "manual"
	_, err := s.submit(ctx, in)
	require.NoError(t, err)
	for attempt := 1; attempt <= api.MaxAttempts; attempt++ {
		job, err := s.claim(ctx, worker)
		require.NoError(t, err)
		require.NotNil(t, job)
		require.Equal(t, attempt, job.Attempt)
		_, err = db.ExecContext(ctx, "UPDATE runner_broker_jobs SET lease=now()-interval '1 second' WHERE id=$1", job.ID)
		require.NoError(t, err)
		execution, _, _ := strings.Cut(job.AttemptID, ":")
		if attempt < api.MaxAttempts {
			require.NoError(t, s.grantRetry(ctx, job.ID, execution, attempt))
			continue
		}
		// Maintenance has not finalized the last lost lease yet.
		require.ErrorIs(t, s.grantRetry(ctx, job.ID, execution, attempt), errConflict)
		fleet, err := s.computeFleet(ctx)
		require.NoError(t, err)
		require.Len(t, fleet.ActiveJobs, 1)
		require.Equal(t, "attempts-exhausted", fleet.ActiveJobs[0].RetryState)
		require.NotEqual(t, reasonManualRetry, fleet.ActiveJobs[0].SchedulingReason)
		out, err := s.submit(ctx, in)
		require.NoError(t, err)
		require.Contains(t, out.Evidence, "attempts exhausted")
		require.NotContains(t, out.Evidence, "manual retry required")
	}
}

func TestPostgresOperationRetry(t *testing.T) {
	db, ctx := postgresDB(t)
	for _, policy := range []string{"manual", "none", "automatic", ""} {
		t.Run("policy-"+policy, func(t *testing.T) {
			s := postgresServer(t, db, "policy-")
			h := httptest.NewTLSServer(s)
			defer h.Close()
			_, _, one := enrollWorker(t, ctx, s, h)
			_, _, two := enrollWorker(t, ctx, s, h)
			in := validSubmission()
			in.Workflow.Namespace = s.namespace
			in.RetryPolicy = policy
			in.OperationKey = "publish"
			later := in
			later.Retry++
			later.Node += "(1)"
			require.Equal(t, in.operationID(s.scope), later.operationID(s.scope))
			require.Equal(t, !in.restrictedRetry(), later.validRetry())
			_, err := s.submit(ctx, in)
			require.NoError(t, err)
			first, err := s.claim(ctx, one)
			require.NoError(t, err)
			require.NotNil(t, first)
			external := map[string]bool{first.OperationID: true} // side effect committed, response lost
			execution, _, _ := strings.Cut(first.AttemptID, ":")
			require.ErrorIs(t, s.grantRetry(ctx, first.ID, execution, 1), errConflict)
			_, err = db.ExecContext(ctx, "update runner_broker_jobs set lease=now()-interval '1 minute' where id=$1", first.ID)
			require.NoError(t, err)
			out, err := s.submit(ctx, in)
			require.NoError(t, err)
			require.Contains(t, out.Evidence, "uncertain")
			if in.restrictedRetry() {
				job, err := s.claim(ctx, two)
				require.NoError(t, err)
				require.Nil(t, job)
			}
			if policy == "none" {
				require.ErrorIs(t, s.grantRetry(ctx, first.ID, execution, 1), errConflict)
				require.NoError(t, s.Maintain(ctx))
				out, err = s.submit(ctx, in)
				require.NoError(t, err)
				require.NotNil(t, out.Result)
				require.Contains(t, out.Result.Message, "uncertain")
				return
			}
			if policy == "manual" {
				fleet, err := s.computeFleet(ctx)
				require.NoError(t, err)
				require.Len(t, fleet.ActiveJobs, 1)
				require.Equal(t, reasonManualRetry, fleet.ActiveJobs[0].SchedulingReason)
				require.Equal(t, execution, fleet.ActiveJobs[0].ExecutionID)
				require.ErrorIs(t, s.grantRetry(ctx, first.ID, "wrong", 1), errConflict)
				require.NoError(t, s.grantRetry(ctx, first.ID, execution, 1))
				out, err = s.submit(ctx, in)
				require.NoError(t, err)
				require.Contains(t, out.Evidence, "retry authorized")
				require.NotContains(t, out.Evidence, "manual retry required")
				fleet, err = s.computeFleet(ctx)
				require.NoError(t, err)
				require.Equal(t, "retry-authorized", fleet.ActiveJobs[0].RetryState)
				require.ErrorIs(t, s.grantRetry(ctx, first.ID, execution, 1), errConflict)
				var count int
				require.NoError(t, db.QueryRowContext(ctx, "select count(*) from runner_broker_events where scope=$1 and operation='job.retry' and target=$2", s.scope, first.ID).Scan(&count))
				require.Equal(t, 1, count)
			}
			next, err := s.claim(ctx, two)
			require.NoError(t, err)
			require.NotNil(t, next)
			require.True(t, external[next.OperationID])
			require.Equal(t, fmt.Sprintf("%s:2", execution), next.AttemptID)
			finish := func(worker string, job *api.JobSpec) error {
				return s.complete(ctx, worker, api.ResultRequest{JobID: job.ID, Token: job.Token, Result: api.Result{Phase: api.PhaseFailed}})
			}
			require.Error(t, finish(one, first))
			require.NoError(t, finish(two, next))
			out, err = s.submit(ctx, in)
			require.NoError(t, err)
			require.Contains(t, out.Evidence, "previous unacknowledged")
			require.Contains(t, out.Evidence, "result recorded")
			read := func(uid string) NodeHistory {
				params := url.Values{"workflowUID": {uid}, "node": {in.Node}}
				w := httptest.NewRecorder()
				s.serveNodeAttempts(w, httptest.NewRequestWithContext(ctx, "GET", "/attempts?"+params.Encode(), nil))
				require.Equal(t, 200, w.Code)
				var history NodeHistory
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &history))
				return history
			}
			history := read(in.Workflow.UID)
			require.Len(t, history.Attempts, 2)
			require.Equal(t, api.PhaseFailed, history.Attempts[0].Outcome)
			require.Equal(t, one, history.Attempts[1].Worker)
			require.Equal(t, policy == "manual", history.Attempts[1].Authorized != nil)
			require.Empty(t, read("different").Attempts)
		})
	}
}
