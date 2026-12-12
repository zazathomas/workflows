package store

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/util/instanceid"
)

// TestSQLiteStoreCacheSyncStatus reports the reflector state without reading
// any workflow: unknown until the first complete list and settled after it.
func TestSQLiteStoreCacheSyncStatus(t *testing.T) {
	s, err := NewSQLiteStore(instanceid.NewService("test"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })

	assert.False(t, s.CacheSyncStatus().Synced)

	// A failed replacement leaves the store unsynced rather than claiming a
	// complete cache.
	require.Error(t, s.Replace([]any{"not a workflow"}, "1"))
	assert.False(t, s.CacheSyncStatus().Synced)

	require.NoError(t, s.Replace(nil, "2"))
	assert.True(t, s.CacheSyncStatus().Synced)

	require.Error(t, s.Replace([]any{"not a workflow"}, "3"))
	assert.True(t, s.CacheSyncStatus().Synced, "a later failure does not discard a complete list")
}
