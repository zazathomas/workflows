package runnerfleet

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"
)

// Mode says what argo-server may do with one broker's admin API.
type Mode string

const (
	// ModeReadOnly lets argo-server read the fleet, the credential metadata, and the logs of a
	// broker. It never sends the broker a change, whatever the caller is permitted to do.
	ModeReadOnly Mode = "read-only"
	// ModeManaged additionally lets argo-server drain, resume, and revoke workers and write
	// credentials, each sent with a write token that differs from the read token.
	ModeManaged Mode = "managed"
	// legacyMode is the Mode of an entry that omits mode. It behaves like managed mode, except
	// that a missing write token falls back to the read token. It exists only so that a
	// configuration written before modes keeps working during the migration window described in
	// docs/runner-broker.md.
	legacyMode Mode = ""
)

// Modes lists the modes a broker entry may name, in the order the documentation does.
var Modes = []Mode{ModeReadOnly, ModeManaged}

// LegacyModeWarning is logged once at startup for each broker entry that omits mode. It names
// no token and no URL; the entry is identified by its namespace and pool in the log fields.
const LegacyModeWarning = `runner broker entry omits "mode" and keeps the legacy behaviour, where the read token also authorizes changes when no write token is set. Set "mode": "read-only", or "mode": "managed" with a writeToken or writeTokenFile that differs from the read token. The legacy default is deprecated and will be refused at startup in a later release.`

// BrokerConfig describes one standalone runner broker endpoint configured on argo-server.
type BrokerConfig struct {
	Namespace string `json:"namespace"`
	Pool      string `json:"pool"`
	URL       string `json:"url"`
	// Mode is "read-only" or "managed". It is omitted only by a configuration written before
	// modes existed, which argo-server accepts with a startup warning.
	Mode       string `json:"mode,omitempty"`
	TokenFile string `json:"tokenFile,omitempty"`
	Token     string `json:"token,omitempty"`
	// WriteTokenFile and WriteToken carry the token for the calls that change broker state (drain,
	// resume, revoke, credential writes). Managed mode requires one that differs from the read
	// token, and read-only mode refuses it. When mode is omitted, the read token authorizes every
	// call unless a write token is set.
	WriteTokenFile string `json:"writeTokenFile,omitempty"`
	WriteToken     string `json:"writeToken,omitempty"`
	CAFile         string `json:"caFile,omitempty"`
	CAPEM          string `json:"caPEM,omitempty"`
}

// BrokerEndpoint is a validated, ready-to-call broker admin client for one namespace/pool.
type BrokerEndpoint struct {
	Namespace string
	Pool      string
	BaseURL   string
	// Mode is the configured mode, or legacyMode when the entry omitted it.
	Mode Mode
	// Token authorizes the read-only admin calls: the fleet snapshot, log pages, and credential
	// listings.
	Token string
	// WriteToken authorizes the admin calls that change broker state: drain, resume, revoke,
	// and credential writes. Managed mode always has one that differs from Token, read-only mode
	// never uses one, and a legacy entry falls back to Token when it is empty.
	WriteToken string
	Client     *http.Client
}

// ReadOnly reports whether argo-server only reads from this broker.
func (ep BrokerEndpoint) ReadOnly() bool {
	return ep.Mode == ModeReadOnly
}

// OmitsMode reports whether the entry omitted mode and so runs with the legacy token handling.
func (ep BrokerEndpoint) OmitsMode() bool {
	return ep.Mode == legacyMode
}

var (
	// errReadOnly answers a change asked of a broker argo-server only reads from.
	errReadOnly = errors.New("this server is configured read-only for this runner broker")
	// errNoWriteToken answers a change asked of a managed broker that has no write token. A
	// configuration parsed by ParseBrokers never reaches it, because managed mode requires one.
	errNoWriteToken = errors.New("this server has no write token configured for this runner broker")
)

// changesBrokerState reports whether a request sent with this method would change broker state.
func changesBrokerState(method string) bool {
	return method != http.MethodGet && method != http.MethodHead
}

// tokenFor returns the bearer token for one admin request. Reads go out with the read token. A
// change goes out with the write token, which a read-only endpoint never provides, and which a
// legacy endpoint left empty falls back to the read token for. The error is errReadOnly or
// errNoWriteToken, so the caller can tell why no request was made.
func (ep BrokerEndpoint) tokenFor(method string) (string, error) {
	if !changesBrokerState(method) {
		return ep.Token, nil
	}
	switch {
	case ep.ReadOnly():
		return "", errReadOnly
	case ep.WriteToken != "":
		return ep.WriteToken, nil
	case ep.Mode == ModeManaged:
		return "", errNoWriteToken
	}
	return ep.Token, nil
}

// adminRequest builds one request to the broker's admin API with the token its method needs.
// Every request argo-server sends a broker passes through here, so a read-only endpoint never
// produces a request that changes broker state, whichever route or caller reached it.
func (ep BrokerEndpoint) adminRequest(ctx context.Context, method, target string, body io.Reader) (*http.Request, error) {
	token, err := ep.tokenFor(method)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return req, nil
}

// LoadBrokersFromEnv parses broker endpoints from either fileEnv (path to a JSON file)
// or rawEnv (inline JSON array). Returns nil, nil when neither is set.
func LoadBrokersFromEnv(rawEnv, fileEnv string) ([]BrokerEndpoint, error) {
	if fileEnv != "" && rawEnv != "" {
		return nil, errors.New("set only one of ARGO_SERVER_RUNNER_BROKERS or ARGO_SERVER_RUNNER_BROKERS_FILE")
	}
	raw := strings.TrimSpace(rawEnv)
	if fileEnv != "" {
		data, err := os.ReadFile(fileEnv)
		if err != nil {
			return nil, fmt.Errorf("could not read ARGO_SERVER_RUNNER_BROKERS_FILE: %w", err)
		}
		raw = strings.TrimSpace(string(data))
	}
	return ParseBrokers(raw)
}

// ParseBrokers parses and validates a JSON array of BrokerConfig entries.
func ParseBrokers(raw string) ([]BrokerEndpoint, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var configs []BrokerConfig
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&configs); err != nil {
		return nil, fmt.Errorf("invalid runner broker configuration: %w", err)
	}
	seen := make(map[string]bool, len(configs))
	endpoints := make([]BrokerEndpoint, 0, len(configs))
	for i, cfg := range configs {
		ep, err := buildEndpoint(cfg)
		if err != nil {
			return nil, fmt.Errorf("runner broker[%d]: %w", i, err)
		}
		key := ep.Namespace + "/" + ep.Pool
		if seen[key] {
			return nil, fmt.Errorf("duplicate runner broker for %s", key)
		}
		seen[key] = true
		endpoints = append(endpoints, ep)
	}
	return endpoints, nil
}

func buildEndpoint(cfg BrokerConfig) (BrokerEndpoint, error) {
	if len(validation.IsDNS1123Label(cfg.Namespace)) != 0 || len(validation.IsDNS1123Label(cfg.Pool)) != 0 {
		return BrokerEndpoint{}, errors.New("namespace and pool must be valid DNS-1123 labels")
	}
	u, err := url.Parse(strings.TrimSpace(cfg.URL))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return BrokerEndpoint{}, errors.New("url must be an HTTPS origin without path, query, or credentials")
	}
	u.Path = ""

	token, err := readToken("token", cfg.Token, cfg.TokenFile)
	if err != nil {
		return BrokerEndpoint{}, err
	}
	if token == "" {
		return BrokerEndpoint{}, errors.New("admin token must be 32-128 non-whitespace characters")
	}
	writeToken, err := readToken("writeToken", cfg.WriteToken, cfg.WriteTokenFile)
	if err != nil {
		return BrokerEndpoint{}, err
	}
	mode, err := resolveMode(cfg.Mode, token, writeToken)
	if err != nil {
		return BrokerEndpoint{}, err
	}

	caPEM := strings.TrimSpace(cfg.CAPEM)
	if cfg.CAFile != "" {
		data, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return BrokerEndpoint{}, fmt.Errorf("could not read caFile: %w", err)
		}
		caPEM = strings.TrimSpace(string(data))
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.ForceAttemptHTTP2 = true
	transport.MaxIdleConns = 128
	transport.MaxIdleConnsPerHost = 64
	transport.IdleConnTimeout = 90 * time.Second
	if caPEM != "" {
		roots, err := x509.SystemCertPool()
		if err != nil || roots == nil {
			roots = x509.NewCertPool()
		}
		if !roots.AppendCertsFromPEM([]byte(caPEM)) {
			return BrokerEndpoint{}, errors.New("invalid CA certificate PEM")
		}
		transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	}

	return BrokerEndpoint{
		Namespace:  cfg.Namespace,
		Pool:       cfg.Pool,
		BaseURL:    u.String(),
		Mode:       mode,
		Token:      token,
		WriteToken: writeToken,
		Client: &http.Client{
			Transport: transport,
			Timeout:   10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

// resolveMode validates the mode of one entry against its two tokens. Managed mode needs a write
// token that differs from the read token, read-only mode takes none, and an omitted mode keeps
// the legacy handling where the read token authorizes changes unless a write token is set.
func resolveMode(configured, token, writeToken string) (Mode, error) {
	switch Mode(configured) {
	case ModeReadOnly:
		if writeToken != "" {
			return "", errors.New("read-only mode must not set writeToken or writeTokenFile: argo-server never sends a change to this broker")
		}
		return ModeReadOnly, nil
	case ModeManaged:
		switch {
		case writeToken == "":
			return "", errors.New("managed mode requires a distinct write token: set writeToken or writeTokenFile")
		case writeToken == token:
			return "", errors.New("managed mode requires a writeToken or writeTokenFile that differs from the read token")
		}
		return ModeManaged, nil
	case legacyMode:
		// A legacy entry keeps the write token it configured; tokenFor falls back to the read token
		// for one that did not, so its endpoint is left without a write token here.
		return legacyMode, nil
	}
	return "", fmt.Errorf("mode must be %q or %q; got %q", ModeReadOnly, ModeManaged, configured)
}

// readToken resolves one admin token from an inline value or from the file that takes
// precedence when both are set, and validates it. It returns an empty string when
// neither is configured.
func readToken(field, inline, file string) (string, error) {
	token := strings.TrimSpace(inline)
	if file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("could not read %sFile: %w", field, err)
		}
		token = strings.TrimSpace(string(data))
	}
	if token != "" && !validToken(token) {
		return "", fmt.Errorf("%s must be 32-128 non-whitespace characters", field)
	}
	return token, nil
}

func validToken(token string) bool {
	return len(token) >= 32 && len(token) <= 128 && !strings.ContainsAny(token, " \t\r\n\x00")
}
