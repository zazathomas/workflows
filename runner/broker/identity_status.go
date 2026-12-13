package broker

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"sync/atomic"
	"time"
)

// IdentityStatus is replica-local. No identifiers, assertion contents or issuer
// URLs are included. Times are Unix seconds; zero means not observed yet.
type IdentityStatus struct {
	Mode               string  `json:"mode"`
	ConfiguredKeys     int     `json:"configuredKeys"`
	Inflight           int     `json:"inflight"`
	Capacity           int     `json:"capacity"`
	Accepted           uint64  `json:"accepted"`
	Rejected           uint64  `json:"rejected"`
	Unavailable        uint64  `json:"unavailable"`
	StorageErrors      uint64  `json:"storageErrors"`
	Busy               uint64  `json:"busy"`
	VerificationMillis float64 `json:"verificationMillis"`
	LastSuccess        int64   `json:"lastSuccessUnix"`
	LastReload         int64   `json:"lastKeyReloadUnix"`
}

type identityStats struct {
	accepted, rejected, unavailable, storageErrors, busy atomic.Uint64
	nanos, success, reload                               atomic.Int64
}

func (s *identityStats) record(elapsed time.Duration, err error) {
	s.nanos.Add(elapsed.Nanoseconds())
	switch {
	case err == nil:
		s.accepted.Add(1)
		s.success.Store(time.Now().Unix())
	case errors.Is(err, errIdentityRejected):
		s.rejected.Add(1)
	case errors.Is(err, errIdentityUnavailable):
		s.unavailable.Add(1)
	default:
		s.storageErrors.Add(1)
	}
}
func (v *IdentityVerifier) status() IdentityStatus {
	if v == nil {
		return IdentityStatus{Mode: IdentityModeOff}
	}
	s := &v.stats
	return IdentityStatus{Mode: IdentityModeRequired, ConfiguredKeys: len(v.keys.Load().IDs()), Inflight: len(v.slots), Capacity: cap(v.slots), Accepted: s.accepted.Load(), Rejected: s.rejected.Load(), Unavailable: s.unavailable.Load(), StorageErrors: s.storageErrors.Load(), Busy: s.busy.Load(), VerificationMillis: float64(s.nanos.Load()) / 1e6, LastSuccess: s.success.Load(), LastReload: s.reload.Load()}
}

// Decode exact keys as well as types. Ordinary struct unmarshalling alone
// cannot distinguish an absent retry from zero, and accepts case aliases.
func exactIdentityJSON(raw []byte, dst any, signed bool) bool {
	fields := []string{"challenge", "namespace", "pool", "workflow", "node", "retry", "operation", "digest", "serviceAccount", "template", "creator"}
	if signed {
		fields = append(fields, "iss", "aud", "iat", "exp", "nonce")
	}
	return exactFields(raw, fields) && json.Unmarshal(raw, dst) == nil
}
func exactFields(raw []byte, fields []string) bool {
	pending := make(map[string]bool, len(fields))
	for _, name := range fields {
		pending[name] = true
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok || !pending[name] {
			return false
		}
		delete(pending, name)
		var value json.RawMessage
		if dec.Decode(&value) != nil || bytes.Equal(value, []byte("null")) {
			return false
		}
		if name == "workflow" && !exactFields(value, []string{"uid", "name", "namespace"}) {
			return false
		}
	}
	token, err := dec.Token()
	return len(pending) == 0 && err == nil && token == json.Delim('}') && dec.Decode(new(any)) == io.EOF
}
