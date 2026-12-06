package api

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
)

func mustPlugin(t *testing.T, body string) *wfv1.Plugin {
	t.Helper()
	p := &wfv1.Plugin{}
	require.NoError(t, json.Unmarshal([]byte(body), p))
	return p
}

func TestParseRunnerTemplateValid(t *testing.T) {
	p := mustPlugin(t, `{"runner": {
		"pool": "build",
		"image": "docker.io/library/busybox:1.37",
		"command": ["echo"],
		"args": ["hi"],
		"env": [{"name": "FOO", "value": "bar"}, {"name": "TOKEN", "secretKeyRef": {"name": "build-creds", "key": "token"}}],
		"credentials": ["registry-login", "prod-api"],
		"resources": {"cpuMillis": 250, "memoryMB": 128},
		"timeout": "90s"
	}}`)
	rt, err := ParseRunnerTemplate(p)
	require.NoError(t, err)
	assert.Equal(t, "build", rt.Pool)
	assert.Equal(t, "docker.io/library/busybox:1.37", rt.Image)
	assert.Equal(t, []string{"registry-login", "prod-api"}, rt.Credentials)
	require.Len(t, rt.Env, 2)
	assert.Equal(t, EnvVar{Name: "TOKEN", SecretKeyRef: &SecretKeySelector{Name: "build-creds", Key: "token"}}, rt.Env[1])
	d, err := rt.TimeoutDuration()
	require.NoError(t, err)
	assert.Equal(t, 90*time.Second, d)
}

func TestParseRunnerTemplateWrongKey(t *testing.T) {
	p := mustPlugin(t, `{"http": {"url": "http://example.com"}}`)
	_, err := ParseRunnerTemplate(p)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `must be "runner"`)
}

func TestParseRunnerTemplateUnknownField(t *testing.T) {
	p := mustPlugin(t, `{"runner": {"pool": "p", "image": "busybox", "oops": true}}`)
	_, err := ParseRunnerTemplate(p)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown field")
}

func TestParseRunnerTemplateInvalid(t *testing.T) {
	for name, body := range map[string]string{
		"missing pool":    `{"runner": {"image": "busybox"}}`,
		"missing image":   `{"runner": {"pool": "p"}}`,
		"bad pool":        `{"runner": {"pool": "a/b/c", "image": "busybox"}}`,
		"bad image":       `{"runner": {"pool": "p", "image": "!!"}}`,
		"bad env":         `{"runner": {"pool": "p", "image": "busybox", "env": [{"name": "1BAD", "value": "x"}]}}`,
		"bad timeout":     `{"runner": {"pool": "p", "image": "busybox", "timeout": "soon"}}`,
		"secret no key":   `{"runner": {"pool": "p", "image": "busybox", "env": [{"name": "S", "secretKeyRef": {"name": "s"}}]}}`,
		"secret both":     `{"runner": {"pool": "p", "image": "busybox", "env": [{"name": "S", "value": "v", "secretKeyRef": {"name": "s", "key": "k"}}]}}`,
		"secret bad name": `{"runner": {"pool": "p", "image": "busybox", "env": [{"name": "S", "secretKeyRef": {"name": "BadName", "key": "k"}}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseRunnerTemplate(mustPlugin(t, body))
			require.Error(t, err)
		})
	}
}

func TestPoolRef(t *testing.T) {
	p, err := ParsePoolRef("build")
	require.NoError(t, err)
	assert.Equal(t, PoolRef{Name: "build"}, p)
	assert.Equal(t, "build", p.String())

	p, err = ParsePoolRef("tenants/build")
	require.NoError(t, err)
	assert.Equal(t, PoolRef{Namespace: "tenants", Name: "build"}, p)
	assert.Equal(t, "tenants/build", p.String())

	_, err = ParsePoolRef("BadName")
	require.Error(t, err)
	_, err = ParsePoolRef("a/b/c")
	require.Error(t, err)
}

func TestIsDigestPinned(t *testing.T) {
	assert.True(t, IsDigestPinned("busybox@sha256:a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2"))
	assert.True(t, IsDigestPinned("docker.io/library/busybox@sha256:a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2"))
	assert.False(t, IsDigestPinned("busybox:1.37"))
	assert.False(t, IsDigestPinned("busybox"))
	assert.False(t, IsDigestPinned("!!"))
}

func TestProofCanonical(t *testing.T) {
	c := ProofCanonical("POST", "/api/v1/extensions/runners/v1/claim", "", BodyHash(nil), "2026-01-02T03:04:05Z", "abc123")
	assert.Equal(t, "argo-runner-proof-v1\nPOST\n/api/v1/extensions/runners/v1/claim\n\n"+
		"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855\n2026-01-02T03:04:05Z\nabc123", c)
	// Binding: every component changes the canonical string.
	assert.NotEqual(t, c, ProofCanonical("GET", "/api/v1/extensions/runners/v1/claim", "", BodyHash(nil), "2026-01-02T03:04:05Z", "abc123"))
	assert.NotEqual(t, c, ProofCanonical("POST", "/api/v1/extensions/runners/v1/claim", "", BodyHash([]byte("x")), "2026-01-02T03:04:05Z", "abc123"))
	assert.NotEqual(t, c, ProofCanonical("POST", "/api/v1/extensions/runners/v1/claim", "job=x&token=y", BodyHash(nil), "2026-01-02T03:04:05Z", "abc123"))
}

func TestTimestamps(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s := NewProofTimestamp(now)
	assert.Equal(t, "2026-01-02T03:04:05Z", s)
	back, err := ParseProofTimestamp(s)
	require.NoError(t, err)
	assert.Equal(t, now, back)
	_, err = ParseProofTimestamp("not a time")
	require.Error(t, err)
}

func TestKeys(t *testing.T) {
	b := make([]byte, 32)
	for i := range b {
		b[i] = byte(i)
	}
	enc := EncodePublicKey(b)
	dec, err := DecodePublicKey(enc)
	require.NoError(t, err)
	assert.Equal(t, b, []byte(dec))
	_, err = DecodePublicKey("!!!")
	require.Error(t, err)
	_, err = DecodePublicKey("aGVsbG8=") // 5 bytes
	require.Error(t, err)
}

func TestHashTokenAndRandomHex(t *testing.T) {
	assert.Equal(t, "a665a45920422f9d417e4867efdc4fb8a04a1f3fff1fa07e998e86f7f7a27ae3", HashToken("123"))
	assert.Len(t, RandomHex(16), 32)
	assert.NotEqual(t, RandomHex(16), RandomHex(16))
}

func TestValidateResult(t *testing.T) {
	require.NoError(t, (&Result{Phase: PhaseSucceeded}).Validate())
	require.NoError(t, (&Result{Phase: PhaseFailed, Message: "exit code 1"}).Validate())
	require.Error(t, (&Result{Phase: "Running"}).Validate())
	require.Error(t, (&Result{Phase: PhaseError, Message: string(make([]byte, MaxMessageBytes+1))}).Validate())
	require.Error(t, (&Result{
		Phase:            PhaseSucceeded,
		OutputParameters: []OutputParameter{{Name: "out", Value: string(make([]byte, MaxOutputParameterBytes+1))}},
	}).Validate())
	require.NoError(t, (&Result{
		Phase:            PhaseSucceeded,
		OutputParameters: []OutputParameter{{Name: "out", Value: string(make([]byte, 128))}},
	}).Validate())
	require.Error(t, (&Result{
		Phase:            PhaseSucceeded,
		OutputParameters: []OutputParameter{{Name: "out", Value: string(make([]byte, MaxTotalOutputBytes))}, {Name: "out2", Value: "x"}},
	}).Validate())
}

func TestExtractOutputs(t *testing.T) {
	tmpl := &wfv1.Template{
		Outputs: wfv1.Outputs{
			Parameters: []wfv1.Parameter{
				{Name: "msg", ValueFrom: &wfv1.ValueFrom{Path: "/work/message.txt"}},
				{Name: "literal", Value: wfv1.AnyStringPtr("v")},
			},
			Artifacts: []wfv1.Artifact{
				{Name: "bundle", Path: "/work/out/bundle.tgz"},
				{Name: "no-path"},
			},
		},
	}
	out := ExtractOutputs(tmpl)
	require.Len(t, out.Parameters, 1)
	assert.Equal(t, "msg", out.Parameters[0].Name)
	assert.Equal(t, "/work/message.txt", out.Parameters[0].Path)
	require.Len(t, out.Artifacts, 1)
	assert.Equal(t, "bundle", out.Artifacts[0].Name)
	assert.Equal(t, "/work/out/bundle.tgz", out.Artifacts[0].Path)

	require.NoError(t, ValidateOutputPath(out.Parameters[0]))
	require.NoError(t, ValidateArtifactPath(out.Artifacts[0]))
	require.Error(t, ValidateOutputPath(JobOutputParameter{Name: "x", Path: "/etc/passwd"}))
	require.Error(t, ValidateArtifactPath(JobArtifact{Name: "x", Path: "/work/../etc/passwd"}))
	require.Error(t, ValidateArtifactPath(JobArtifact{Name: "x", Path: "/workdir/file"}))
	require.Error(t, ValidateArtifactPath(JobArtifact{Name: "", Path: "/work/file"}))
}

func TestExtractInputs(t *testing.T) {
	tmpl := &wfv1.Template{
		Inputs: wfv1.Inputs{
			Artifacts: []wfv1.Artifact{
				{Name: "src", Path: "/work/src"},
				{Name: "no-path"},
			},
		},
	}
	in := ExtractInputs(tmpl)
	require.Len(t, in.Artifacts, 1)
	assert.Equal(t, "src", in.Artifacts[0].Name)
	assert.Equal(t, "/work/src", in.Artifacts[0].Path)
	require.NoError(t, ValidateArtifactPath(in.Artifacts[0]))
}

func TestJobSpecSignature(t *testing.T) {
	spec := &JobSpec{
		ID: "runner-job-abc123-1", Pool: "build", Attempt: 2,
		Workflow: WorkflowRef{UID: "uid", Name: "wf", Namespace: "ns"},
		NodeID:   "node-1",
		Task:     JobTemplate{Image: "docker.io/library/busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec"},
		Token:    "job-token",
	}
	_, signerKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	publicKey := signerKey.Public().(ed25519.PublicKey)
	_, otherKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)

	signature, err := SignJobSpec(signerKey, spec)
	require.NoError(t, err)
	assert.NotEmpty(t, signature)

	// A valid signature verifies against the pinned signer key.
	assert.True(t, VerifyJobSpecSignature(spec, signature, []ed25519.PublicKey{publicKey}))

	// The signature does not survive any change to the spec.
	tampered := *spec
	tampered.Task.Image = "docker.io/library/alpine@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec"
	assert.False(t, VerifyJobSpecSignature(&tampered, signature, []ed25519.PublicKey{publicKey}))

	// A signature by an unpinned key does not verify.
	forged, err := SignJobSpec(otherKey, spec)
	require.NoError(t, err)
	assert.False(t, VerifyJobSpecSignature(spec, forged, []ed25519.PublicKey{publicKey}))

	// Empty signatures and empty key sets never verify.
	assert.False(t, VerifyJobSpecSignature(spec, "", []ed25519.PublicKey{publicKey}))
	assert.False(t, VerifyJobSpecSignature(spec, signature, nil))

	// A request proof is not a job-spec signature (version separation).
	proof, err := BuildProof(signerKey, "POST", "/claim", "", nil, time.Now(), "nonce")
	require.NoError(t, err)
	assert.False(t, VerifyJobSpecSignature(spec, proof, []ed25519.PublicKey{publicKey}))

	// The signature covers the token, attempt and node identity.
	tampered = *spec
	tampered.Attempt = 3
	assert.False(t, VerifyJobSpecSignature(&tampered, signature, []ed25519.PublicKey{publicKey}))
	tampered = *spec
	tampered.Token = "other-token"
	assert.False(t, VerifyJobSpecSignature(&tampered, signature, []ed25519.PublicKey{publicKey}))
}

func TestRotateProofCanonical(t *testing.T) {
	key := make([]byte, ed25519.PublicKeySize)
	for i := range key {
		key[i] = byte(i)
	}
	c := RotateProofCanonical("runner-1", key, "2026-01-02T03:04:05Z")
	assert.Equal(t, "argo-runner-rotate-v1\nrunner-1\n"+
		"000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f\n2026-01-02T03:04:05Z", c)
	// Binding: every component changes the canonical string.
	assert.NotEqual(t, c, RotateProofCanonical("runner-2", key, "2026-01-02T03:04:05Z"))
	assert.NotEqual(t, c, RotateProofCanonical("runner-1", key[1:], "2026-01-02T03:04:05Z"))
	assert.NotEqual(t, c, RotateProofCanonical("runner-1", key, "2026-01-02T03:04:06Z"))
}

func TestRotateProof(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	newPub, newKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	otherPub, otherKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)

	proof, err := BuildRotateProof(newKey, "runner-1", newPub, ts)
	require.NoError(t, err)
	assert.NotEmpty(t, proof)

	// A valid proof verifies for the runner, key and timestamp it was made for.
	require.NoError(t, VerifyRotateProof("runner-1", newPub, ts, proof))

	// It does not verify for any other runner, key or timestamp.
	assert.Error(t, VerifyRotateProof("runner-2", newPub, ts, proof), "another runner")
	assert.Error(t, VerifyRotateProof("runner-1", otherPub, ts, proof), "another key")
	assert.Error(t, VerifyRotateProof("runner-1", newPub, ts.Add(time.Second), proof), "another timestamp")

	// A proof by a key other than the one being registered does not verify...
	otherProof, err := BuildRotateProof(otherKey, "runner-1", otherPub, ts)
	require.NoError(t, err)
	assert.Error(t, VerifyRotateProof("runner-1", newPub, ts, otherProof))
	// ...and a mismatched pair cannot be signed in the first place.
	_, err = BuildRotateProof(otherKey, "runner-1", newPub, ts)
	require.Error(t, err)
	_, err = BuildRotateProof(ed25519.PrivateKey("short"), "runner-1", newPub, ts)
	require.Error(t, err)

	// A request proof is not a rotation proof (domain separation).
	requestProof, err := BuildProof(newKey, "POST", "/rotate", "", nil, ts, "nonce")
	require.NoError(t, err)
	assert.Error(t, VerifyRotateProof("runner-1", newPub, ts, requestProof))

	// Empty proofs and wrong-size keys never verify.
	assert.Error(t, VerifyRotateProof("runner-1", newPub, ts, ""))
	assert.Error(t, VerifyRotateProof("runner-1", newPub[:31], ts, proof))
}

func TestNewRotateRequest(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)

	req, err := NewRotateRequest(privateKey, "runner-1", now)
	require.NoError(t, err)
	assert.Equal(t, EncodePublicKey(publicKey), req.PublicKey)
	assert.Equal(t, "2026-01-02T03:04:05Z", req.Timestamp)

	// Everything the broker needs to verify the rotation is on the wire.
	raw, err := json.Marshal(req)
	require.NoError(t, err)
	var back RotateRequest
	require.NoError(t, json.Unmarshal(raw, &back))
	key, err := DecodePublicKey(back.PublicKey)
	require.NoError(t, err)
	ts, err := ParseProofTimestamp(back.Timestamp)
	require.NoError(t, err)
	require.NoError(t, VerifyRotateProof("runner-1", key, ts, back.Proof))

	_, err = NewRotateRequest(ed25519.PrivateKey("short"), "runner-1", now)
	require.Error(t, err)
}

func TestRunnerTemplateCredentials(t *testing.T) {
	maxLength := strings.Repeat("a", MaxRunnerLabelLength)
	atLimit := make([]string, MaxCredentialsPerJob)
	for i := range atLimit {
		atLimit[i] = fmt.Sprintf("cred-%02d", i)
	}
	overLimit := append(append([]string{}, atLimit...), "one-too-many")
	for name, tc := range map[string]struct {
		credentials []string
		wantErr     string
	}{
		"absent":        {},
		"empty":         {credentials: []string{}},
		"valid":         {credentials: []string{"registry-login", "prod-api", "a1"}},
		"max length":    {credentials: []string{maxLength}},
		"at limit":      {credentials: atLimit},
		"uppercase":     {credentials: []string{"Prod_API"}, wantErr: `credential "Prod_API" is not a valid DNS label`},
		"leading dash":  {credentials: []string{"-nope"}, wantErr: `credential "-nope" is not a valid DNS label`},
		"trailing dash": {credentials: []string{"nope-"}, wantErr: `credential "nope-" is not a valid DNS label`},
		"dots":          {credentials: []string{"prod.api"}, wantErr: `credential "prod.api" is not a valid DNS label`},
		"empty name":    {credentials: []string{""}, wantErr: `credential "" is not a valid DNS label`},
		"too long":      {credentials: []string{maxLength + "a"}, wantErr: fmt.Sprintf("credential %q exceeds %d characters", maxLength+"a", MaxRunnerLabelLength)},
		"duplicate":     {credentials: []string{"a", "b", "a"}, wantErr: `credential "a" is listed twice`},
		"over limit":    {credentials: overLimit, wantErr: fmt.Sprintf("%d credentials exceeds the limit of %d", MaxCredentialsPerJob+1, MaxCredentialsPerJob)},
	} {
		t.Run(name, func(t *testing.T) {
			err := (&RunnerTemplate{Pool: "build", Image: "busybox", Credentials: tc.credentials}).Validate()
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Equal(t, "invalid credentials: "+tc.wantErr, err.Error())
		})
	}
}

func TestRunnerTemplateRejectsCredentialOnEnvVar(t *testing.T) {
	_, err := ParseRunnerTemplate(mustPlugin(t, `{"runner": {"pool": "p", "image": "busybox", "env": [{"name": "TOKEN", "value": "v", "credential": "registry-login"}]}}`))
	require.Error(t, err)
	assert.Equal(t, `env var "TOKEN" must not set credential (the broker tags resolved credential values)`, err.Error())

	// An empty credential is the same as an unset one.
	rt, err := ParseRunnerTemplate(mustPlugin(t, `{"runner": {"pool": "p", "image": "busybox", "env": [{"name": "TOKEN", "value": "v", "credential": ""}]}}`))
	require.NoError(t, err)
	assert.Empty(t, rt.Env[0].Credential)
}

func TestCredentialJSONFields(t *testing.T) {
	// Both fields are omitted when empty, so specs without credentials keep
	// their exact wire form (and signatures made before the fields existed
	// still verify).
	plain, err := json.Marshal(&JobSpec{ID: "j", Task: JobTemplate{Image: "busybox", Env: []EnvVar{{Name: "A", Value: "b"}}}})
	require.NoError(t, err)
	assert.NotContains(t, string(plain), `"credentials"`)
	assert.NotContains(t, string(plain), `"credential"`)

	spec := &JobSpec{
		ID:          "j",
		Credentials: []string{"registry-login"},
		Task: JobTemplate{Image: "busybox", Env: []EnvVar{
			{Name: "REGISTRY_USER", Value: "deploy", Secret: true, Credential: "registry-login"},
			{Name: "PLAIN", Value: "b"},
		}},
	}
	raw, err := json.Marshal(spec)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"id": "j", "pool": "", "attempt": 0, "deadline": "0001-01-01T00:00:00Z", "workflow": {"uid": "", "name": "", "namespace": ""}, "nodeID": "",
		"task": {"image": "busybox", "inputs": {}, "outputs": {}, "env": [
			{"name": "REGISTRY_USER", "value": "deploy", "secret": true, "credential": "registry-login"},
			{"name": "PLAIN", "value": "b"}
		]},
		"credentials": ["registry-login"], "token": ""
	}`, string(raw))
	var back JobSpec
	require.NoError(t, json.Unmarshal(raw, &back))
	assert.Equal(t, spec.Credentials, back.Credentials)
	assert.Equal(t, spec.Task.Env, back.Task.Env)

	// The job-spec signature covers both: the requested names and the tags
	// on the resolved values.
	_, signerKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	publicKey := signerKey.Public().(ed25519.PublicKey)
	signature, err := SignJobSpec(signerKey, spec)
	require.NoError(t, err)
	assert.True(t, VerifyJobSpecSignature(spec, signature, []ed25519.PublicKey{publicKey}))
	tampered := *spec
	tampered.Credentials = nil
	assert.False(t, VerifyJobSpecSignature(&tampered, signature, []ed25519.PublicKey{publicKey}))
	tampered = *spec
	tampered.Task.Env = append([]EnvVar{}, spec.Task.Env...)
	tampered.Task.Env[0].Credential = "other-credential"
	assert.False(t, VerifyJobSpecSignature(&tampered, signature, []ed25519.PublicKey{publicKey}))
}

func TestParseEnvFile(t *testing.T) {
	for name, tc := range map[string]struct {
		input string
		want  []EnvVar
	}{
		"empty file":               {input: ""},
		"only comments and blanks": {input: "# comment\n\n   \n\t# indented comment\n\r\n"},
		"plain values": {
			input: "A=1\nB=two words\nURL=https://host/path?a=b&c=d\n",
			want:  []EnvVar{{Name: "A", Value: "1"}, {Name: "B", Value: "two words"}, {Name: "URL", Value: "https://host/path?a=b&c=d"}},
		},
		"surrounding whitespace": {input: "  A  =  1  \n", want: []EnvVar{{Name: "A", Value: "1"}}},
		"no trailing newline":    {input: "A=1", want: []EnvVar{{Name: "A", Value: "1"}}},
		"crlf line endings":      {input: "A=1\r\nB='two'\r\n", want: []EnvVar{{Name: "A", Value: "1"}, {Name: "B", Value: "two"}}},
		"blank values":           {input: "A=\nB=\n", want: []EnvVar{{Name: "A"}, {Name: "B"}}},
		"export prefix": {
			input: "export A=1\nexport  B=2\nexportC=3\nexport=4\n",
			want:  []EnvVar{{Name: "A", Value: "1"}, {Name: "B", Value: "2"}, {Name: "exportC", Value: "3"}, {Name: "export", Value: "4"}},
		},
		"single quotes are literal": {
			input: "A='lit \\n value'\nB='has \"quotes\" and = signs'\nC=''\n",
			want:  []EnvVar{{Name: "A", Value: `lit \n value`}, {Name: "B", Value: `has "quotes" and = signs`}, {Name: "C"}},
		},
		"double quotes have escapes": {
			input: "A=\"line1\\nline2\"\nB=\"tab\\there\"\nC=\"cr\\rhere\"\nD=\"quote\\\"here\"\nE=\"back\\\\slash\"\nF=\"unknown\\qescape\"\nG=\"\"\nH=\"ends with a backslash\\\\\"\n",
			want: []EnvVar{
				{Name: "A", Value: "line1\nline2"},
				{Name: "B", Value: "tab\there"},
				{Name: "C", Value: "cr\rhere"},
				{Name: "D", Value: `quote"here`},
				{Name: "E", Value: `back\slash`},
				{Name: "F", Value: `unknown\qescape`},
				{Name: "G"},
				{Name: "H", Value: `ends with a backslash\`},
			},
		},
		"duplicate keys are kept in order": {
			input: "A=first\nB=x\nA=second\n",
			want:  []EnvVar{{Name: "A", Value: "first"}, {Name: "B", Value: "x"}, {Name: "A", Value: "second"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ParseEnvFile(strings.NewReader(tc.input))
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestParseEnvFileErrors(t *testing.T) {
	for name, tc := range map[string]struct{ input, wantErr string }{
		"not an assignment":         {"WHAT\n", "line 1: expected KEY=VALUE"},
		"export without a value":    {"export \n", "line 1: expected KEY=VALUE"},
		"name starts with a digit":  {"1BAD=x\n", `line 1: invalid variable name "1BAD"`},
		"empty name":                {"=x\n", `line 1: invalid variable name ""`},
		"dash in name":              {"A-B=x\n", `line 1: invalid variable name "A-B"`},
		"unterminated single quote": {"A='oops\n", "line 1: unterminated single-quoted value"},
		"unterminated double quote": {"A=\"oops\n", "line 1: unterminated double-quoted value"},
		"lone quote":                {"A='\n", "line 1: unterminated single-quoted value"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ParseEnvFile(strings.NewReader(tc.input))
			require.Error(t, err)
			assert.Equal(t, tc.wantErr, err.Error())
			assert.Nil(t, got)
		})
	}

	// Line numbers count comments and blank lines. The message names no
	// file: the caller wraps it with the path.
	_, err := ParseEnvFile(strings.NewReader("# header\n\nOK=1\n\nBROKEN\n"))
	require.Error(t, err)
	assert.Equal(t, "line 5: expected KEY=VALUE", err.Error())
	assert.Equal(t, "/etc/argo-runner/creds.env: line 5: expected KEY=VALUE", fmt.Errorf("%s: %w", "/etc/argo-runner/creds.env", err).Error())
}

func TestParseEnvFileSizeLimit(t *testing.T) {
	atLimit := "A=" + strings.Repeat("x", MaxEnvFileBytes-2)
	vars, err := ParseEnvFile(strings.NewReader(atLimit))
	require.NoError(t, err)
	require.Len(t, vars, 1)
	assert.Len(t, vars[0].Value, MaxEnvFileBytes-2)

	_, err = ParseEnvFile(strings.NewReader(atLimit + "\nB=1"))
	require.Error(t, err)
	assert.Equal(t, fmt.Sprintf("env file exceeds %d byte limit", MaxEnvFileBytes), err.Error())

	// A failing reader is reported as such, not treated as a short file.
	_, err = ParseEnvFile(iotest.ErrReader(errors.New("disk on fire")))
	require.Error(t, err)
	assert.Equal(t, "reading env file: disk on fire", err.Error())
}

func TestValidEnvVarName(t *testing.T) {
	for _, name := range []string{"A", "a", "_", "_private", "a1_B2", "A_"} {
		assert.True(t, ValidEnvVarName(name), name)
	}
	for _, name := range []string{"", "1A", "A-B", "A B", "A.B", "A\n", "Ä", "A=B"} {
		assert.False(t, ValidEnvVarName(name), name)
	}

	// The template validator and the .env parser accept the same names.
	for _, name := range []string{"A", "_", "a1_B2", "1A", "A-B"} {
		templateErr := (&RunnerTemplate{Pool: "p", Image: "busybox", Env: []EnvVar{{Name: name, Value: "v"}}}).Validate()
		_, fileErr := ParseEnvFile(strings.NewReader(name + "=v\n"))
		if ValidEnvVarName(name) {
			assert.NoError(t, templateErr, name)
			assert.NoError(t, fileErr, name)
		} else {
			assert.Error(t, templateErr, name)
			assert.Error(t, fileErr, name)
		}
	}
}

func TestParseEnvValue(t *testing.T) {
	for raw, want := range map[string]string{
		"":                          "",
		"plain value":               "plain value",
		"'literal \\n'":             `literal \n`,
		"''":                        "",
		`""`:                        "",
		`"a\nb"`:                    "a\nb",
		`"a\rb"`:                    "a\rb",
		`"a\tb"`:                    "a\tb",
		`"a\"b"`:                    `a"b`,
		`"a\\b"`:                    `a\b`,
		`"a\qb"`:                    `a\qb`,
		`"ends with a backslash\\"`: `ends with a backslash\`,
	} {
		got, err := ParseEnvValue(raw)
		require.NoError(t, err)
		assert.Equal(t, want, got, "%q", raw)
	}
	for _, raw := range []string{"'", "'open", `"`, `"open`, `'open"`, `"open'`} {
		_, err := ParseEnvValue(raw)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unterminated", "%q", raw)
	}
}
