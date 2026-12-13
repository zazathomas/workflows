package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

func (in submission) restrictedRetry() bool {
	return in.RetryPolicy == "manual" || in.RetryPolicy == "none"
}
func (in submission) validRetry() bool {
	if len(in.OperationKey) > 256 || strings.Contains(in.OperationKey, "{{") || strings.ContainsRune(in.OperationKey, 0) {
		return false
	}
	return in.RetryPolicy == "" || in.RetryPolicy == "automatic" || (in.restrictedRetry() && in.Retry == 0)
}

// A workflow-scoped key can span Argo retries whose node names differ. It must
// distinguish parallel operations, including loop iterations.
func (in submission) operationID(scope string) string {
	key := "node:" + in.Node
	if in.OperationKey != "" {
		key = "key:" + in.OperationKey
	}
	return api.HashToken(scope + "\x00" + in.Workflow.UID + "\x00" + key)
}

// lostRetryState is used only after lease loss. The guarded SQL update in
// grantRetry remains authoritative when a decision races another request.
func lostRetryState(policy string, attempt, grant int, expired bool) string {
	switch {
	case expired:
		return "expired"
	case attempt >= api.MaxAttempts:
		return "attempts-exhausted"
	case policy == "none":
		return "retry-disabled"
	case policy == "manual" && grant < attempt:
		return reasonManualRetry
	case policy == "manual":
		return "retry-authorized"
	default:
		return ""
	}
}

func (in submission) evidence(scope, id string, attempt int, lost, terminal bool, retryState string) string {
	if attempt == 0 {
		if terminal && in.RetryPolicy != "" {
			return "Remote step ended before execution"
		}
		return ""
	}
	if attempt == 1 && !lost && in.RetryPolicy == "" {
		return ""
	}
	state := "worker assigned"
	if terminal {
		state = "worker result recorded"
		if lost {
			state = "no worker result; external outcome uncertain"
		}
	} else if lost {
		state = "worker lease lost; external outcome uncertain"
		switch retryState {
		case reasonManualRetry:
			state += "; manual retry required"
		case "retry-authorized":
			state += "; retry authorized; waiting for a worker"
		case "attempts-exhausted":
			state += "; attempts exhausted"
		case "retry-disabled":
			state += "; retry disabled"
		case "expired":
			state += "; execution window expired"
		}
	}
	if attempt > 1 {
		state += fmt.Sprintf("; %d previous unacknowledged attempt(s), external effects uncertain", attempt-1)
	}
	return fmt.Sprintf("%s; attempt %d; operation %s; job %s", state, attempt, in.operationID(scope), id)
}

// Authorize one reassignment, not all future attempts. Compare the execution
// UUID as well as the attempt counter: retention can recycle a job ID.
func (s *Server) grantRetry(ctx context.Context, id, execution string, attempt int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE runner_broker_jobs SET retry_grant=attempt
 WHERE scope=$1 AND id=$2 AND execution_id::text=$3 AND attempt=$4 AND attempt>0 AND attempt<$5
 AND retry_grant<attempt AND request->>'retryPolicy'='manual' AND result IS NULL
 AND lease<=clock_timestamp() AND deadline>clock_timestamp() AND interest>clock_timestamp()`, s.scope, id, execution, attempt, api.MaxAttempts)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errConflict
	}
	if _, err = tx.ExecContext(ctx, `UPDATE runner_broker_attempts SET authorized_at=clock_timestamp()
 WHERE scope=$1 AND execution_id=$2 AND attempt=$3`, s.scope, execution, attempt); err != nil {
		return err
	}
	attr := auditAttributionFrom(ctx)
	if err = recordAuditEvent(ctx, tx, s.scope, auditEvent{operation: "job.retry", outcome: outcomeSuccess, identity: identityBrokerAdmin, actor: attr.actor, correlation: attr.correlation, target: id, detail: fmt.Sprintf("%s:%d", execution, attempt)}); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.invalidateFleet()
	s.notifyWorkCluster(ctx)
	return nil
}

type retryRequest struct {
	JobID       string `json:"jobID"`
	ExecutionID string `json:"executionID"`
	Attempt     int    `json:"attempt"`
}

func (s *Server) serveRetry(w http.ResponseWriter, r *http.Request) {
	var in retryRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil || in.JobID == "" || in.ExecutionID == "" || in.Attempt < 1 {
		http.Error(w, "jobID, executionID and attempt required", 400)
		return
	}
	if err := s.grantRetry(r.Context(), in.JobID, in.ExecutionID, in.Attempt); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
