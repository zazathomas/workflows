package api

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	forkcontracts "github.com/argoproj/argo-workflows/v4/hack/fork-contracts"
)

const forkContractImage = "docker.io/library/busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec"

// TestForkContractRunnerWorker pins the worker protocol: request and response
// encodings, the exact proof, rotation and job-spec canonical strings, and the
// rejection behaviour invalid input must keep.
func TestForkContractRunnerWorker(t *testing.T) {
	doc, err := forkcontracts.Load("runner-worker")
	require.NoError(t, err)

	fixed := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	runnerID := "r-11111111111111111111111111111111"
	zeroKey := ed25519.PublicKey(make([]byte, ed25519.PublicKeySize))
	zeroKeyBase64 := base64.StdEncoding.EncodeToString(zeroKey)
	jobSpec := JobSpec{
		ID: "job-1", Pool: "build", Attempt: 1,
		Deadline: fixed.Add(time.Hour),
		Workflow: WorkflowRef{UID: "uid-1", Name: "run", Namespace: "builds"},
		NodeID:   "run.step",
		Task: JobTemplate{
			Image:   forkContractImage,
			Command: []string{"sh"},
			Args:    []string{"-c", "echo hi"},
			Env:     []EnvVar{{Name: "GREETING", Value: "hello"}},
			Inputs:  JobInputs{Artifacts: []JobArtifact{{Name: "input", Path: "/work/input"}}},
			Outputs: JobOutputs{
				Parameters: []JobOutputParameter{{Name: "result", Path: "/work/result"}},
				Artifacts:  []JobArtifact{{Name: "main-logs", Path: "/work/main.log"}},
			},
		},
		Credentials:   []string{"registry"},
		RunnerID:      runnerID,
		Token:         strings.Repeat("0123456789abcdef", 4),
		IdentityToken: "header.payload.signature",
		SpecSignature: "compact.jws.signature",
	}

	requests := map[string]any{
		"enrol-request": EnrolRequest{
			JoinToken: "ajt_" + strings.Repeat("0", 64),
			PublicKey: zeroKeyBase64,
			Hostname:  "linux-gpu-1",
			Version:   "1.0.0",
			Flavour:   "runner",
			Labels:    []string{"arm64", "gpu"},
		},
		"job-spec":          jobSpec,
		"heartbeat-request": HeartbeatRequest{JobID: "job-1", Token: "token-1"},
		"result-request":    ResultRequest{JobID: "job-1", Token: "token-1", Result: Result{Phase: PhaseSucceeded, Message: "done", OutputParameters: []OutputParameter{{Name: "result", Value: "42"}}}},
		"log-chunk-request": LogChunkRequest{Offset: 10, Data: []byte("hello")},
		"rotate-request":    RotateRequest{PublicKey: zeroKeyBase64, Timestamp: "2026-04-01T12:00:00Z", Proof: "compact.jws.value"},
	}
	responses := map[string]any{
		"enrol-response":              EnrolResponse{RunnerID: runnerID, Pool: "build", HeartbeatInterval: DefaultHeartbeatInterval.String()},
		"claim-response-empty":        ClaimResponse{},
		"heartbeat-response-continue": HeartbeatResponse{Continue: true},
		"heartbeat-response-stop":     HeartbeatResponse{Continue: false, Reason: "job cancelled"},
	}

	for _, wire := range doc.Requests {
		t.Run("request/"+wire.Name, func(t *testing.T) {
			value, ok := requests[wire.Name]
			require.True(t, ok, "fixture request %q has no implementation value", wire.Name)
			raw, err := json.Marshal(value)
			require.NoError(t, err)
			require.NoError(t, forkcontracts.CheckWire([]byte(wire.JSON), raw))
			require.NoError(t, forkcontracts.CheckFields(raw, wire.Fields))
			require.NoError(t, forkcontracts.CheckExcluded(raw, wire.ExcludedSensitive))
		})
	}
	for _, wire := range doc.Responses {
		t.Run("response/"+wire.Name, func(t *testing.T) {
			value, ok := responses[wire.Name]
			require.True(t, ok, "fixture response %q has no implementation value", wire.Name)
			raw, err := json.Marshal(value)
			require.NoError(t, err)
			require.NoError(t, forkcontracts.CheckWire([]byte(wire.JSON), raw))
			require.NoError(t, forkcontracts.CheckFields(raw, wire.Fields))
			require.NoError(t, forkcontracts.CheckExcluded(raw, wire.ExcludedSensitive))
		})
	}

	canonicals := map[string]string{
		"request-proof": ProofCanonical("POST", APIPathPrefix+"/claim", "pool=build",
			BodyHash([]byte(`{"x":1}`)), "2026-04-01T12:00:00Z", "00112233445566778899aabbccddeeff"),
		"rotate-proof": RotateProofCanonical(runnerID, zeroKey, "2026-04-01T12:00:00Z"),
	}
	minimal := &JobSpec{ID: "job-1"}
	canonical, err := specSignatureCanonical(minimal)
	require.NoError(t, err)
	canonicals["job-spec-signature"] = SpecSignatureVersion + "\n" + canonical
	for _, pinned := range doc.Canonical {
		t.Run("canonical/"+pinned.Name, func(t *testing.T) {
			message, ok := canonicals[pinned.Name]
			require.True(t, ok, "fixture canonical %q has no implementation value", pinned.Name)
			assert.Equal(t, pinned.Message, message)
		})
	}
	assert.NotContains(t, canonicals["job-spec-signature"], "specSignature", "the signature field is cleared before signing")

	keyA := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{1}, ed25519.SeedSize))
	keyB := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{2}, ed25519.SeedSize))
	publicA := keyA.Public().(ed25519.PublicKey)
	publicB := keyB.Public().(ed25519.PublicKey)

	// The signed canonical strings verify with the public key they name.
	proof, err := SignProof(keyA, canonicals["request-proof"])
	require.NoError(t, err)
	payload, err := VerifyProofJWS(proof, publicA)
	require.NoError(t, err)
	assert.Equal(t, canonicals["request-proof"], string(payload))

	specSignature, err := SignJobSpec(keyA, &jobSpec)
	require.NoError(t, err)
	assert.True(t, VerifyJobSpecSignature(&jobSpec, specSignature, []ed25519.PublicKey{publicA}))

	newKey := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{3}, ed25519.SeedSize))
	rotation, err := NewRotateRequest(newKey, runnerID, fixed)
	require.NoError(t, err)
	stamp, err := ParseProofTimestamp(rotation.Timestamp)
	require.NoError(t, err)
	newPublic := newKey.Public().(ed25519.PublicKey)
	require.NoError(t, VerifyRotateProof(runnerID, newPublic, stamp, rotation.Proof))

	errJobSpec := errors.New("job spec signature did not verify")
	verifySignedSpec := func(spec *JobSpec, signature string, keys ...ed25519.PublicKey) error {
		if VerifyJobSpecSignature(spec, signature, keys) {
			return nil
		}
		return errJobSpec
	}
	rejections := map[string]func() error{
		"invalid-public-key": func() error {
			_, err := DecodePublicKey(base64.StdEncoding.EncodeToString(make([]byte, ed25519.PublicKeySize-1)))
			return err
		},
		"job-spec-wrong-key": func() error {
			return verifySignedSpec(&jobSpec, specSignature, publicB)
		},
		"job-spec-tampered": func() error {
			tampered := jobSpec
			tampered.NodeID = "run.other"
			return verifySignedSpec(&tampered, specSignature, publicA)
		},
		"rotation-proof-other-key": func() error {
			return VerifyRotateProof(runnerID, publicB, stamp, rotation.Proof)
		},
		"result-invalid-phase": func() error {
			return (&Result{Phase: "Unknown"}).Validate()
		},
		"proof-wrong-canonical": func() error {
			other := ProofCanonical("POST", APIPathPrefix+"/result", "", BodyHash(nil), "2026-04-01T12:00:00Z", "00112233445566778899aabbccddeeff")
			verified, err := VerifyProofJWS(proof, publicA)
			if err != nil {
				return err
			}
			if string(verified) != other {
				return errors.New("proof does not cover this request")
			}
			return nil
		},
	}
	for _, rejection := range doc.Rejections {
		t.Run("rejection/"+rejection.Name, func(t *testing.T) {
			check, ok := rejections[rejection.Name]
			require.True(t, ok, "fixture rejection %q has no implementation check", rejection.Name)
			require.ErrorContains(t, check(), rejection.Error)
		})
	}
}
