package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/argoproj/argo-workflows/v4/server/auth"
	"github.com/argoproj/argo-workflows/v4/server/runnerfleet"
	"github.com/argoproj/argo-workflows/v4/util/logging"
)

// brokerConfig is the argo-server broker entry both revisions can parse.
// "mode" is deliberately absent: it exists only in the current revision, and
// the previous revision rejects unknown fields.
type brokerConfig struct {
	Namespace string `json:"namespace"`
	Pool      string `json:"pool"`
	URL       string `json:"url"`
	Token     string `json:"token"`
	CAFile    string `json:"caFile"`
}

// runServer starts the real argo-server runner-fleet handler. The caller's
// Kubernetes permissions are simulated with a fake clientset that allows
// every SelfSubjectAccessReview, as the previous revision checks
// workflowtasksets and secrets while the current revision checks the virtual
// runner resources.
func runServer(args []string) error {
	fs := newFlagSet("server")
	brokerURL := fs.String("broker-url", "", "broker HTTPS base URL (required)")
	token := fs.String("token", "", "broker admin read token (required)")
	caFile := fs.String("ca", "", "broker CA file (required)")
	namespace := fs.String("namespace", "", "pool namespace (required)")
	pool := fs.String("pool", "", "pool name (required)")
	revision := fs.String("revision", "", "source revision this peer was built from (required)")
	stateDir := fs.String("state-dir", "", "directory for server.url (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := checkRevision(*revision); err != nil {
		return err
	}
	if *brokerURL == "" || *token == "" || *caFile == "" || *namespace == "" || *pool == "" || *stateDir == "" {
		return errors.New("-broker-url, -token, -ca, -namespace, -pool and -state-dir are required")
	}
	raw, err := json.Marshal([]brokerConfig{{Namespace: *namespace, Pool: *pool, URL: *brokerURL, Token: *token, CAFile: *caFile}})
	if err != nil {
		return err
	}
	endpoints, err := runnerfleet.ParseBrokers(string(raw))
	if err != nil {
		return fmt.Errorf("parsing broker configuration: %w", err)
	}

	clientset := k8sfake.NewSimpleClientset()
	clientset.PrependReactor("create", "selfsubjectaccessreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &authorizationv1.SelfSubjectAccessReview{
			Status: authorizationv1.SubjectAccessReviewStatus{Allowed: true, Reason: "phase4-pairs"},
		}, nil
	})
	ctx := context.WithValue(context.Background(), auth.KubeKey, clientset)
	// The handler logs through the request context, as it does on argo-server.
	ctx = logging.WithLogger(ctx, logging.NewSlogLogger(logging.Info, logging.Text))

	handler := runnerfleet.NewHandler(endpoints, "", nil)
	mux := http.NewServeMux()
	mux.Handle(runnerfleet.PathPrefix, handler)
	mux.Handle(runnerfleet.PathPrefix+"/", handler)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	if err := writeState(*stateDir, "server.url", []byte("http://"+ln.Addr().String())); err != nil {
		return err
	}
	httpServer := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- httpServer.Serve(ln) }()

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
		return fmt.Errorf("serving runner fleet handler: %w", err)
	}
}
