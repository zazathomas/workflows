package broker

import (
	"net/http"
	"time"
)

// NodeAttempt deliberately excludes admin events, actors, payloads and log text.
type NodeAttempt struct {
	ExecutionID string     `json:"executionId"`
	Attempt     int        `json:"attempt"`
	Worker      string     `json:"worker"`
	Started     time.Time  `json:"started"`
	Ended       *time.Time `json:"ended,omitempty"`
	Authorized  *time.Time `json:"authorized,omitempty"`
	Outcome     string     `json:"outcome"`
}

type NodeHistory struct {
	Attempts  []NodeAttempt `json:"attempts"`
	Truncated bool          `json:"truncated"`
}

func (s *Server) serveNodeAttempts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	uid, node := q.Get("workflowUID"), q.Get("node")
	if uid == "" || node == "" {
		http.Error(w, "workflowUID and node are required", 400)
		return
	}
	rows, err := s.db.QueryContext(r.Context(), `SELECT a.execution_id,a.attempt,a.worker,a.started,a.ended,a.authorized_at,
 CASE WHEN a.ended IS NULL AND j.lease<=clock_timestamp() THEN 'lease-lost' ELSE a.outcome END
 FROM runner_broker_attempts a LEFT JOIN runner_broker_jobs j ON j.scope=a.scope AND j.id=a.job AND j.execution_id=a.execution_id
 WHERE a.scope=$1 AND a.workflow_uid=$2 AND a.node_name=$3 ORDER BY a.seq DESC LIMIT 51`, s.scope, uid, node)
	if err != nil {
		writeError(w, err)
		return
	}
	defer func() { _ = rows.Close() }()
	result := NodeHistory{Attempts: []NodeAttempt{}}
	for rows.Next() {
		if len(result.Attempts) == 50 {
			result.Truncated = true
			break
		}
		var a NodeAttempt
		if err := rows.Scan(&a.ExecutionID, &a.Attempt, &a.Worker, &a.Started, &a.Ended, &a.Authorized, &a.Outcome); err != nil {
			writeError(w, err)
			return
		}
		result.Attempts = append(result.Attempts, a)
	}
	if err := rows.Err(); err != nil {
		writeError(w, err)
		return
	}
	reply(w, http.StatusOK, result)
}
