package runner

import (
	"bufio"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"

	"github.com/distribution/reference"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

// Policy is the operator's runner-local policy. It is owned by the operator
// (a file on the runner host) and can only restrict what the control plane
// asks for, never loosen it (section 4 of the runners plan).
type Policy struct {
	// AllowedRegistries lists the registries jobs may pull from. An empty
	// list allows no registry (every job fails).
	AllowedRegistries []string `json:"allowedRegistries"`
	// RequireDigest rejects images that are not digest-pinned, even when the
	// pool does not require it.
	RequireDigest bool `json:"requireDigest"`
	// AllowRoot permits running job containers as root. Default false: jobs
	// run as an unprivileged user.
	AllowRoot bool `json:"allowRoot"`
	// AllowEgress permits job containers to reach networks outside their
	// per-job network. Default false: per-job networks are internal. With it
	// enabled, job containers can also reach whatever the runner host can,
	// including cloud metadata services (169.254.169.254) and private
	// ranges: there is no destination allow-list. Enable it only for trusted
	// workflow authors.
	AllowEgress bool `json:"allowEgress"`
	// Runtime is the OCI runtime for job containers (e.g. "runsc",
	// "sysbox-runc"). Empty uses the daemon default.
	Runtime string `json:"runtime"`
	// JobSigners pins the Ed25519 public keys (base64 std, 32 bytes) whose
	// job-spec signatures the runner accepts. When non-empty, every claimed
	// job must carry a signature by one of these keys (produced by an
	// operator-run signer such as `argo-runner gate`; argo-server holds no
	// signer key). Default empty: no signatures required.
	JobSigners []string `json:"jobSigners"`
	// CosignKeys are paths to public key files. When non-empty, every job
	// image must verify against one of them with the cosign binary before
	// the container is created (fail closed when cosign is missing).
	// Images must be digest-pinned: the verification then covers the exact
	// artifact the runner pulls.
	CosignKeys []string `json:"cosignKeys"`
	// CosignPath is the cosign binary (default "cosign" from PATH). The
	// operator installs it on the runner host.
	CosignPath string `json:"cosignPath"`
	// CosignTimeout bounds one cosign verify run. Default 30s.
	CosignTimeout time.Duration `json:"cosignTimeout"`
	// MaxCPUMillis and MaxMemoryMB are ceilings on what a job may request.
	MaxCPUMillis int64 `json:"maxCPUMillis"`
	MaxMemoryMB  int64 `json:"maxMemoryMB"`
	// DefaultCPUMillis and DefaultMemoryMB are applied when a job omits
	// resources (defaults: 1000 mCPU and 1024 MB). A job therefore never runs
	// unbounded, even when the (untrusted) workflow author leaves resources
	// out.
	DefaultCPUMillis int64 `json:"defaultCPUMillis"`
	DefaultMemoryMB  int64 `json:"defaultMemoryMB"`
	// WorkspaceMB caps the per-job workspace volume (default 1024). Docker's
	// local volume driver cannot enforce a quota on every host, so the runner
	// warns when the daemon refuses the size option and the job keeps an
	// unbounded workspace; use a driver with quota support to enforce it.
	WorkspaceMB int64 `json:"workspaceMB"`
	// ReadOnlyMounts are operator-controlled host paths bind-mounted read-only
	// into job containers (format "/host/path:/container/path" or
	// "/host/path:/container/path:ro"). Use for SSH keys, tbot/Vault Agent
	// credential directories, or config files on a dedicated runner pool.
	// Workflows cannot set or alter these mounts, and Docker sockets, /work,
	// /tmp, and writable options are refused.
	ReadOnlyMounts []string `json:"readOnlyMounts"`
	// WritableMounts are operator-controlled host directories bind-mounted
	// read-write into job containers (format "/host/path:/container/path" or
	// "/host/path:/container/path:rw"). Use only on a dedicated, trusted
	// runner pool when jobs must persist files on the runner host. Host
	// system directories (/etc, /proc, /sys, /dev, /boot, /root, /usr, /bin,
	// /sbin, /lib, /lib64, /run, /var/run), Docker sockets, /work, and /tmp
	// are refused.
	WritableMounts []string `json:"writableMounts"`
	// EnvFiles are operator-controlled .env files on the runner host whose
	// KEY=VALUE entries are injected into every job container on this runner
	// and automatically redacted from streamed job logs. Files are read at
	// job start so credential rotations take effect without restarting the
	// runner.
	EnvFiles []string `json:"envFiles"`
}

const maxEnvFileBytes = 256 << 10

type envEntry struct {
	Name  string
	Value string
}

// Defaults for a job that omits resources and for the workspace quota.
const (
	defaultJobCPUMillis = 1000
	defaultJobMemoryMB  = 1024
	defaultWorkspaceMB  = 1024
)

// jobResources returns the CPU millis and memory MB the job container gets:
// what the job asked for, or the operator's defaults, never above the
// operator's ceilings.
func (p *Policy) jobResources(job *api.JobSpec) (cpuMillis, memMB int64) {
	cpuMillis, memMB = p.DefaultCPUMillis, p.DefaultMemoryMB
	if cpuMillis <= 0 {
		cpuMillis = defaultJobCPUMillis
	}
	if memMB <= 0 {
		memMB = defaultJobMemoryMB
	}
	if job.Task.Resources != nil {
		if job.Task.Resources.CPUMillis > 0 {
			cpuMillis = job.Task.Resources.CPUMillis
		}
		if job.Task.Resources.MemoryMB > 0 {
			memMB = job.Task.Resources.MemoryMB
		}
	}
	if p.MaxCPUMillis > 0 && cpuMillis > p.MaxCPUMillis {
		cpuMillis = p.MaxCPUMillis
	}
	if p.MaxMemoryMB > 0 && memMB > p.MaxMemoryMB {
		memMB = p.MaxMemoryMB
	}
	return cpuMillis, memMB
}

// workspaceMB returns the workspace quota to request from the volume driver.
func (p *Policy) workspaceMB() int64 {
	if p.WorkspaceMB <= 0 {
		return defaultWorkspaceMB
	}
	return p.WorkspaceMB
}

// JobSignerKeys decodes the pinned job-spec signer keys.
func (p *Policy) JobSignerKeys() ([]ed25519.PublicKey, error) {
	keys := make([]ed25519.PublicKey, 0, len(p.JobSigners))
	for _, encoded := range p.JobSigners {
		key, err := api.DecodePublicKey(encoded)
		if err != nil {
			return nil, fmt.Errorf("parsing jobSigners entry: %w", err)
		}
		keys = append(keys, key)
	}
	return keys, nil
}

// DefaultPolicy is the most restrictive policy.
func DefaultPolicy() Policy {
	return Policy{}
}

// LoadPolicy reads a policy file. A missing file is an error: the runner must
// not fall back to a default that might be looser than the operator intends.
func LoadPolicy(path string) (Policy, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Policy{}, fmt.Errorf("reading policy file (runners are not allowed to start without one): %w", err)
	}
	p := DefaultPolicy()
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return Policy{}, fmt.Errorf("parsing policy file %s: %w", path, err)
	}
	if err := p.Validate(); err != nil {
		return Policy{}, fmt.Errorf("invalid policy file %s: %w", path, err)
	}
	return p, nil
}

// Validate checks operator-configured policy fields for safety and syntax.
func (p *Policy) Validate() error {
	if _, err := p.normalizedMounts(); err != nil {
		return err
	}
	for _, f := range p.EnvFiles {
		if err := validateHostPath("envFiles", f); err != nil {
			return err
		}
	}
	return nil
}

func validateHostPath(field, raw string) error {
	if raw == "" || strings.ContainsAny(raw, "\x00\r\n") {
		return fmt.Errorf("%s entry must be a non-empty path without control characters", field)
	}
	if !strings.HasPrefix(raw, "/") {
		return fmt.Errorf("%s path %q must be absolute", field, raw)
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." {
			return fmt.Errorf("%s path %q must not contain '..'", field, raw)
		}
	}
	cleaned := path.Clean(raw)
	if cleaned == "/" {
		return fmt.Errorf("%s path must not be root '/'", field)
	}
	if strings.Contains(strings.ToLower(cleaned), "docker.sock") {
		return fmt.Errorf("%s path %q must not reference a Docker socket", field, raw)
	}
	return nil
}

var forbiddenWritableSources = []string{
	"/etc", "/proc", "/sys", "/dev", "/boot", "/root",
	"/usr", "/bin", "/sbin", "/lib", "/lib64", "/run", "/var/run",
}

func isForbiddenWritableSource(cleanSrc string) bool {
	for _, prefix := range forbiddenWritableSources {
		if cleanSrc == prefix || strings.HasPrefix(cleanSrc, prefix+"/") {
			return true
		}
	}
	return false
}

func (p *Policy) normalizedMounts() ([]string, error) {
	if len(p.ReadOnlyMounts) == 0 && len(p.WritableMounts) == 0 {
		return nil, nil
	}
	binds := make([]string, 0, len(p.ReadOnlyMounts)+len(p.WritableMounts))
	seenTargets := make(map[string]struct{}, len(p.ReadOnlyMounts)+len(p.WritableMounts))
	parseMount := func(field, mode, raw string, checkWritableSrc bool) (string, error) {
		if raw == "" || strings.ContainsAny(raw, "\x00\r\n") {
			return "", fmt.Errorf("%s entry must not be empty or contain control characters", field)
		}
		parts := strings.Split(raw, ":")
		if len(parts) != 2 && len(parts) != 3 {
			return "", fmt.Errorf("%s entry %q must be /host/path:/container/path[:%s]", field, raw, mode)
		}
		if len(parts) == 3 && parts[2] != mode {
			return "", fmt.Errorf("%s entry %q only permits the %q option", field, raw, mode)
		}
		src, dst := parts[0], parts[1]
		if err := validateHostPath(field+" source", src); err != nil {
			return "", err
		}
		if err := validateHostPath(field+" target", dst); err != nil {
			return "", err
		}
		cleanSrc, cleanDst := path.Clean(src), path.Clean(dst)
		if checkWritableSrc && isForbiddenWritableSource(cleanSrc) {
			return "", fmt.Errorf("%s source %q cannot point into a host system directory", field, src)
		}
		if cleanDst == api.WorkspacePath || strings.HasPrefix(cleanDst, api.WorkspacePath+"/") ||
			cleanDst == "/tmp" || strings.HasPrefix(cleanDst, "/tmp/") ||
			cleanDst == "/var/tmp" || strings.HasPrefix(cleanDst, "/var/tmp/") {
			return "", fmt.Errorf("%s target %q conflicts with job workspace or tmpfs", field, dst)
		}
		if _, dup := seenTargets[cleanDst]; dup {
			return "", fmt.Errorf("%s has duplicate target %q", field, cleanDst)
		}
		seenTargets[cleanDst] = struct{}{}
		return cleanSrc + ":" + cleanDst + ":" + mode, nil
	}
	for _, raw := range p.ReadOnlyMounts {
		bind, err := parseMount("readOnlyMounts", "ro", raw, false)
		if err != nil {
			return nil, err
		}
		binds = append(binds, bind)
	}
	for _, raw := range p.WritableMounts {
		bind, err := parseMount("writableMounts", "rw", raw, true)
		if err != nil {
			return nil, err
		}
		binds = append(binds, bind)
	}
	return binds, nil
}

// loadEnvFiles reads all configured policy envFiles in order (later files
// override earlier keys) and returns deduplicated entries in stable order.
func (p *Policy) loadEnvFiles() ([]envEntry, error) {
	if len(p.EnvFiles) == 0 {
		return nil, nil
	}
	var order []string
	values := make(map[string]string)
	for _, filePath := range p.EnvFiles {
		if err := validateHostPath("envFiles", filePath); err != nil {
			return nil, err
		}
		entries, err := parseEnvFile(filePath)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if _, exists := values[entry.Name]; !exists {
				order = append(order, entry.Name)
			}
			values[entry.Name] = entry.Value
		}
	}
	result := make([]envEntry, 0, len(order))
	for _, name := range order {
		result = append(result, envEntry{Name: name, Value: values[name]})
	}
	return result, nil
}

func parseEnvFile(filePath string) ([]envEntry, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("opening policy envFile %q: %w", filePath, err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxEnvFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading policy envFile %q: %w", filePath, err)
	}
	if len(data) > maxEnvFileBytes {
		return nil, fmt.Errorf("policy envFile %q exceeds %d byte limit", filePath, maxEnvFileBytes)
	}
	var entries []envEntry
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	scanner.Buffer(make([]byte, 0, 16<<10), maxEnvFileBytes)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if after, ok := strings.CutPrefix(line, "export "); ok {
			line = strings.TrimSpace(after)
		}
		name, rawVal, found := strings.Cut(line, "=")
		if !found {
			return nil, fmt.Errorf("policy envFile %q line %d: expected KEY=VALUE", filePath, lineNo)
		}
		name = strings.TrimSpace(name)
		if !validEnvVarName(name) {
			return nil, fmt.Errorf("policy envFile %q line %d: invalid variable name %q", filePath, lineNo, name)
		}
		val, err := parseEnvValue(strings.TrimSpace(rawVal))
		if err != nil {
			return nil, fmt.Errorf("policy envFile %q line %d: %w", filePath, lineNo, err)
		}
		entries = append(entries, envEntry{Name: name, Value: val})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scanning policy envFile %q: %w", filePath, err)
	}
	return entries, nil
}

func validEnvVarName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func parseEnvValue(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if strings.HasPrefix(raw, "'") {
		if len(raw) < 2 || !strings.HasSuffix(raw, "'") {
			return "", fmt.Errorf("unterminated single-quoted value")
		}
		return raw[1 : len(raw)-1], nil
	}
	if strings.HasPrefix(raw, "\"") {
		if len(raw) < 2 || !strings.HasSuffix(raw, "\"") {
			return "", fmt.Errorf("unterminated double-quoted value")
		}
		inner := raw[1 : len(raw)-1]
		var b strings.Builder
		b.Grow(len(inner))
		for i := 0; i < len(inner); i++ {
			if inner[i] == '\\' && i+1 < len(inner) {
				i++
				switch inner[i] {
				case 'n':
					b.WriteByte('\n')
				case 'r':
					b.WriteByte('\r')
				case 't':
					b.WriteByte('\t')
				case '"':
					b.WriteByte('"')
				case '\\':
					b.WriteByte('\\')
				default:
					b.WriteByte('\\')
					b.WriteByte(inner[i])
				}
				continue
			}
			b.WriteByte(inner[i])
		}
		return b.String(), nil
	}
	return raw, nil
}

// CheckJob verifies a job against the policy before any container is
// created. When the policy pins job-spec signer keys, the job must carry a
// valid signature by one of them. The signature proves the spec came through
// the operator's signer; it does not prove a trusted party composed it (the
// gate signs what argo-server sends), so the runner-local checks below, the
// registry allow-list and the sandbox runtime remain the real limits on what
// a job may do.
func (p *Policy) CheckJob(job *api.JobSpec) error {
	if len(p.JobSigners) > 0 {
		keys, err := p.JobSignerKeys()
		if err != nil {
			return err
		}
		if !api.VerifyJobSpecSignature(job, job.SpecSignature, keys) {
			return fmt.Errorf("job spec has no valid signature by a pinned job-signer key (is the gate running, and is its key pinned?)")
		}
	}
	named, err := reference.ParseNormalizedNamed(job.Task.Image)
	if err != nil {
		return fmt.Errorf("job image %q is not a valid reference", job.Task.Image)
	}
	registry := reference.Domain(named)
	allowed := false
	for _, r := range p.AllowedRegistries {
		if r == registry || (r == "docker.io" && registry == "index.docker.io") || (r == "index.docker.io" && registry == "docker.io") {
			allowed = true
			break
		}
	}
	if !allowed {
		return fmt.Errorf("registry %q is not in the runner allow-list", registry)
	}
	if p.RequireDigest && !api.IsDigestPinned(job.Task.Image) {
		return fmt.Errorf("image %q is not digest-pinned (runner requires digests)", job.Task.Image)
	}
	if p.MaxCPUMillis > 0 && job.Task.Resources != nil && job.Task.Resources.CPUMillis > p.MaxCPUMillis {
		return fmt.Errorf("job requests %d CPU millis, runner ceiling is %d", job.Task.Resources.CPUMillis, p.MaxCPUMillis)
	}
	if p.MaxMemoryMB > 0 && job.Task.Resources != nil && job.Task.Resources.MemoryMB > p.MaxMemoryMB {
		return fmt.Errorf("job requests %d MB memory, runner ceiling is %d", job.Task.Resources.MemoryMB, p.MaxMemoryMB)
	}
	for _, output := range job.Task.Outputs.Parameters {
		if err := api.ValidateOutputPath(output); err != nil {
			return err
		}
	}
	return nil
}
