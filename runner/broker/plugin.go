package broker

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	argo "github.com/argoproj/argo-workflows/v4/pkg/plugins/executor"
	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/pkg/runner/trust"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
)

const PluginPath = "/api/v1/template.execute"

type Plugin struct {
	client          *http.Client
	target          string
	configError     string
	brokerToken     string
	argoTokenFile   string
	namespace, pool string

	tokenMu        sync.RWMutex
	cachedToken    []byte
	cachedTokenMod time.Time
	cachedTokenSz  int64
	cachedTokenAt  time.Time
}

func NewPlugin(brokerURL, token, argoTokenFile, namespace, pool string, trustedCA ...string) (*Plugin, error) {
	u, err := url.Parse(brokerURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("BROKER_URL must be an HTTPS origin")
	}
	if !validCredential(token) {
		return nil, errors.New("invalid BROKER_PLUGIN_TOKEN or BROKER_PLUGIN_TOKEN_FILE")
	}
	if namespace == "" || pool == "" || argoTokenFile == "" {
		return nil, errors.New("plugin requires BROKER_NAMESPACE, BROKER_POOL and an agent token file")
	}
	u.Path = SubmitPath
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.ForceAttemptHTTP2 = true
	transport.MaxIdleConns = 128
	transport.MaxIdleConnsPerHost = 64
	transport.IdleConnTimeout = 90 * time.Second
	if len(trustedCA) > 0 {
		transport.TLSClientConfig, err = trust.FromPEM(trustedCA[0])
	} else {
		transport.TLSClientConfig, err = trust.Config()
	}
	if err != nil {
		return nil, err
	}
	return &Plugin{client: &http.Client{Transport: transport, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, target: u.String(), brokerToken: token, argoTokenFile: argoTokenFile, namespace: namespace, pool: pool}, nil
}

// NewPluginEndpoint keeps the authenticated RPC socket available when local
// configuration is invalid. Only runner nodes receive the (secret-free) reason.
func NewPluginEndpoint(url, token, tokenFile, ns, pool string, configErr error) *Plugin {
	if configErr == nil {
		var p *Plugin
		p, configErr = NewPlugin(url, token, tokenFile, ns, pool)
		if configErr == nil {
			return p
		}
	}
	return &Plugin{argoTokenFile: tokenFile, configError: configErr.Error()}
}

const argoTokenCacheTTL = 5 * time.Second

// argoBearerToken reads and caches the agent's Bearer token, reloading whenever
// the file's mtime/size changes or the cache TTL expires (handling projected
// ServiceAccount token rotations without a disk read on every 5s step poll).
func (p *Plugin) argoBearerToken() ([]byte, error) {
	now := time.Now()
	p.tokenMu.RLock()
	if len(p.cachedToken) > 0 && now.Sub(p.cachedTokenAt) < argoTokenCacheTTL {
		tok := p.cachedToken
		p.tokenMu.RUnlock()
		return tok, nil
	}
	p.tokenMu.RUnlock()

	info, err := os.Stat(p.argoTokenFile)
	if err != nil {
		return nil, err
	}
	p.tokenMu.Lock()
	defer p.tokenMu.Unlock()
	if len(p.cachedToken) > 0 && info.ModTime().Equal(p.cachedTokenMod) && info.Size() == p.cachedTokenSz {
		p.cachedTokenAt = now
		return p.cachedToken, nil
	}
	raw, err := os.ReadFile(p.argoTokenFile)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		p.cachedToken = nil
		return nil, nil
	}
	bearer := make([]byte, len("Bearer ")+len(trimmed))
	copy(bearer, "Bearer ")
	copy(bearer[len("Bearer "):], trimmed)
	p.cachedToken = bearer
	p.cachedTokenMod = info.ModTime()
	p.cachedTokenSz = info.Size()
	p.cachedTokenAt = now
	return bearer, nil
}

func (p *Plugin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != PluginPath {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	expected, err := p.argoBearerToken()
	if err != nil || len(expected) == 0 || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), expected) != 1 {
		http.Error(w, "forbidden", 403)
		return
	}
	// The upstream payload may gain unrelated fields, so it is read in full
	// and decoded permissively; the workflow identity is picked out of it
	// separately below, since the published types carry only name, namespace
	// and UID.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequest))
	var args argo.ExecuteTemplateArgs
	if err != nil || json.Unmarshal(body, &args) != nil || args.Template == nil || args.Workflow == nil {
		http.Error(w, "invalid execute request", 400)
		return
	}
	if args.Template.Plugin == nil {
		reply(w, 200, argo.ExecuteTemplateReply{})
		return
	}
	var plugins map[string]json.RawMessage
	if json.Unmarshal(args.Template.Plugin.Object.Value, &plugins) != nil || plugins[api.PluginKey] == nil {
		reply(w, 200, argo.ExecuteTemplateReply{})
		return
	}
	if p.configError != "" {
		pluginError(w, p.configError)
		return
	}
	in, err := p.submission(args, body, plugins[api.PluginKey])
	if err != nil {
		pluginError(w, err.Error())
		return
	}
	raw, err := json.Marshal(in)
	if err != nil {
		pluginError(w, "could not encode remote step")
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, p.target, bytes.NewReader(raw))
	if err != nil {
		pluginError(w, "could not construct broker request")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.brokerToken)
	res, err := p.client.Do(req)
	if err != nil {
		pluginWait(w, "broker temporarily unavailable")
		return
	}
	defer func() { _ = res.Body.Close() }()
	switch res.StatusCode {
	case 429, 500, 502, 503, 504:
		pluginWait(w, "broker temporarily unavailable")
		return
	case http.StatusBadRequest:
		// The broker names the rule the submission broke (names and limits only).
		pluginError(w, brokerRejection(res.Body))
		return
	case 200:
	default:
		pluginError(w, "broker rejected the remote step")
		return
	}
	var out outcome
	if err := json.NewDecoder(io.LimitReader(res.Body, maxRequest)).Decode(&out); err != nil {
		pluginError(w, "invalid broker response")
		return
	}
	if out.Result == nil {
		if out.Evidence != "" {
			pluginWait(w, out.Evidence)
			return
		}
		pluginWait(w, "waiting for the remote runner")
		return
	}
	node := wfv1.NodeResult{Phase: wfv1.NodePhase(out.Result.Phase), Message: out.Result.Message}
	if out.Evidence != "" {
		node.Message = out.Evidence + "; " + node.Message
	}
	if node.Phase == wfv1.NodeSucceeded {
		outputs := &wfv1.Outputs{}
		for _, item := range out.Result.OutputParameters {
			outputs.Parameters = append(outputs.Parameters, wfv1.Parameter{Name: item.Name, Value: wfv1.AnyStringPtr(item.Value)})
		}
		for _, a := range in.Task.Outputs.Artifacts {
			if data, ok := out.Artifacts[a.Name]; ok {
				outputs.Artifacts = append(outputs.Artifacts, wfv1.Artifact{Name: a.Name, ArtifactLocation: wfv1.ArtifactLocation{Raw: &wfv1.RawArtifact{Data: string(data)}}})
			}
		}
		node.Outputs = outputs
	}
	reply(w, 200, argo.ExecuteTemplateReply{Node: &node})
}

// maxRejectionMessage bounds the broker reason copied into a node message.
const maxRejectionMessage = 512

// brokerRejection reads a bounded 400 body for the broker's reason, falling
// back to a generic message when the body is empty or unreadable.
func brokerRejection(body io.Reader) string {
	raw, err := io.ReadAll(io.LimitReader(body, maxRejectionMessage))
	if reason := strings.TrimSpace(string(raw)); err == nil && reason != "" {
		return "broker rejected the remote step: " + reason
	}
	return "broker rejected the remote step"
}

// workflowIdentity is the part of the executor payload's workflow that the
// broker scopes credentials by. It is decoded from the raw body because
// argo's published executor types carry only the workflow's name, namespace
// and UID; a controller that sends less leaves every field empty.
type workflowIdentity struct {
	Workflow struct {
		Metadata struct {
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
		Spec struct {
			ServiceAccountName string `json:"serviceAccountName"`
		} `json:"spec"`
	} `json:"workflow"`
}

// submission builds the broker submission of one execute request. body is
// the raw executor payload, read again for the workflow identity.
func (p *Plugin) submission(args argo.ExecuteTemplateArgs, body, raw []byte) (submission, error) {
	var cfg struct {
		api.RunnerTemplate
		Node         string `json:"node"`
		Retry        string `json:"retry,omitempty"`
		RetryPolicy  string `json:"retryPolicy,omitempty"`
		OperationKey string `json:"operationKey,omitempty"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&cfg) != nil || dec.Decode(new(any)) != io.EOF {
		return submission{}, errors.New("invalid runner plugin parameters")
	}
	if err := cfg.Validate(); err != nil {
		return submission{}, errors.New("invalid runner template")
	}
	if cfg.Pool != p.pool || args.Workflow.ObjectMeta.Namespace != p.namespace || !api.IsDigestPinned(cfg.Image) || cfg.Node == "" || strings.Contains(cfg.Node, "{{") {
		return submission{}, errors.New("runner pool, namespace, digest or node identity is invalid")
	}
	for _, env := range cfg.Env {
		if env.SecretKeyRef != nil {
			return submission{}, errors.New("broker cannot resolve Kubernetes Secret references")
		}
	}
	retry := 0
	if cfg.Retry != "" {
		parsed, err := strconv.Atoi(cfg.Retry)
		if err != nil || parsed < 0 || parsed > 1000 {
			return submission{}, errors.New("invalid runner retry index")
		}
		retry = parsed
	}
	timeout, err := cfg.TimeoutDuration()
	if err != nil {
		return submission{}, errors.New("invalid runner timeout")
	}
	if timeout == 0 {
		timeout = 30 * time.Minute
	}
	if timeout < time.Second || timeout > time.Hour {
		return submission{}, errors.New("runner timeout must be between 1 second and 1 hour")
	}
	in := submission{Workflow: api.WorkflowRef{UID: args.Workflow.ObjectMeta.UID, Name: args.Workflow.ObjectMeta.Name, Namespace: args.Workflow.ObjectMeta.Namespace}, Node: cfg.Node, Retry: retry, TimeoutSeconds: int((timeout + time.Second - 1) / time.Second), Capabilities: cfg.RunsOn, Inputs: map[string][]byte{}, Task: api.JobTemplate{Image: cfg.Image, Command: cfg.Command, Args: cfg.Args, Env: cfg.Env, Resources: cfg.Resources, Inputs: api.ExtractInputs(args.Template), Outputs: api.ExtractOutputs(args.Template)}, Credentials: cfg.Credentials}
	in.RetryPolicy, in.OperationKey = cfg.RetryPolicy, cfg.OperationKey
	if !in.validRetry() || (in.restrictedRetry() && args.Template.RetryStrategy != nil) {
		return submission{}, errors.New("invalid retry policy or operation key; manual and none require Argo retries disabled")
	}
	in.ServiceAccount, in.Template, in.Creator = workflowIdentityOf(body)
	for _, a := range args.Template.Inputs.Artifacts {
		if a.Raw == nil {
			return submission{}, errors.New("only inline raw inputs are supported")
		}
		in.Inputs[a.Name] = []byte(a.Raw.Data)
	}
	return in, nil
}

func pluginError(w http.ResponseWriter, message string) {
	reply(w, 200, argo.ExecuteTemplateReply{Node: &wfv1.NodeResult{Phase: wfv1.NodeError, Message: message}})
}
func pluginWait(w http.ResponseWriter, message string) {
	reply(w, 200, argo.ExecuteTemplateReply{Node: &wfv1.NodeResult{Phase: wfv1.NodeRunning, Message: message}, Requeue: &metav1.Duration{Duration: 5 * time.Second}})
}

// workflowIdentityOf extracts what a credential allowlist is matched against:
// the service account the workflow runs as, the WorkflowTemplate,
// ClusterWorkflowTemplate or CronWorkflow that started it (its label names
// the template) and the user who submitted it.
func workflowIdentityOf(body []byte) (serviceAccount, template, creator string) {
	var in workflowIdentity
	if json.Unmarshal(body, &in) != nil {
		return "", "", ""
	}
	labels := in.Workflow.Metadata.Labels
	for _, key := range []string{common.LabelKeyWorkflowTemplate, common.LabelKeyClusterWorkflowTemplate, common.LabelKeyCronWorkflow} {
		if template = labels[key]; template != "" {
			break
		}
	}
	return in.Workflow.Spec.ServiceAccountName, template, labels[common.LabelKeyCreator]
}
