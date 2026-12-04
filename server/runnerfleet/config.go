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
	CAFile    string `json:"caFile,omitempty"`
	CAPEM     string `json:"caPEM,omitempty"`
}

// BrokerEndpoint is a validated, ready-to-call broker admin client for one namespace/pool.
type BrokerEndpoint struct {
	Namespace string
	Pool      string
	BaseURL   string
	Token     string
	Client    *http.Client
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

	token := strings.TrimSpace(cfg.Token)
	if cfg.TokenFile != "" {
		data, err := os.ReadFile(cfg.TokenFile)
		if err != nil {
			return BrokerEndpoint{}, fmt.Errorf("could not read tokenFile: %w", err)
		}
		token = strings.TrimSpace(string(data))
	}
	if !validToken(token) {
		return BrokerEndpoint{}, errors.New("admin token must be 32-128 non-whitespace characters")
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
		Namespace: cfg.Namespace,
		Pool:      cfg.Pool,
		BaseURL:   u.String(),
		Token:     token,
		Client: &http.Client{
			Transport: transport,
			Timeout:   10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func validToken(token string) bool {
	return len(token) >= 32 && len(token) <= 128 && !strings.ContainsAny(token, " \t\r\n\x00")
}
