package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/trust"
	"github.com/argoproj/argo-workflows/v4/runner/broker"
)

// The CLI presents one bearer token. Only the running broker decides which
// scopes it has; client-side environment variables cannot change that decision.
type adminClient struct {
	base, token string
	http        *http.Client
}

func newAdminClient() (*adminClient, error) {
	u, err := url.Parse(os.Getenv("BROKER_URL"))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("operator commands require BROKER_URL set to the broker HTTPS origin")
	}
	token := os.Getenv("BROKER_ADMIN_TOKEN")
	if file := os.Getenv("BROKER_ADMIN_TOKEN_FILE"); file != "" {
		raw, err := os.ReadFile(file)
		if err != nil {
			return nil, errors.New("cannot read BROKER_ADMIN_TOKEN_FILE")
		}
		token = string(raw)
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, errors.New("unauthorized: present a broker admin token with BROKER_ADMIN_TOKEN_FILE or BROKER_ADMIN_TOKEN")
	}
	cfg, err := trust.Config()
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.TLSClientConfig = cfg
	u.Path = broker.AdminPathPrefix
	return &adminClient{base: u.String(), token: token, http: &http.Client{Transport: transport, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (c *adminClient) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Argo-Actor", credentialActor())
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("broker returned %s: %s", res.Status, strings.TrimSpace(string(msg)))
	}
	if out != nil {
		return json.NewDecoder(res.Body).Decode(out)
	}
	return nil
}

func runAdmin(ctx context.Context, mode string, args []string, out io.Writer) error {
	if mode != "credential" && len(args) != 1 {
		return errors.New(usage)
	}
	c, err := newAdminClient()
	if err != nil {
		return err
	}
	defer c.http.CloseIdleConnections()
	if mode == "credential" {
		return runCredential(ctx, c, args, out)
	}
	arg := args[0]
	switch mode {
	case "mint":
		var token string
		if err := c.call(ctx, "POST", "tokens", map[string]string{"ttl": arg}, &token); err != nil {
			return err
		}
		fmt.Fprintln(out, token)
	case "tokens":
		var list []broker.JoinTokenInfo
		if arg != "list" {
			return errors.New(usage)
		}
		if err := c.call(ctx, "GET", "tokens", nil, &list); err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(list)
	case "revoke-token":
		if err := c.call(ctx, "DELETE", "tokens/"+url.PathEscape(arg), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(out, "revoked join token %s\n", arg)
	case "drain", "revoke", "delete-worker":
		action := mode
		if mode == "delete-worker" {
			action = "delete"
		}
		if err := c.call(ctx, "POST", "workers/"+url.PathEscape(arg)+"/"+action, nil, nil); err != nil {
			return fmt.Errorf("%s runner %q: %w", mode, arg, err)
		}
		fmt.Fprintf(out, "runner %s: %s\n", arg, map[string]string{"drain": "draining", "revoke": "revoked", "delete-worker": "deleted"}[mode])
	default:
		return errors.New(usage)
	}
	return nil
}
