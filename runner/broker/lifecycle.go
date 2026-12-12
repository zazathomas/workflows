package broker

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"time"
)

// JoinTokenInfo identifies an outstanding token by its digest, never its bearer value.
type JoinTokenInfo struct {
	ID      string    `json:"id"`
	Expires time.Time `json:"expires"`
}

func (s *Server) OutstandingTokens(ctx context.Context) ([]JoinTokenInfo, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT hash,expires FROM runner_broker_tokens WHERE scope=$1 AND expires>clock_timestamp() ORDER BY expires,hash`, s.scope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []JoinTokenInfo{}
	for rows.Next() {
		var t JoinTokenInfo
		if err := rows.Scan(&t.ID, &t.Expires); err != nil {
			return nil, err
		}
		list = append(list, t)
	}
	return list, rows.Err()
}

// updateMetadata patches only the identity named by the verified request proof.
func (s *Server) updateMetadata(ctx context.Context, worker string, raw []byte) error {
	var in api.UpdateMetadata
	if json.Unmarshal(raw, &in) != nil || (in.Hostname == nil && in.Labels == nil) {
		return validationError{"specify hostname or labels"}
	}
	if in.Hostname != nil && (*in.Hostname == "" || trimMeta(*in.Hostname) != *in.Hostname) {
		return validationError{"invalid worker hostname"}
	}
	var labels any
	if in.Labels != nil {
		if api.ValidateRunnerLabels(*in.Labels) != nil {
			return validationError{"invalid worker labels"}
		}
		labels = textArray(*in.Labels)
	}
	err := requireOne(s.db.ExecContext(ctx, `UPDATE runner_broker_workers SET labels=coalesce($3::text[],labels), hostname=coalesce($4,hostname) WHERE scope=$1 AND id=$2 AND active`, s.scope, worker, labels, in.Hostname))
	if err == nil {
		s.invalidateFleet()
	}
	return err
}

func (s *Server) RevokeToken(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = requireOne(tx.ExecContext(ctx, `DELETE FROM runner_broker_tokens WHERE scope=$1 AND hash=$2 AND expires>clock_timestamp()`, s.scope, id)); err != nil {
		return err
	}
	attr := auditAttributionFrom(ctx)
	if err = recordAuditEvent(ctx, tx, s.scope, auditEvent{
		operation: opTokenRevoke, outcome: outcomeSuccess, identity: identityBrokerAdmin,
		actor: attr.actor, correlation: attr.correlation, target: id,
	}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) DeleteRevokedWorker(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = requireOne(tx.ExecContext(ctx, `DELETE FROM runner_broker_workers WHERE scope=$1 AND id=$2 AND NOT active`, s.scope, id)); err != nil {
		return err
	}
	attr := auditAttributionFrom(ctx)
	if err = recordAuditEvent(ctx, tx, s.scope, auditEvent{
		operation: opWorkerDelete, outcome: outcomeSuccess, identity: identityBrokerAdmin,
		actor: attr.actor, correlation: attr.correlation, target: id,
	}); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.invalidateWorkerKey(id)
	s.invalidateFleet()
	return nil
}
func requireOne(r sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errNotFound
	}
	return nil
}
