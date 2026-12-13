package broker

import (
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

func TestPostgresLegacyAttemptMigration(t *testing.T) {
	db, ctx := postgresDB(t)
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	// Isolate the pre-upgrade schema from the other broker tests.
	ns := "legacy_" + api.RandomHex(6)
	_, err = tx.ExecContext(ctx, "CREATE SCHEMA "+ns+"; SET LOCAL search_path TO "+ns)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `CREATE TABLE runner_broker_attempts (
		seq bigserial UNIQUE NOT NULL, job text NOT NULL, scope text NOT NULL,
		attempt int NOT NULL, worker text NOT NULL DEFAULT '', started timestamptz NOT NULL DEFAULT clock_timestamp(),
		ended timestamptz, outcome text NOT NULL DEFAULT '', PRIMARY KEY(job,attempt));
		INSERT INTO runner_broker_attempts(job, scope, attempt) VALUES ('old','a',1), ('old','a',2), ('other','a',1)`)
	require.NoError(t, err)
	for range 2 {
		_, err = tx.ExecContext(ctx, schema)
		require.NoError(t, err)
	}
	var executions, rows int
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT count(DISTINCT execution_id), count(*) FROM runner_broker_attempts").Scan(&executions, &rows))
	require.Equal(t, 2, executions)
	require.Equal(t, 3, rows)
}

func TestPostgresAttemptHistorySurvivesJobReuse(t *testing.T) {
	db, ctx := postgresDB(t)
	s := postgresServer(t, db, "reuse-")
	s.retentionHours = 1
	h := httptest.NewTLSServer(s)
	defer h.Close()
	_, _, worker := enrollWorker(t, ctx, s, h)
	in := validSubmission()
	in.Workflow.Namespace = s.namespace
	submit := func() {
		_, err := s.submit(ctx, in)
		require.NoError(t, err)
	}
	claim := func() *api.JobSpec {
		job, err := s.claim(ctx, worker)
		require.NoError(t, err)
		require.NotNil(t, job)
		return job
	}
	submit()
	first := claim()
	_, err := db.ExecContext(ctx, `UPDATE runner_broker_jobs SET lease=clock_timestamp()-interval '1 second' WHERE id=$1`, first.ID)
	require.NoError(t, err)
	second := claim()
	require.Equal(t, 2, second.Attempt)
	require.NoError(t, s.complete(ctx, worker, api.ResultRequest{JobID: second.ID, Token: second.Token, Result: api.Result{Phase: api.PhaseFailed}}))
	q := AuditQuery{Job: first.ID}
	old, err := s.AttemptHistory(ctx, q)
	require.NoError(t, err)
	require.Len(t, old.Attempts, 2)
	require.NotEmpty(t, old.Attempts[0].ExecutionID)
	require.Equal(t, old.Attempts[0].ExecutionID, old.Attempts[1].ExecutionID)
	_, err = db.ExecContext(ctx, `UPDATE runner_broker_jobs SET finished=clock_timestamp()-interval '2 hours' WHERE id=$1`, first.ID)
	require.NoError(t, err)
	require.NoError(t, s.Maintain(ctx))
	submit()
	fresh := claim()
	require.Equal(t, first.ID, fresh.ID)
	require.Equal(t, 1, fresh.Attempt)
	require.NoError(t, Migrate(ctx, db))
	page, err := s.AttemptHistory(ctx, AuditQuery{Job: first.ID, Limit: 1})
	require.NoError(t, err)
	require.Len(t, page.Attempts, 1)
	require.NotEqual(t, old.Attempts[0].ExecutionID, page.Attempts[0].ExecutionID)
	require.Greater(t, page.Attempts[0].Sequence, old.Attempts[0].Sequence)
	require.NotZero(t, page.Next)
	q.Before = page.Next
	older, err := s.AttemptHistory(ctx, q)
	require.NoError(t, err)
	require.Equal(t, old.Attempts, older.Attempts)
}
