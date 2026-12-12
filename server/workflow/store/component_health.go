package store

// CacheSyncStatus describes how far the reflected workflow store has come.
// Synced is false until the reflector has applied a complete list, which is
// the normal state for the first seconds after startup.
type CacheSyncStatus struct {
	Synced bool
}

// CacheSyncReporter is implemented by a store that can tell whether it holds
// a complete reflector list. The component diagnostics use it to report cache
// sync without reading any workflow.
type CacheSyncReporter interface {
	CacheSyncStatus() CacheSyncStatus
}

var _ CacheSyncReporter = &SQLiteStore{}

// CacheSyncStatus reports whether Replace has completed at least once. Reads
// that arrive before that are served by the Kubernetes watch path instead, so
// this is a startup and reflector state, not a readiness gate.
func (s *SQLiteStore) CacheSyncStatus() CacheSyncStatus {
	if s == nil {
		return CacheSyncStatus{}
	}
	s.mtx.RLock()
	defer s.mtx.RUnlock()
	return CacheSyncStatus{Synced: s.synced}
}
