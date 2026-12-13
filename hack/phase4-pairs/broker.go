package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	_ "github.com/lib/pq"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/runner/broker"
)

// submitPayload is the plugin wire form a controller sends the broker. It is
// declared here, not taken from a peer package, so the same bytes are sent to
// both revisions and a field rename shows up as a failure rather than being
// papered over by shared types.
type submitPayload struct {
	Credentials    []string          `json:"credentials"`
	Retry          int               `json:"retry"`
	Workflow       submitWorkflow    `json:"workflow"`
	Node           string            `json:"node"`
	Task           submitTask        `json:"task"`
	TimeoutSeconds int               `json:"timeoutSeconds"`
	Inputs         map[string][]byte `json:"inputs"`
}

type submitWorkflow struct {
	UID       string `json:"uid"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

type submitTask struct {
	Image  string `json:"image"`
	Inputs struct {
		Artifacts []submitOutputParameter `json:"artifacts"`
	} `json:"inputs"`
	Outputs submitOutputs `json:"outputs"`
}

type submitOutputs struct {
	Artifacts  []submitOutputParameter `json:"artifacts"`
	Parameters []submitOutputParameter `json:"parameters"`
}

type submitOutputParameter struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// runBroker starts one real broker pool on a disposable PostgreSQL schema.
func runBroker(args []string) error {
	fs := newFlagSet("broker")
	dsn := fs.String("dsn", "", "PostgreSQL DSN (required)")
	namespace := fs.String("namespace", "", "pool namespace (required)")
	pool := fs.String("pool", "", "pool name (required)")
	adminToken := fs.String("admin-token", "", "broker admin token (required)")
	pluginToken := fs.String("plugin-token", "", "broker plugin token (required)")
	concurrency := fs.Int("concurrency", 2, "pool concurrency")
	revision := fs.String("revision", "", "source revision this peer was built from (required)")
	stateDir := fs.String("state-dir", "", "directory for broker.url, broker.ca and join-token (required)")
	shared := fs.String("fixture-key", "", "key file shared by the two routed broker processes")
	submit := fs.Bool("submit", false, "submit one job after the listener starts")
	workflowUID := fs.String("workflow-uid", "", "workflow UID for the submitted job")
	workflowName := fs.String("workflow-name", "", "workflow name for the submitted job")
	node := fs.String("node", "", "workflow node for the submitted job")
	image := fs.String("image", "", "digest-pinned image for the submitted job")
	outputParam := fs.String("output-param", "", "declared output parameter for the submitted job")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := checkRevision(*revision); err != nil {
		return err
	}
	switch {
	case *dsn == "":
		return errors.New("-dsn is required")
	case *namespace == "" || *pool == "":
		return errors.New("-namespace and -pool are required")
	case *adminToken == "" || *pluginToken == "":
		return errors.New("-admin-token and -plugin-token are required")
	case *stateDir == "":
		return errors.New("-state-dir is required")
	}
	if err := os.MkdirAll(*stateDir, 0o755); err != nil {
		return err
	}

	startupCtx, startupCancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer startupCancel()
	db, err := sql.Open("postgres", *dsn)
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer func() { _ = db.Close() }()
	if err := db.PingContext(startupCtx); err != nil {
		return fmt.Errorf("connecting to database: %w", err)
	}
	if err := broker.Migrate(startupCtx, db); err != nil {
		return fmt.Errorf("migrating database: %w", err)
	}
	admin, err := broker.NewAdminAuthorizer(broker.AdminConfig{Token: *adminToken})
	if err != nil {
		return fmt.Errorf("configuring admin authentication: %w", err)
	}
	if admin == nil {
		return errors.New("broker admin authentication is disabled")
	}
	key := make([]byte, 32)
	if *shared != "" {
		key, err = os.ReadFile(*shared)
		if err != nil {
			return err
		}
	} else if _, err := rand.Read(key); err != nil {
		return err
	}
	ring, err := broker.NewKeyring("fixture", map[string][]byte{"fixture": key})
	if err != nil {
		return err
	}
	server, err := broker.NewServer(db, broker.Config{
		CredentialKeys: ring,
		Namespace:      *namespace,
		Pool:           *pool,
		PluginToken:    *pluginToken,
		Admin:          admin,
		Concurrency:    *concurrency,
	})
	if err != nil {
		return fmt.Errorf("creating broker: %w", err)
	}

	joinToken, err := server.Mint(startupCtx, time.Hour)
	if err != nil {
		return fmt.Errorf("minting join token: %w", err)
	}
	cert, certPEM, err := newCertificate()
	if err != nil {
		return err
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	baseURL := "https://" + ln.Addr().String()
	if err := writeState(*stateDir, "broker.ca", certPEM); err != nil {
		return err
	}
	if err := writeState(*stateDir, "broker.url", []byte(baseURL)); err != nil {
		return err
	}
	if err := writeState(*stateDir, "join-token", []byte(joinToken)); err != nil {
		return err
	}

	tlsLn := tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	httpServer := &http.Server{Handler: server, ReadHeaderTimeout: 10 * time.Second}
	serveErr := make(chan error, 1)
	go func() { serveErr <- httpServer.Serve(tlsLn) }()

	if *submit {
		if _, err := server.PutCredential(startupCtx, "fixture", broker.PutCredentialRequest{Entries: []api.EnvVar{{Name: "PAIR_MARKER", Value: "fixture-only"}}}, "pairs"); err != nil {
			return err
		}
		payload := submitPayload{
			Credentials: []string{"fixture"},
			Retry:       0,
			Workflow: submitWorkflow{
				UID:       *workflowUID,
				Name:      *workflowName,
				Namespace: *namespace,
			},
			Node:           *node,
			Task:           submitTask{Image: *image, Outputs: submitOutputs{Parameters: []submitOutputParameter{{Name: *outputParam, Path: "/work/" + *outputParam}}}},
			TimeoutSeconds: 60,
			Inputs:         map[string][]byte{"source": []byte("pair-input")},
		}
		payload.Task.Inputs.Artifacts = []submitOutputParameter{{Name: "source", Path: "/work/source"}}
		payload.Task.Outputs.Artifacts = []submitOutputParameter{{Name: "report", Path: "/work/report"}}
		if err := postSubmission(startupCtx, baseURL, certPEM, *pluginToken, payload); err != nil {
			return err
		}
		if err := writeState(*stateDir, "broker.submitted", []byte("ok")); err != nil {
			return err
		}
	}

	signalCtx, stop := signalContext()
	defer stop()
	select {
	case <-signalCtx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			return err
		}
		return nil
	case err := <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("serving broker: %w", err)
	}
}

// postSubmission submits one job through the real plugin endpoint, the same
// route a controller plugin uses.
func postSubmission(ctx context.Context, baseURL string, caPEM []byte, pluginToken string, payload submitPayload) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshalling submission: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		return errors.New("could not trust the broker certificate")
	}
	client := &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			Proxy:           nil,
			TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+broker.SubmitPath, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+pluginToken)
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("submitting job: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("broker rejected the submission with HTTP %d: %s", res.StatusCode, bytes.TrimSpace(raw))
	}
	return nil
}
