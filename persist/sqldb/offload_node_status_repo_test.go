package sqldb

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/upper/db/v4"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
)

func Test_nodeStatusVersion(t *testing.T) {
	t.Run("Empty", func(t *testing.T) {
		marshalled, version, err := nodeStatusVersion(nil)
		require.NoError(t, err)
		assert.NotEmpty(t, marshalled)
		assert.Equal(t, "fnv:784127654", version)
	})
	t.Run("NonEmpty", func(t *testing.T) {
		marshalled, version, err := nodeStatusVersion(wfv1.Nodes{"my-node": wfv1.NodeStatus{}})
		require.NoError(t, err)
		assert.NotEmpty(t, marshalled)
		assert.Equal(t, "fnv:2308444803", version)
	})
}

func Test_pageUUIDVersions(t *testing.T) {
	pairs := pageUUIDVersions([]UUIDVersion{
		{UID: "uid-a", Version: "v2"},
		{UID: "uid-a", Version: "v1"},
		{UID: "uid-a", Version: "v2"},
		{UID: "", Version: "v1"},
		{UID: "uid-b", Version: ""},
		{UID: "uid-b", Version: "v1"},
	})
	assert.Equal(t, []UUIDVersion{{UID: "uid-a", Version: "v2"}, {UID: "uid-a", Version: "v1"}, {UID: "uid-b", Version: "v1"}}, pairs)
}

func Test_chunkUUIDVersions(t *testing.T) {
	pairs := make([]UUIDVersion, offloadPageChunkSize*2+1)
	for i := range pairs {
		pairs[i] = UUIDVersion{UID: fmt.Sprintf("uid-%d", i), Version: "v1"}
	}
	chunks := chunkUUIDVersions(pairs, offloadPageChunkSize)
	require.Len(t, chunks, 3)
	assert.Len(t, chunks[0], offloadPageChunkSize)
	assert.Len(t, chunks[1], offloadPageChunkSize)
	assert.Len(t, chunks[2], 1)
	var reassembled []UUIDVersion
	for _, chunk := range chunks {
		assert.LessOrEqual(t, len(chunk), offloadPageChunkSize)
		reassembled = append(reassembled, chunk...)
	}
	assert.Equal(t, pairs, reassembled)
	assert.Empty(t, chunkUUIDVersions(nil, offloadPageChunkSize))
}

func Test_offloadPairsCond(t *testing.T) {
	// Two versions of one uid must stay two exact matches, or the older version would be read too.
	cond := offloadPairsCond([]UUIDVersion{{UID: "uid-a", Version: "v2"}, {UID: "uid-a", Version: "v1"}})
	require.Len(t, cond.Expressions(), 2)
	var got []UUIDVersion
	for _, expr := range cond.Expressions() {
		and, ok := expr.(*db.AndExpr)
		require.True(t, ok, "each pair is a conjunction of its uid and version")
		fields := map[string]string{}
		for _, part := range and.Expressions() {
			for key, value := range part.(db.Cond) {
				fields[fmt.Sprint(key)] = fmt.Sprint(value)
			}
		}
		require.Len(t, fields, 2, "a pair matches both its columns")
		got = append(got, UUIDVersion{UID: fields["uid"], Version: fields["version"]})
	}
	assert.Equal(t, []UUIDVersion{{UID: "uid-a", Version: "v2"}, {UID: "uid-a", Version: "v1"}}, got)
}

func Test_nodeOffloadRepo_ListByUIDVersionsWithoutPairs(t *testing.T) {
	// No statement is built, so a repository without a session is enough to tell that an empty page
	// reads nothing.
	repo := &nodeOffloadRepo{}
	nodes, err := repo.ListByUIDVersions(context.Background(), "default", nil)
	require.NoError(t, err)
	assert.Empty(t, nodes)
	nodes, err = repo.ListByUIDVersions(context.Background(), "default", []UUIDVersion{{UID: "", Version: "v1"}, {UID: "uid-a", Version: ""}})
	require.NoError(t, err)
	assert.Empty(t, nodes)
}

func Test_explosiveOffloadNodeStatusRepo_ListByUIDVersions(t *testing.T) {
	_, err := ExplosiveOffloadNodeStatusRepo.(OffloadNodeStatusBulkReader).ListByUIDVersions(context.Background(), "default", []UUIDVersion{{UID: "uid-a", Version: "v1"}})
	assert.ErrorIs(t, err, ErrOffloadNotSupported)
}
