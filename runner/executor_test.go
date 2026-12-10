package runner

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/util/logging"
)

// fakeDocker records every call and simulates a Docker daemon.
type fakeDocker struct {
	mu sync.Mutex

	pulled        []string
	networks      []string // names of created networks
	internal      map[string]bool
	volumes       []string
	created       []ContainerSpec
	started       []string
	removed       []string
	volumeSizes   map[string]int64
	quotaEnforced bool
	// logs, when set, is the framed Docker log stream the fake daemon
	// returns. logReadSize, when set, makes the stream hand out at most that
	// many bytes per Read, so records (and secrets) are split across reads.
	logs        []byte
	logReadSize int
	// exitCode is the exit code of the container; files maps container path
	// to content. blockUntilCancel makes WaitContainer simulate a container
	// that runs until its context is cancelled.
	exitCode         int
	files            map[string]string
	blockUntilCancel bool
	waitCalls        int
}

func newFakeDocker() *fakeDocker {
	return &fakeDocker{quotaEnforced: true, internal: map[string]bool{}, files: map[string]string{}, volumeSizes: map[string]int64{}}
}

func (f *fakeDocker) PullImage(ctx context.Context, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pulled = append(f.pulled, ref)
	return nil
}

func (f *fakeDocker) CreateNetwork(ctx context.Context, name string, internal bool) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.networks = append(f.networks, name)
	f.internal[name] = internal
	return "net-" + name, nil
}

func (f *fakeDocker) RemoveNetwork(ctx context.Context, id string) error { return nil }

func (f *fakeDocker) CreateVolume(ctx context.Context, name string, sizeMB int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.volumes = append(f.volumes, name)
	f.volumeSizes[name] = sizeMB
	return f.quotaEnforced, nil
}

func (f *fakeDocker) RemoveVolume(ctx context.Context, name string) error { return nil }

func (f *fakeDocker) CreateContainer(ctx context.Context, spec ContainerSpec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, spec)
	return "ctr-1", nil
}

func (f *fakeDocker) StartContainer(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = append(f.started, id)
	return nil
}

func (f *fakeDocker) WaitContainer(ctx context.Context, id string) (int, error) {
	f.mu.Lock()
	f.waitCalls++
	code := f.exitCode
	block := f.blockUntilCancel
	f.mu.Unlock()
	if block {
		<-ctx.Done()
		return code, ctx.Err()
	}
	return code, nil
}

func (f *fakeDocker) StopContainer(ctx context.Context, id string) error { return nil }

func (f *fakeDocker) RemoveContainer(ctx context.Context, id string, force bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, id)
	return nil
}

// ContainerLogs returns the fake job log; like Docker's follow stream it
// ends (EOF) when the container has produced its output.
func (f *fakeDocker) ContainerLogs(ctx context.Context, id string) (io.ReadCloser, error) {
	f.mu.Lock()
	logs, size := f.logs, f.logReadSize
	f.mu.Unlock()
	var stream io.Reader = strings.NewReader("hello from the job\n")
	if len(logs) > 0 {
		stream = bytes.NewReader(logs)
	}
	if size > 0 {
		stream = &chunkedReader{r: stream, size: size}
	}
	return io.NopCloser(stream), nil
}

func (f *fakeDocker) CopyFileToContainer(ctx context.Context, id, filePath string, content io.Reader, size int64) error {
	data, err := io.ReadAll(content)
	if err != nil {
		return err
	}
	if int64(len(data)) != size {
		return fmt.Errorf("streamed %d bytes, header declared %d", len(data), size)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.files == nil {
		f.files = map[string]string{}
	}
	f.files[filePath] = string(data)
	return nil
}

func (f *fakeDocker) CopyFileFromContainer(ctx context.Context, id, filePath string) (io.ReadCloser, error) {
	f.mu.Lock()
	content, ok := f.files[filePath]
	f.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("no such file: %s", filePath)
	}
	return io.NopCloser(strings.NewReader(content)), nil
}

func testJob() *api.JobSpec {
	return &api.JobSpec{
		ID:       "runner-job-abc123-1",
		Pool:     "build",
		Attempt:  1,
		Workflow: api.WorkflowRef{UID: "uid-1", Name: "wf-1", Namespace: "test"},
		NodeID:   "node-1",
		Task: api.JobTemplate{
			Image:   "docker.io/library/busybox@sha256:a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2",
			Command: []string{"sh", "-c"},
			Args:    []string{"echo hello > /work/message.txt"},
			Env:     []api.EnvVar{{Name: "MODE", Value: "release"}},
			Outputs: api.JobOutputs{Parameters: []api.JobOutputParameter{{Name: "msg", Path: "/work/message.txt"}}},
		},
		Token: "job-token",
	}
}

func testPolicy() Policy {
	return Policy{
		AllowedRegistries: []string{"docker.io"},
		RequireDigest:     true,
		AllowRoot:         false,
	}
}

func TestExecutorSuccessAndOutputs(t *testing.T) {
	docker := newFakeDocker()
	docker.files["/work/message.txt"] = "hello\n"
	executor := NewExecutor(docker, testPolicy())
	result := executor.Execute(t.Context(), testJob())

	require.Equal(t, api.PhaseSucceeded, result.Phase, result.Message)
	require.Len(t, result.OutputParameters, 1)
	assert.Equal(t, "hello", result.OutputParameters[0].Value) // trailing newline trimmed

	// Two containers: the workspace init (chowns the fresh root-owned volume
	// to the job user) and the job itself.
	require.Len(t, docker.created, 2)
	init, job := docker.created[0], docker.created[1]
	assert.Equal(t, "0:0", init.User, "the workspace init runs as root to chown the volume")
	assert.Equal(t, []string{"/bin/chown"}, init.Command)
	assert.Equal(t, []string{nonRootUser, api.WorkspacePath}, init.Args)
	assert.Empty(t, init.NetworkID, "the workspace init gets no network")
	// The init container runs an untrusted image, so it is hardened too and
	// gets only the one capability chown needs.
	assert.Equal(t, []string{"ALL"}, init.CapDrop)
	assert.Equal(t, []string{"CHOWN"}, init.CapAdd)
	assert.True(t, init.ReadonlyRootfs, "the init container's rootfs is read-only")
	assert.NotEmpty(t, init.PidsLimit, "the init container has a pids limit")

	// Hardening defaults on the job container.
	assert.Equal(t, nonRootUser, job.User, "jobs run as a non-root user by default")
	assert.NotEmpty(t, job.NetworkID)
	assert.Equal(t, []string{"ALL"}, job.CapDrop)
	assert.True(t, job.ReadonlyRootfs)

	// Per-job internal network and fresh volume, both cleaned up. The volume
	// is created with the operator's workspace quota.
	require.Len(t, docker.networks, 1)
	assert.True(t, docker.internal[docker.networks[0]], "network must be internal by default")
	require.Len(t, docker.volumes, 1)
	assert.Equal(t, int64(defaultWorkspaceMB), docker.volumeSizes[docker.volumes[0]], "the workspace volume requests a quota")
	assert.Len(t, docker.removed, 2, "init and job containers removed")
}

// A succeeded container that did not write a declared output parameter is an
// error: the node must not report Succeeded with a value the rest of the
// workflow references and cannot resolve. A failed container still reports
// whatever it produced.
func TestExecutorMissingOutputParameterFailsTheNode(t *testing.T) {
	docker := newFakeDocker()
	job := testJob()
	job.Task.Outputs.Parameters = append(job.Task.Outputs.Parameters, api.JobOutputParameter{Name: "other", Path: "/work/other.txt"})
	docker.files["/work/message.txt"] = "hello\n"

	result := NewExecutor(docker, testPolicy()).Execute(t.Context(), job)
	assert.Equal(t, api.PhaseError, result.Phase)
	assert.Contains(t, result.Message, "other")
	assert.Contains(t, result.Message, "/work/other.txt")

	// The failed-container path keeps the values it could read.
	docker = newFakeDocker()
	docker.files["/work/message.txt"] = "hello\n"
	docker.exitCode = 2
	result = NewExecutor(docker, testPolicy()).Execute(t.Context(), job)
	assert.Equal(t, api.PhaseFailed, result.Phase)
	require.Len(t, result.OutputParameters, 1)
	assert.Equal(t, "hello", result.OutputParameters[0].Value)
}

// writeWorkspaceTar roots the archive at the workspace and creates the
// intermediate directories, so an input artifact may be placed at a nested
// path instead of only at /work/<file>.
func TestWriteWorkspaceTarCreatesParentDirectories(t *testing.T) {
	var buf bytes.Buffer
	content := "config: true\n"
	require.NoError(t, writeWorkspaceTar(&buf, "/work/src/app/config.yaml", strings.NewReader(content), int64(len(content))))

	tr := tar.NewReader(&buf)
	var entries []string
	var got string
	for {
		header, err := tr.Next()
		if err != nil {
			break
		}
		entries = append(entries, header.Name)
		if header.Typeflag == tar.TypeReg {
			data, err := io.ReadAll(tr)
			require.NoError(t, err)
			got = string(data)
		}
	}
	assert.Equal(t, []string{"src/", "src/app/", "src/app/config.yaml"}, entries)
	assert.Equal(t, content, got)

	// A path outside the workspace is refused rather than escaping it.
	assert.Error(t, writeWorkspaceTar(io.Discard, "/etc/passwd", strings.NewReader("x"), 1))
}

// A directory at an artifact path is not silently reported as a missing file.
func TestTarFileStreamRejectsDirectories(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "out/", Typeflag: tar.TypeDir, Mode: 0o755}))
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "out/file.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1}))
	_, err := tw.Write([]byte("x"))
	require.NoError(t, err)
	require.NoError(t, tw.Close())

	_, err = tarFileStream(bytes.NewReader(buf.Bytes()), "/work/out")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrArtifactNotAFile)
}

func TestExecutorFailureExitCode(t *testing.T) {
	docker := newFakeDocker()
	docker.exitCode = 3
	executor := NewExecutor(docker, testPolicy())
	result := executor.Execute(t.Context(), testJob())

	assert.Equal(t, api.PhaseFailed, result.Phase)
	assert.Contains(t, result.Message, "code 3")
}

func TestExecutorPolicyRejections(t *testing.T) {
	job := testJob()

	// Registry not allowed.
	p := testPolicy()
	p.AllowedRegistries = []string{"registry.example.com"}
	executor := NewExecutor(newFakeDocker(), p)
	result := executor.Execute(t.Context(), job)
	assert.Equal(t, api.PhaseError, result.Phase)
	assert.Contains(t, result.Message, "allow-list")

	// Not digest-pinned.
	p = testPolicy()
	p2 := Policy{AllowedRegistries: []string{"docker.io"}, RequireDigest: true}
	executor = NewExecutor(newFakeDocker(), p2)
	job2 := testJob()
	job2.Task.Image = "docker.io/library/busybox:latest"
	result = executor.Execute(t.Context(), job2)
	assert.Equal(t, api.PhaseError, result.Phase)
	assert.Contains(t, result.Message, "digest")

	// Resource ceiling exceeded.
	p = Policy{AllowedRegistries: []string{"docker.io"}, MaxMemoryMB: 64}
	job3 := testJob()
	job3.Task.Resources = &api.Resources{MemoryMB: 128}
	executor = NewExecutor(newFakeDocker(), p)
	result = executor.Execute(t.Context(), job3)
	assert.Equal(t, api.PhaseError, result.Phase)
	assert.Contains(t, result.Message, "ceiling")
}

func TestExecutorOutputPathTraversalRejected(t *testing.T) {
	docker := newFakeDocker()
	executor := NewExecutor(docker, testPolicy())
	job := testJob()
	job.Task.Outputs.Parameters[0].Path = "/etc/passwd"
	result := executor.Execute(t.Context(), job)
	// The output validation fails after the container ran; the result is an
	// error, and no output escapes the workspace.
	assert.Equal(t, api.PhaseError, result.Phase)
}

func TestFileFromTar(t *testing.T) {
	newTar := func() *bytes.Buffer {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: "message.txt", Mode: 0o644, Size: 6}))
		_, err := tw.Write([]byte("hello\n"))
		require.NoError(t, err)
		require.NoError(t, tw.Close())
		return &buf
	}

	content, err := fileFromTar(newTar(), "/work/message.txt", 1024)
	require.NoError(t, err)
	assert.Equal(t, "hello\n", string(content))

	// Missing file.
	_, err = fileFromTar(newTar(), "/work/other.txt", 1024)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")

	// Oversize.
	_, err = fileFromTar(newTar(), "/work/message.txt", 3)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "limit")
}

func dockerFrame(stream byte, payload string) []byte {
	b := []byte{stream, 0, 0, 0, byte(len(payload) >> 24), byte(len(payload) >> 16), byte(len(payload) >> 8), byte(len(payload))}
	return append(b, payload...)
}

func TestLogDemuxerAcrossReads(t *testing.T) {
	// Two framed records (stdout then stderr) merge in order.
	in := append(append(dockerFrame(1, "hello "), dockerFrame(2, "world\n")...), dockerFrame(1, "tail")...)
	d := &logDemuxer{}
	out, err := d.Decode(in)
	require.NoError(t, err)
	assert.Equal(t, "hello world\ntail", string(out))

	// A plain-text (TTY) stream passes through untouched.
	d = &logDemuxer{}
	out, err = d.Decode([]byte("plain output\n"))
	require.NoError(t, err)
	assert.Equal(t, "plain output\n", string(out))
	out, err = d.Decode([]byte("more plain\n"))
	require.NoError(t, err)
	assert.Equal(t, "more plain\n", string(out))
}

func TestLogDemuxerSplitFrames(t *testing.T) {
	// One record delivered across three reads must not lose or reorder a
	// single byte: this is the case the old per-read decoder dropped.
	record := dockerFrame(1, "a record that spans three reads")
	trailer := dockerFrame(2, "and a second record")
	stream := append(append([]byte{}, record...), trailer...)

	d := &logDemuxer{}
	var got []byte
	for _, chunk := range [][]byte{stream[:3], stream[3:12], stream[12:19], stream[19:]} {
		out, err := d.Decode(chunk)
		require.NoError(t, err)
		got = append(got, out...)
	}
	assert.Equal(t, "a record that spans three readsand a second record", string(got))

	// A read that ends with a complete record plus the header of the next one
	// keeps the decoded record (the old decoder discarded it).
	d = &logDemuxer{}
	first := dockerFrame(1, "first")
	second := dockerFrame(1, "second")
	out, err := d.Decode(append(append([]byte{}, first...), second[:9]...))
	require.NoError(t, err)
	assert.Equal(t, "first", string(out), "the decoded record must survive the partial trailer")
	out, err = d.Decode(second[9:])
	require.NoError(t, err)
	assert.Equal(t, "second", string(out))
}

func TestLogDemuxerPassesThroughUnframedStreams(t *testing.T) {
	// A header that only completes across reads can still be nonsense: the
	// stream is then treated as plain text rather than buffering a "record"
	// that never arrives.
	d := &logDemuxer{}
	out, err := d.Decode([]byte{1, 0, 0})
	require.NoError(t, err)
	assert.Empty(t, out)
	out, err = d.Decode([]byte{0, 0x7f, 0xff, 0xff, 0xff})
	require.NoError(t, err)
	assert.Equal(t, []byte{1, 0, 0, 0, 0x7f, 0xff, 0xff, 0xff}, out, "the buffered bytes are passed through")
	out, err = d.Decode([]byte("plain"))
	require.NoError(t, err)
	assert.Equal(t, "plain", string(out))
}

func TestExecutorSandboxRuntimePreset(t *testing.T) {
	// The operator selects a sandbox runtime through the runner-local
	// policy (deploy/runners/policy-gvisor.json and friends ship presets);
	// the executor must pass it to every job container. The control plane
	// has no field to set or change it.
	for _, preset := range []string{"policy-gvisor.json", "policy-sysbox.json", "policy-kata.json"} {
		policy, err := LoadPolicy("../deploy/runners/" + preset)
		require.NoError(t, err, preset)
		assert.NotEmpty(t, policy.Runtime, preset)
		assert.True(t, policy.RequireDigest, preset)
		assert.False(t, policy.AllowEgress, preset)
	}

	docker := newFakeDocker()
	docker.files["/work/message.txt"] = "hello\n"
	executor := NewExecutor(docker, Policy{AllowedRegistries: []string{"docker.io"}, RequireDigest: true, Runtime: "runsc"})
	result := executor.Execute(t.Context(), testJob())

	require.Equal(t, api.PhaseSucceeded, result.Phase, result.Message)
	require.Len(t, docker.created, 2)
	assert.Equal(t, "runsc", docker.created[1].Runtime, "the job container runs under the policy runtime")
	assert.Equal(t, "runsc", docker.created[0].Runtime, "the workspace init container runs the untrusted image and must also use the sandbox runtime")
}

func TestCountingWriterAbortsOnOverflow(t *testing.T) {
	var buf bytes.Buffer
	w := &countingWriter{w: &buf, limit: 10}
	n, err := w.Write([]byte("123456"))
	require.NoError(t, err)
	assert.Equal(t, 6, n)
	assert.False(t, w.overflow)

	n, err = w.Write([]byte("78901"))
	require.ErrorIs(t, err, errArtifactTooLarge)
	assert.Equal(t, 0, n)
	assert.True(t, w.overflow)
	assert.Equal(t, 6, buf.Len(), "oversized write must not be flushed to disk")
}

func TestExecutorRequiresJobSpecSignature(t *testing.T) {
	// With signer keys pinned, an unsigned job fails without a container
	// being created, and a gate-signed job runs.
	_, gateKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	gatePublic := base64.StdEncoding.EncodeToString(gateKey.Public().(ed25519.PublicKey))

	p := testPolicy()
	p.JobSigners = []string{gatePublic}

	// Unsigned job: refused before any container exists.
	docker := newFakeDocker()
	executor := NewExecutor(docker, p)
	result := executor.Execute(t.Context(), testJob())
	assert.Equal(t, api.PhaseError, result.Phase)
	assert.Contains(t, result.Message, "signature")
	assert.Empty(t, docker.created, "no container may be created for an unsigned job")

	// Gate-signed job: runs.
	job := testJob()
	signature, err := api.SignJobSpec(gateKey, job)
	require.NoError(t, err)
	job.SpecSignature = signature
	docker = newFakeDocker()
	docker.files["/work/message.txt"] = "hello\n"
	executor = NewExecutor(docker, p)
	result = executor.Execute(t.Context(), job)
	assert.Equal(t, api.PhaseSucceeded, result.Phase, result.Message)
	assert.Len(t, docker.created, 2)

	// A signature by an unpinned key: refused.
	_, rogueKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	job = testJob()
	job.SpecSignature, err = api.SignJobSpec(rogueKey, job)
	require.NoError(t, err)
	executor = NewExecutor(newFakeDocker(), p)
	result = executor.Execute(t.Context(), job)
	assert.Equal(t, api.PhaseError, result.Phase)
	assert.Contains(t, result.Message, "signature")

	// A malformed pinned key fails the policy load, never silently passes.
	bad := testPolicy()
	bad.JobSigners = []string{"not-base64!!"}
	executor = NewExecutor(newFakeDocker(), bad)
	result = executor.Execute(t.Context(), testJob())
	assert.Equal(t, api.PhaseError, result.Phase)
	assert.Contains(t, result.Message, "jobSigners")
}

func TestExecutorInjectsIdentityToken(t *testing.T) {
	// Workload identity: the short-lived per-job OIDC token arrives in the
	// claim and is injected into the job container's environment.
	docker := newFakeDocker()
	docker.files["/work/message.txt"] = "hello\n"
	executor := NewExecutor(docker, testPolicy())
	job := testJob()
	job.IdentityToken = "eyJhbGciOiJFZERTQSJ9.fake.signature"
	result := executor.Execute(t.Context(), job)

	require.Equal(t, api.PhaseSucceeded, result.Phase, result.Message)
	require.Len(t, docker.created, 2)
	jobContainer := docker.created[1]
	assert.Contains(t, jobContainer.Env, api.IdentityTokenEnv+"=eyJhbGciOiJFZERTQSJ9.fake.signature")
}

// fakeTransfers records artifact and log traffic (the runner's side of the
// argo-server artifact endpoints).
type fakeTransfers struct {
	mu      sync.Mutex
	inputs  map[string]string
	uploads map[string]string
	sizes   map[string]int64
	logs    []api.LogChunkRequest
}

func newFakeTransfers() *fakeTransfers {
	return &fakeTransfers{inputs: map[string]string{}, uploads: map[string]string{}, sizes: map[string]int64{}}
}

func (f *fakeTransfers) DownloadArtifact(ctx context.Context, jobID, token, name string, dst io.Writer) error {
	f.mu.Lock()
	content, ok := f.inputs[name]
	f.mu.Unlock()
	if !ok {
		return fmt.Errorf("no input artifact %q", name)
	}
	_, err := dst.Write([]byte(content))
	return err
}

func (f *fakeTransfers) UploadArtifact(ctx context.Context, jobID, token, name string, content io.ReadSeeker, size int64) error {
	data, err := io.ReadAll(content)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploads[name] = string(data)
	f.sizes[name] = size
	return nil
}

func (f *fakeTransfers) AppendLog(ctx context.Context, jobID, token string, offset int64, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logs = append(f.logs, api.LogChunkRequest{Offset: offset, Data: append([]byte(nil), data...)})
	return nil
}

func TestExecutorAppliesDefaultResourceLimits(t *testing.T) {
	// A job that omits resources must still get limits: the workflow author
	// is untrusted, so omitting the field is the easiest way to ask for an
	// unbounded container.
	docker := newFakeDocker()
	docker.files["/work/message.txt"] = "hello\n"
	executor := NewExecutor(docker, Policy{AllowedRegistries: []string{"docker.io"}, RequireDigest: true})
	result := executor.Execute(t.Context(), testJob())
	require.Equal(t, api.PhaseSucceeded, result.Phase, result.Message)
	job := docker.created[1]
	assert.Equal(t, int64(defaultJobCPUMillis), job.CPUMillis)
	assert.Equal(t, int64(defaultJobMemoryMB), job.MemoryMB)

	// An explicit request wins, and the operator's ceiling still clamps it.
	job2 := testJob()
	job2.Task.Resources = &api.Resources{CPUMillis: 500, MemoryMB: 256}
	docker = newFakeDocker()
	docker.files["/work/message.txt"] = "hello\n"
	executor = NewExecutor(docker, Policy{AllowedRegistries: []string{"docker.io"}, RequireDigest: true})
	require.Equal(t, api.PhaseSucceeded, executor.Execute(t.Context(), job2).Phase)
	assert.Equal(t, int64(500), docker.created[1].CPUMillis)
	assert.Equal(t, int64(256), docker.created[1].MemoryMB)

	// Defaults never exceed the ceiling either.
	docker = newFakeDocker()
	docker.files["/work/message.txt"] = "hello\n"
	executor = NewExecutor(docker, Policy{AllowedRegistries: []string{"docker.io"}, RequireDigest: true, DefaultCPUMillis: 8000, MaxCPUMillis: 2000})
	require.Equal(t, api.PhaseSucceeded, executor.Execute(t.Context(), testJob()).Phase)
	assert.Equal(t, int64(2000), docker.created[1].CPUMillis)
}

func TestExecutorExplicitWorkspaceQuota(t *testing.T) {
	docker := newFakeDocker()
	docker.files["/work/message.txt"] = "hello"
	policy := testPolicy()
	docker.quotaEnforced = false
	policy.WorkspaceMB = 32
	result := NewExecutor(docker, policy).Execute(t.Context(), testJob())
	require.Equal(t, api.PhaseError, result.Phase)
	require.Empty(t, docker.created)
	require.Contains(t, result.Message, "workspaceMB")
	policy.AllowUnenforcedWorkspaceQuota = true
	result = NewExecutor(docker, policy).Execute(t.Context(), testJob())
	require.Equal(t, api.PhaseSucceeded, result.Phase, result.Message)
}

func TestExecutorWarnsWhenWorkspaceQuotaUnsupported(t *testing.T) {
	// The daemon reports that it cannot enforce the quota: the job still
	// runs, and the executor asks the operator's logger to warn.
	docker := newFakeDocker()
	docker.files["/work/message.txt"] = "hello\n"
	var warned bool
	log := &recordingLogger{Logger: logging.NewTestLogger(logging.Info, logging.Text), onWarn: func() { warned = true }}
	docker.quotaEnforced = false
	policy := testPolicy()
	result := NewExecutor(docker, policy).WithLogger(log).Execute(t.Context(), testJob())
	require.Equal(t, api.PhaseError, result.Phase)
	require.Empty(t, docker.created)
	policy.AllowUnenforcedWorkspaceQuota = true
	result = NewExecutor(docker, policy).WithLogger(log).Execute(t.Context(), testJob())
	require.Equal(t, api.PhaseSucceeded, result.Phase, result.Message)
	assert.True(t, warned, "an unenforced workspace quota must warn")
}

func TestExecutorRedactsSecretValuesFromLogs(t *testing.T) {
	docker := newFakeDocker()
	docker.files["/work/message.txt"] = "hello\n"
	docker.logs = dockerFrame(1, "token=s3cr3t-value and auth s3cr3t-value\n")
	transfers := newFakeTransfers()
	// A Secret value only reaches the runner tagged with a credential the job
	// requested and the policy allows; that is what the broker delivers.
	p := testPolicy()
	p.Credentials = []string{"registry"}
	executor := NewExecutor(docker, p).WithTransfers(transfers)

	job := testJob()
	job.Credentials = []string{"registry"}
	job.Task.Env = append(job.Task.Env, api.EnvVar{Name: "TOKEN", Value: "s3cr3t-value", Secret: true, Credential: "registry"})
	result := executor.Execute(t.Context(), job)
	require.Equal(t, api.PhaseSucceeded, result.Phase, result.Message)

	require.NotEmpty(t, transfers.logs)
	var logged []byte
	for _, chunk := range transfers.logs {
		logged = append(logged, chunk.Data...)
	}
	assert.NotContains(t, string(logged), "s3cr3t-value", "the secret value must not reach the server")
	assert.Contains(t, string(logged), redacted)
	assert.Contains(t, string(logged), "token=")
}

// chunkedReader hands out its bytes in reads of at most size bytes, the way
// a Docker stream splits log records across Read calls.
type chunkedReader struct {
	r    io.Reader
	size int
}

func (c *chunkedReader) Read(p []byte) (int, error) {
	if len(p) > c.size {
		p = p[:c.size]
	}
	return c.r.Read(p)
}

// uploadedLog concatenates the recorded log chunks, checking that their
// offsets are contiguous from zero: the server rejects gaps, so held-back
// bytes must be counted only once they are uploaded.
func uploadedLog(t *testing.T, chunks []api.LogChunkRequest) string {
	t.Helper()
	var out []byte
	for i, chunk := range chunks {
		require.Equal(t, int64(len(out)), chunk.Offset, "offset of chunk %d", i)
		out = append(out, chunk.Data...)
	}
	return string(out)
}

// A secret whose bytes fall across two Docker records (two writes by the job)
// is redacted whole: redacting each decoded chunk on its own would upload
// both halves. The reads split the records as well, so the demuxer and the
// redaction holdback are both exercised.
func TestExecutorRedactsSecretSplitAcrossReads(t *testing.T) {
	const secret = "s3cr3t-value-split"
	docker := newFakeDocker()
	docker.files["/work/message.txt"] = "hello\n"
	docker.logs = append(dockerFrame(1, "token=s3c"), dockerFrame(2, "r3t-value-split done\n")...)
	docker.logReadSize = 10
	transfers := newFakeTransfers()

	p := testPolicy()
	p.Credentials = []string{"registry"}
	job := testJob()
	job.Credentials = []string{"registry"}
	job.Task.Env = append(job.Task.Env, api.EnvVar{Name: "TOKEN", Value: secret, Secret: true, Credential: "registry"})

	result := NewExecutor(docker, p).WithTransfers(transfers).Execute(t.Context(), job)
	require.Equal(t, api.PhaseSucceeded, result.Phase, result.Message)

	require.GreaterOrEqual(t, len(transfers.logs), 1, "redacted log is uploaded")
	for i, chunk := range transfers.logs {
		assert.NotContains(t, string(chunk.Data), "s3c", "not even the first half of the secret may be uploaded (chunk %d)", i)
	}
	assert.Equal(t, "token="+redacted+" done\n", uploadedLog(t, transfers.logs))
}

// Output that follows the redacted secrets is held back like any other tail
// and must still reach the server when the stream ends, byte for byte. This
// stream is plain text (a TTY container), so nothing is demuxed.
func TestExecutorFlushesHeldBackLogOnEOF(t *testing.T) {
	const log = "first line\nsecond line\n"
	docker := newFakeDocker()
	docker.files["/work/message.txt"] = "hello\n"
	docker.logs = []byte(log)
	transfers := newFakeTransfers()

	p := testPolicy()
	p.Credentials = []string{"registry"}
	job := testJob()
	job.Credentials = []string{"registry"}
	job.Task.Env = append(job.Task.Env, api.EnvVar{Name: "TOKEN", Value: "a-long-secret-value", Secret: true, Credential: "registry"})

	result := NewExecutor(docker, p).WithTransfers(transfers).Execute(t.Context(), job)
	require.Equal(t, api.PhaseSucceeded, result.Phase, result.Message)

	require.GreaterOrEqual(t, len(transfers.logs), 1, "the held-back stream is flushed on EOF")
	assert.Equal(t, log, uploadedLog(t, transfers.logs))
}

// Rapid small Docker log reads are coalesced into larger broker uploads so
// chatty containers do not trigger one signed HTTP POST per line.
func TestExecutorCoalescesSmallLogReads(t *testing.T) {
	docker := newFakeDocker()
	docker.files["/work/message.txt"] = "hello\n"
	var want strings.Builder
	for i := range 200 {
		line := fmt.Sprintf("line %03d: build step output\n", i)
		want.WriteString(line)
		docker.logs = append(docker.logs, dockerFrame(1, line)...)
	}
	docker.logReadSize = 16
	transfers := newFakeTransfers()

	result := NewExecutor(docker, testPolicy()).WithTransfers(transfers).Execute(t.Context(), testJob())
	require.Equal(t, api.PhaseSucceeded, result.Phase, result.Message)

	assert.Less(t, len(transfers.logs), 10, "hundreds of tiny reads should coalesce into a handful of chunks")
	assert.Equal(t, want.String(), uploadedLog(t, transfers.logs))
}

// A Secret value too short to redact does not turn unrelated log text into
// [REDACTED]. The executor warns at job start, naming the variable and never
// the value.
func TestExecutorSkipsShortSecretsWithWarning(t *testing.T) {
	docker := newFakeDocker()
	docker.files["/work/message.txt"] = "hello\n"
	docker.logs = dockerFrame(1, "xy marks the spot\n")
	transfers := newFakeTransfers()
	hook := logging.NewTestHook()

	p := testPolicy()
	p.Credentials = []string{"registry"}
	job := testJob()
	job.Credentials = []string{"registry"}
	job.Task.Env = append(job.Task.Env, api.EnvVar{Name: "PIN", Value: "xy", Secret: true, Credential: "registry"})

	executor := NewExecutor(docker, p).WithTransfers(transfers).WithLogger(logging.NewTestLogger(logging.Warn, logging.Text, hook))
	result := executor.Execute(t.Context(), job)
	require.Equal(t, api.PhaseSucceeded, result.Phase, result.Message)

	assert.Equal(t, "xy marks the spot\n", uploadedLog(t, transfers.logs), "a short secret is left in the stream")

	var warned bool
	for _, entry := range hook.AllEntries() {
		if entry.Level != logging.Warn || entry.Fields["env"] != "PIN" {
			continue
		}
		warned = true
		assert.NotContains(t, entry.Msg, "xy", "the warning must not reveal the value")
		assert.Contains(t, entry.Msg, "redacted")
	}
	assert.True(t, warned, "the operator must be told which variable cannot be redacted")
}

// The redaction holdback keeps a secret out of the upload whatever the read
// boundaries: one byte per read is the worst case.
func TestLogRedactorAcrossReadBoundaries(t *testing.T) {
	const log = "open secret-token close secret-token end"
	const want = "open [REDACTED] close [REDACTED] end"
	for _, size := range []int{1, 2, 3, 5, 8, 11, 12, 13, 64} {
		var got []byte
		r := newLogRedactor([]string{"super-secret-token-longer", "secret-token"})
		for i := 0; i < len(log); i += size {
			got = append(got, r.Feed([]byte(log[i:min(i+size, len(log))]))...)
		}
		got = append(got, r.Flush()...)
		assert.Equal(t, want, string(got), "reads of %d bytes", size)
	}
}

// The holdback window is one byte shorter than the longest secret, so a
// secret that begins at the very end of a read is never split: "open secret"
// could still become the secret, so nothing is uploaded until more bytes
// arrive. Without secrets nothing is held back.
func TestLogRedactorHoldsBackTail(t *testing.T) {
	r := newLogRedactor([]string{"secret-token"})
	assert.Empty(t, string(r.Feed([]byte("open sec"))))
	assert.Empty(t, string(r.Feed([]byte("ret"))))
	assert.Equal(t, "open ", string(r.Feed([]byte("-token "))))
	assert.Equal(t, redacted+" ", string(r.Flush()))
	assert.Empty(t, r.Flush(), "the tail is released once")

	r = newLogRedactor(nil)
	assert.Equal(t, "plain", string(r.Feed([]byte("plain"))))
	assert.Empty(t, r.Flush())
}

func TestExecutorStreamsArtifacts(t *testing.T) {
	docker := newFakeDocker()
	docker.files["/work/message.txt"] = "hello\n"
	docker.files["/work/out.txt"] = "artifact-content"
	transfers := newFakeTransfers()
	transfers.inputs["in"] = "input-content"

	job := testJob()
	job.Task.Inputs = api.JobInputs{Artifacts: []api.JobArtifact{{Name: "in", Path: "/work/in.txt"}}}
	job.Task.Outputs.Artifacts = []api.JobArtifact{{Name: "out", Path: "/work/out.txt"}}

	executor := NewExecutor(docker, testPolicy()).WithTransfers(transfers)
	result := executor.Execute(t.Context(), job)
	require.Equal(t, api.PhaseSucceeded, result.Phase, result.Message)

	// The input was staged into the container, the output uploaded.
	assert.Equal(t, "input-content", docker.files["/work/in.txt"])
	assert.Equal(t, "artifact-content", transfers.uploads["out"])
	assert.Equal(t, int64(len("artifact-content")), transfers.sizes["out"])
}

func TestPolicyMountsValidation(t *testing.T) {
	valid := Policy{
		AllowedRegistries: []string{"docker.io"},
		ReadOnlyMounts: []string{
			"/etc/argo-runner/ssh:/run/creds/ssh",
			"/etc/argo-runner/ansible.env:/run/creds/ansible.env:ro",
		},
		WritableMounts: []string{
			"/var/lib/argo-runner/out:/out",
			"/var/lib/argo-runner/cache:/cache:rw",
		},
	}
	binds, err := valid.normalizedMounts()
	require.NoError(t, err)
	assert.Equal(t, []string{
		"/etc/argo-runner/ssh:/run/creds/ssh:ro",
		"/etc/argo-runner/ansible.env:/run/creds/ansible.env:ro",
		"/var/lib/argo-runner/out:/out:rw",
		"/var/lib/argo-runner/cache:/cache:rw",
	}, binds)

	for _, badWritable := range []string{
		"/var/lib/argo-runner/out:/out:ro",
		"/etc/ssh:/out:rw",
		"/root/data:/out:rw",
		"/var/run/docker.sock:/out:rw",
		"/var/lib/argo-runner/out:/work/out:rw",
		"/var/lib/argo-runner/out:/tmp/out:rw",
	} {
		p := Policy{WritableMounts: []string{badWritable}}
		assert.Error(t, p.Validate(), "expected rejection for writable %q", badWritable)
	}

	crossDup := Policy{
		ReadOnlyMounts: []string{"/etc/argo-runner/a:/shared:ro"},
		WritableMounts: []string{"/var/lib/argo-runner/b:/shared:rw"},
	}
	assert.Error(t, crossDup.Validate())

	for _, bad := range []string{
		"/etc/creds:/run/creds:rw",
		"/var/run/docker.sock:/var/run/docker.sock:ro",
		"/etc/creds:/work/creds:ro",
		"/etc/creds:/tmp/creds:ro",
		"relative/path:/run/creds:ro",
		"/etc/../secret:/run/creds:ro",
		"/:/run/creds:ro",
		"/etc/creds",
	} {
		p := Policy{ReadOnlyMounts: []string{bad}}
		assert.Error(t, p.Validate(), "expected rejection for %q", bad)
	}

	dup := Policy{ReadOnlyMounts: []string{"/a:/run/creds:ro", "/b:/run/creds:ro"}}
	assert.Error(t, dup.Validate())
}

// Operator-controlled host mounts are bind-mounted into the job container
// only. The workspace init container, which runs the untrusted job image,
// never receives them.
func TestExecutorAppliesPolicyMounts(t *testing.T) {
	docker := newFakeDocker()
	docker.files["/work/message.txt"] = "hello\n"
	p := testPolicy()
	p.ReadOnlyMounts = []string{"/etc/argo-runner/ssh:/run/creds/ssh"}
	p.WritableMounts = []string{"/var/lib/argo-runner/out:/out"}
	job := testJob()
	job.Task.Env = []api.EnvVar{{Name: "JOB_VAR", Value: "from-job"}}

	result := NewExecutor(docker, p).Execute(t.Context(), job)
	require.Equal(t, api.PhaseSucceeded, result.Phase, result.Message)
	require.Len(t, docker.created, 2)

	assert.Empty(t, docker.created[0].ExtraBinds, "the workspace init container gets no host mounts")
	assert.Empty(t, docker.created[0].Env)
	assert.Equal(t, []string{
		"/etc/argo-runner/ssh:/run/creds/ssh:ro",
		"/var/lib/argo-runner/out:/out:rw",
	}, docker.created[1].ExtraBinds)
	assert.Contains(t, docker.created[1].Env, "JOB_VAR=from-job")
}

// Credentials arrive in the claim as Secret env vars the broker resolved.
// The executor injects them into the job container, they win over a
// job-supplied variable of the same name, and their values (including each
// substantial line of a multi-line value) are redacted from the streamed log.
func TestExecutorInjectsCredentialEnvAndRedacts(t *testing.T) {
	docker := newFakeDocker()
	docker.files["/work/message.txt"] = "hello\n"
	docker.logs = dockerFrame(1, "auth with super-secret-token\nkey part: line2-secret-value\nmode job-value\n")
	transfers := newFakeTransfers()

	p := testPolicy()
	p.Credentials = []string{"api"}
	job := testJob()
	job.Credentials = []string{"api"}
	job.Task.Env = []api.EnvVar{
		{Name: "API_TOKEN", Value: "job-value"},
		{Name: "MODE", Value: "job-value"},
		{Name: "API_TOKEN", Value: "super-secret-token", Secret: true, Credential: "api"},
		{Name: "SSH_KEY", Value: "line1-secret-value\nline2-secret-value", Secret: true, Credential: "api"},
	}

	result := NewExecutor(docker, p).WithTransfers(transfers).Execute(t.Context(), job)
	require.Equal(t, api.PhaseSucceeded, result.Phase, result.Message)
	require.Len(t, docker.created, 2)

	env := docker.created[1].Env
	assert.Contains(t, env, "API_TOKEN=super-secret-token")
	assert.Contains(t, env, "SSH_KEY=line1-secret-value\nline2-secret-value")
	assert.NotContains(t, env, "API_TOKEN=job-value", "a job-supplied variable cannot shadow a credential of the same name")
	assert.Contains(t, env, "MODE=job-value", "ordinary job variables are passed through")
	assert.Empty(t, docker.created[0].Env, "the workspace init container never receives credentials")

	var logged []byte
	for _, chunk := range transfers.logs {
		logged = append(logged, chunk.Data...)
	}
	assert.NotContains(t, string(logged), "super-secret-token")
	assert.NotContains(t, string(logged), "line2-secret-value")
	assert.Contains(t, string(logged), "auth with "+redacted)
	assert.Contains(t, string(logged), "mode job-value", "non-secret job output is streamed unchanged")
}

// The credentials allow-list can only restrict: a job naming a credential this
// host does not accept is refused before any container is created, and a
// Secret value must be tagged with a credential the job both requested and
// the host allows.
func TestPolicyRejectsUnallowedCredentials(t *testing.T) {
	p := testPolicy()
	p.Credentials = []string{"a"}

	job := testJob()
	job.Credentials = []string{"b"}
	err := p.CheckJob(job)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `credential "b" is not allowed by the runner policy`)

	job = testJob()
	job.Credentials = []string{"a"}
	job.Task.Env = []api.EnvVar{{Name: "A_TOKEN", Value: "value-of-a", Secret: true, Credential: "other"}}
	err = p.CheckJob(job)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `credential value for env "A_TOKEN" has no allowed credential`)

	// An untagged Secret value is refused for the same reason: it has no
	// provenance the runner can vouch for.
	job.Task.Env[0].Credential = ""
	err = p.CheckJob(job)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `credential value for env "A_TOKEN" has no allowed credential`)

	// Requested, allowed and consistently tagged: accepted.
	job.Task.Env[0].Credential = "a"
	require.NoError(t, p.CheckJob(job))

	// The executor refuses the job before creating any container.
	refused := testJob()
	refused.Credentials = []string{"b"}
	docker := newFakeDocker()
	result := NewExecutor(docker, p).Execute(t.Context(), refused)
	assert.Equal(t, api.PhaseError, result.Phase)
	assert.Contains(t, result.Message, `"b" is not allowed`)
	assert.Empty(t, docker.created, "no container may be created for a job naming an unallowed credential")
}

// The credentials allow-list entries follow the broker's credential naming
// rules: DNS labels, at most api.MaxCredentialsPerScope of them, no
// duplicates. Empty allows none.
func TestPolicyCredentialsValidation(t *testing.T) {
	empty := Policy{}
	assert.NoError(t, empty.Validate(), "empty allows none")
	named := Policy{Credentials: []string{"api", "registry-1"}}
	assert.NoError(t, named.Validate())

	overLimit := make([]string, api.MaxCredentialsPerScope+1)
	for i := range overLimit {
		overLimit[i] = fmt.Sprintf("credential-%d", i)
	}
	for _, bad := range [][]string{
		{""},
		{"API"},
		{"-leading"},
		{"trailing-"},
		{"has_underscore"},
		{"a", "a"},
		{strings.Repeat("x", api.MaxRunnerLabelLength+1)},
		overLimit,
	} {
		p := Policy{Credentials: bad}
		assert.Error(t, p.Validate(), "expected rejection for %v", bad)
	}
}

// A policy file that still carries a removed field fails to load with a
// migration hint rather than the decoder's generic parse error. The field is
// spelled out only in the removal table (a bare mention anywhere else would
// read as a live feature), so the name comes from there while the message an
// operator sees is pinned literally.
func TestLoadPolicyRejectsRemovedField(t *testing.T) {
	require.Len(t, removedPolicyFields, 1)
	for field := range removedPolicyFields {
		path := t.TempDir() + "/policy.json"
		body := fmt.Sprintf(`{"allowedRegistries":["docker.io"],%q:["/etc/argo-runner/creds.env"]}`, field)
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))

		_, err := LoadPolicy(path)
		require.Error(t, err)
		assert.EqualError(t, err, `policy field "envFiles" was removed: register credentials on the runner broker and list their names under "credentials" (see docs/runners.md)`)
	}

	// Any other unknown field keeps the generic parse error.
	path := t.TempDir() + "/policy.json"
	require.NoError(t, os.WriteFile(path, []byte(`{"allowedRegistries":["docker.io"],"somethingElse":[]}`), 0o600))
	_, err := LoadPolicy(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parsing policy file")
	assert.Contains(t, err.Error(), "somethingElse")
	assert.NotContains(t, err.Error(), "was removed")
}

// recordingLogger records that a warning was logged. It embeds the real test
// logger for every other method.
type recordingLogger struct {
	logging.Logger
	onWarn func()
}

func (l *recordingLogger) WithField(key string, value any) logging.Logger  { return l }
func (l *recordingLogger) WithFields(fields logging.Fields) logging.Logger { return l }
func (l *recordingLogger) WithError(err error) logging.Logger              { return l }

func (l *recordingLogger) Warn(ctx context.Context, msg string) {
	if l.onWarn != nil {
		l.onWarn()
	}
}
