package broker

import (
	"context"
	"encoding/json"
	"net/netip"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

// recordClaim records the TCP peer, never an untrusted forwarding header.
// Old runners send empty claims, so they can still poll without reporting interfaces.
func (s *Server) recordClaim(ctx context.Context, worker string, raw []byte, remote string) error {
	var network api.RunnerNetwork
	if len(raw) > 0 && (len(raw) > 1024 || json.Unmarshal(raw, &network) != nil || network.Validate() != nil) {
		return validationError{"invalid runner network metadata"}
	}
	data, err := json.Marshal(network)
	if err != nil {
		return err
	}
	peer := ""
	if addr, err := netip.ParseAddrPort(remote); err == nil {
		peer = addr.Addr().Unmap().String()
	}
	_, err = s.db.ExecContext(ctx, `UPDATE runner_broker_workers SET last_seen=clock_timestamp(),network=$3::jsonb,peer_ip=$4
		WHERE id=$1 AND scope=$2 AND active
		AND (last_seen IS NULL OR last_seen < clock_timestamp() - interval '15 seconds' OR network IS DISTINCT FROM $3::jsonb OR peer_ip <> $4)`, worker, s.scope, string(data), peer)
	return err
}
