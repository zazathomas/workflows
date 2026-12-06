package runner

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

// Client.Rotate sends the new public key with a proof of possession made by
// the new private key, in a request signed with the current key: the broker
// can verify both from what is on the wire.
func TestClientRotateProvesPossessionOfNewKey(t *testing.T) {
	const runnerID = "runner-1"
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	oldPublicKey, oldKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)

	var (
		raw       []byte
		proofHead string
		path      string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		raw, _ = io.ReadAll(r.Body)
		proofHead = r.Header.Get(api.ProofHeader)
		assert.Equal(t, runnerID, r.Header.Get(api.RunnerIDHeader))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client, err := NewClient(server.URL, oldKey, runnerID)
	require.NoError(t, err)
	client.now = func() time.Time { return now }

	newPublicKey, newKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	require.NoError(t, client.Rotate(t.Context(), newKey))

	// Signed by the current (old) key, over exactly this request.
	require.Equal(t, api.APIPathPrefix+"/rotate", path)
	parts := strings.Split(proofHead, " ")
	require.Len(t, parts, 3)
	payload, err := api.VerifyProofJWS(parts[0], oldPublicKey)
	require.NoError(t, err, "the request must be signed with the current key")
	assert.Equal(t, api.ProofCanonical(http.MethodPost, path, "", api.BodyHash(raw), parts[1], parts[2]), string(payload))

	// The body carries the new key and a proof of possession of it.
	var req api.RotateRequest
	require.NoError(t, json.Unmarshal(raw, &req))
	key, err := api.DecodePublicKey(req.PublicKey)
	require.NoError(t, err)
	assert.Equal(t, newPublicKey, key)
	ts, err := api.ParseProofTimestamp(req.Timestamp)
	require.NoError(t, err)
	assert.Equal(t, now, ts)
	require.NoError(t, api.VerifyRotateProof(runnerID, key, ts, req.Proof), "the broker must be able to verify the proof from the request alone")
}

// A key of the wrong size is refused before anything is sent: the broker
// would otherwise register a key the runner cannot use.
func TestClientRotateRejectsMalformedKey(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	_, oldKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	client, err := NewClient(server.URL, oldKey, "runner-1")
	require.NoError(t, err)

	assert.Error(t, client.Rotate(t.Context(), ed25519.PrivateKey("too short")))
	assert.Zero(t, calls)
}
