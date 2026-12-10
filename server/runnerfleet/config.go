package runnerfleet

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"
)

// BrokerConfig describes one standalone runner broker endpoint configured on argo-server.
type BrokerConfig struct {
	Namespace string `json:"namespace"`
	Pool      string `json:"pool"`
	URL       string `json:"url"`
	TokenFile string `json:"tokenFile,omitempty"`
	Token     string `json:"token,omitempty"`
	// WriteTokenFile and WriteToken optionally carry a second admin token for the calls that
	// change broker state (drain, revoke, credential writes). When both are omitted the
	// primary token authorizes every call; when set, the primary token only needs to read
	// the fleet, logs, and credentials.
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
	// Token authorizes the read-only admin calls: the fleet snapshot, log pages, and
	// credential listings.
	Token string
	// WriteToken authorizes the admin calls that change broker state: drain, revoke, and
	// credential writes. It equals Token unless a separate write token was configured.
	WriteToken string
	Client     *http.Client
}

// tokenFor returns the bearer token for one admin request: WriteToken when the method
// changes broker state, otherwise Token. It falls back to Token for writes when no
// write token was set, as ParseBrokers already does for configured endpoints.
func (ep BrokerEndpoint) tokenFor(method string) string {
	if method == http.MethodGet || method == http.MethodHead || ep.WriteToken == "" {
		return ep.Token
	}
	return ep.WriteToken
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
	if writeToken == "" {
		writeToken = token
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
