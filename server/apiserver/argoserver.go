package apiserver

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/handlers"
	grpc_middleware "github.com/grpc-ecosystem/go-grpc-middleware"
	grpc_prometheus "github.com/grpc-ecosystem/go-grpc-prometheus"
	"github.com/grpc-ecosystem/grpc-gateway/runtime"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/sethvargo/go-limiter"
	"github.com/sethvargo/go-limiter/httplimit"
	"github.com/sethvargo/go-limiter/memorystore"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/utils/env"

	argo "github.com/argoproj/argo-workflows/v4"
	"github.com/argoproj/argo-workflows/v4/config"
	persist "github.com/argoproj/argo-workflows/v4/persist/sqldb"
	clusterwftemplatepkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/clusterworkflowtemplate"
	cronworkflowpkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/cronworkflow"
	eventpkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/event"
	eventsourcepkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/eventsource"
	infopkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/info"
	sensorpkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/sensor"
	syncpkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/sync"
	workflowpkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/workflow"
	workflowarchivepkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/workflowarchive"
	workflowtemplatepkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/workflowtemplate"
	"github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/server/apiserver/accesslog"
	"github.com/argoproj/argo-workflows/v4/server/artifacts"
	"github.com/argoproj/argo-workflows/v4/server/auth"
	authcookie "github.com/argoproj/argo-workflows/v4/server/auth/cookie"
	"github.com/argoproj/argo-workflows/v4/server/auth/sso"
	"github.com/argoproj/argo-workflows/v4/server/auth/webhook"
	"github.com/argoproj/argo-workflows/v4/server/cache"
	"github.com/argoproj/argo-workflows/v4/server/clusterworkflowtemplate"
	"github.com/argoproj/argo-workflows/v4/server/cronworkflow"
	"github.com/argoproj/argo-workflows/v4/server/event"
	"github.com/argoproj/argo-workflows/v4/server/eventsource"
	"github.com/argoproj/argo-workflows/v4/server/info"
	"github.com/argoproj/argo-workflows/v4/server/logout"
	"github.com/argoproj/argo-workflows/v4/server/parameter"
	"github.com/argoproj/argo-workflows/v4/server/runaction"
	"github.com/argoproj/argo-workflows/v4/server/runnerfleet"
	"github.com/argoproj/argo-workflows/v4/server/sensor"
	"github.com/argoproj/argo-workflows/v4/server/static"
	serversync "github.com/argoproj/argo-workflows/v4/server/sync"
	"github.com/argoproj/argo-workflows/v4/server/types"
	"github.com/argoproj/argo-workflows/v4/server/workflow"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
	"github.com/argoproj/argo-workflows/v4/server/workflowarchive"
	"github.com/argoproj/argo-workflows/v4/server/workflowtemplate"
	"github.com/argoproj/argo-workflows/v4/ui"
	grpcutil "github.com/argoproj/argo-workflows/v4/util/grpc"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/util/json"
	k8sutil "github.com/argoproj/argo-workflows/v4/util/k8s"
	"github.com/argoproj/argo-workflows/v4/util/logging"
	rbacutil "github.com/argoproj/argo-workflows/v4/util/rbac"
	"github.com/argoproj/argo-workflows/v4/util/sqldb"
	"github.com/argoproj/argo-workflows/v4/workflow/artifactrepositories"
	"github.com/argoproj/argo-workflows/v4/workflow/artifacts/plugin"
	"github.com/argoproj/argo-workflows/v4/workflow/events"
	"github.com/argoproj/argo-workflows/v4/workflow/hydrator"
)

// Server is the interface for the Argo API server
type Server interface {
	Run(ctx context.Context, port int, browserOpenFunc func(string))
}

type argoServer struct {
	baseHRef string
	// https://itnext.io/practical-guide-to-securing-grpc-connections-with-go-and-tls-part-1-f63058e9d6d1
	tlsConfig                *tls.Config
	hsts                     bool
	namespace                string
	managedNamespace         string
	clients                  *types.Clients
	gatekeeper               auth.Gatekeeper
	oAuth2Service            sso.Interface
	configController         config.Controller
	stopCh                   chan struct{}
	eventQueueSize           int
	eventWorkerCount         int
	eventAsyncDispatch       bool
	xframeOptions            string
	accessControlAllowOrigin string
	apiRateLimiter           limiter.Store
	allowedLinkProtocol      []string
	cache                    *cache.ResourceCache
	restConfig               *rest.Config
	logger                   logging.Logger
	maxGRPCMessageSize       int
	// session issues and verifies the browser sessions that /auth/token creates for client tokens; nil disables them.
	session *authcookie.Session
}

type ArgoServerOpts struct {
	BaseHRef   string
	TLSConfig  *tls.Config
	Namespaced bool
	Namespace  string
	Clients    *types.Clients
	RestConfig *rest.Config
	AuthModes  auth.Modes
	// config map name
	ConfigName               string
	ManagedNamespace         string
	SSONamespace             string
	HSTS                     bool
	EventOperationQueueSize  int
	EventWorkerCount         int
	EventAsyncDispatch       bool
	XFrameOptions            string
	AccessControlAllowOrigin string
	APIRateLimit             uint64
	AllowedLinkProtocol      []string
	// TokenReviewCacheTTL bounds how long a successful client-token review is reused before the token is
	// checked with the API server again. Nil selects the default; zero reviews every request.
	TokenReviewCacheTTL *time.Duration
}

const (
	// sessionMaxAgeEnv bounds a client-token session from the moment of login.
	sessionMaxAgeEnv = "ARGO_SERVER_SESSION_MAX_AGE"
	// sessionIdleTimeoutEnv bounds how long the browser keeps a client-token session without activity; 0 disables it.
	sessionIdleTimeoutEnv = "ARGO_SERVER_SESSION_IDLE_TIMEOUT"

	defaultSessionMaxAge      = 12 * time.Hour
	defaultSessionIdleTimeout = 2 * time.Hour
)

func getResourceCacheNamespace(managedNamespace string) string {
	if managedNamespace != "" {
		return managedNamespace
	}
	return v1.NamespaceAll
}

func NewArgoServer(ctx context.Context, opts ArgoServerOpts) (Server, error) {
	configController := config.NewController(opts.Namespace, opts.ConfigName, opts.Clients.Kubernetes)
	log := logging.RequireLoggerFromContext(ctx)
	var resourceCache *cache.ResourceCache
	ssoIf := sso.NullSSO
	if opts.AuthModes[auth.SSO] {
		c, err := configController.Get(ctx)
		if err != nil {
			return nil, err
		}
		if err = logout.ValidateRedirectURL(c.SSO.LogoutRedirectURL); err != nil {
			return nil, fmt.Errorf("invalid sso.logoutRedirectUrl: %w", err)
		}
		ssoIf, err = sso.New(ctx, c.SSO, opts.Clients.Kubernetes.CoreV1().Secrets(opts.Namespace), opts.BaseHRef, opts.TLSConfig != nil)
		if err != nil {
			return nil, err
		}
		if ssoIf.IsRBACEnabled() {
			// resourceCache is only used for SSO RBAC
			resourceCache = cache.NewResourceCache(opts.Clients.Kubernetes, getResourceCacheNamespace(opts.ManagedNamespace))
			resourceCache.Run(ctx.Done())
		}
		log.Info(ctx, "SSO enabled")
	} else {
		log.Info(ctx, "SSO disabled")
	}
	gatekeeper, err := newGatekeeper(ctx, opts, ssoIf, resourceCache, auth.DefaultClientForAuthorization)
	if err != nil {
		return nil, err
	}
	sessionMaxAge, sessionIdleTimeout, err := sessionTimeouts()
	if err != nil {
		return nil, err
	}
	session, err := authcookie.NewSession(sessionMaxAge, sessionIdleTimeout, time.Now)
	if err != nil {
		return nil, err
	}
	log.WithFields(logging.Fields{"maxAge": sessionMaxAge, "idleTimeout": sessionIdleTimeout}).Info(ctx, "Client-token session timeouts")
	store, err := memorystore.New(&memorystore.Config{
		Tokens:   opts.APIRateLimit,
		Interval: time.Second,
	})
	if err != nil {
		log.Error(ctx, err.Error())
		os.Exit(1)
	}

	maxGRPCMessageSize, err := env.GetInt("GRPC_MESSAGE_SIZE", 100*1024*1024)
	if err != nil {
		return nil, fmt.Errorf("GRPC_MESSAGE_SIZE environment variable must be set as an integer: %w", err)
	}

	return &argoServer{
		baseHRef:                 opts.BaseHRef,
		tlsConfig:                opts.TLSConfig,
		hsts:                     opts.HSTS,
		namespace:                opts.Namespace,
		managedNamespace:         opts.ManagedNamespace,
		clients:                  opts.Clients,
		gatekeeper:               gatekeeper,
		oAuth2Service:            ssoIf,
		configController:         configController,
		stopCh:                   make(chan struct{}),
		eventQueueSize:           opts.EventOperationQueueSize,
		eventWorkerCount:         opts.EventWorkerCount,
		eventAsyncDispatch:       opts.EventAsyncDispatch,
		xframeOptions:            opts.XFrameOptions,
		accessControlAllowOrigin: opts.AccessControlAllowOrigin,
		apiRateLimiter:           store,
		allowedLinkProtocol:      opts.AllowedLinkProtocol,
		cache:                    resourceCache,
		restConfig:               opts.RestConfig,
		logger:                   log,
		maxGRPCMessageSize:       maxGRPCMessageSize,
		session:                  session,
	}, nil
}

// newGatekeeper builds the gatekeeper with the token review cache TTL configured on the server.
func newGatekeeper(ctx context.Context, opts ArgoServerOpts, ssoIf sso.Interface, resourceCache *cache.ResourceCache, clientForAuthorization auth.ClientForAuthorization) (auth.Gatekeeper, error) {
	tokenReviewCacheTTL := auth.DefaultTokenReviewCacheTTL
	if opts.TokenReviewCacheTTL != nil {
		if *opts.TokenReviewCacheTTL < 0 {
			return nil, errors.New("token review cache TTL must not be negative")
		}
		tokenReviewCacheTTL = *opts.TokenReviewCacheTTL
	}
	return auth.NewGatekeeper(opts.AuthModes, opts.Clients, opts.RestConfig, ssoIf, clientForAuthorization, opts.Namespace, opts.SSONamespace, opts.Namespaced, resourceCache, tokenReviewCacheTTL)
}

// sessionTimeouts reads the client-token session timeouts from the environment.
func sessionTimeouts() (maxAge, idleTimeout time.Duration, err error) {
	maxAge, err = lookupDuration(sessionMaxAgeEnv, defaultSessionMaxAge)
	if err != nil {
		return 0, 0, err
	}
	if maxAge <= 0 {
		return 0, 0, fmt.Errorf("%s must be positive", sessionMaxAgeEnv)
	}
	idleTimeout, err = lookupDuration(sessionIdleTimeoutEnv, defaultSessionIdleTimeout)
	if err != nil {
		return 0, 0, err
	}
	if idleTimeout < 0 {
		return 0, 0, fmt.Errorf("%s must not be negative", sessionIdleTimeoutEnv)
	}
	return maxAge, idleTimeout, nil
}

// lookupDuration parses an environment variable that holds a Go duration, falling back to def when unset.
func lookupDuration(name string, def time.Duration) (time.Duration, error) {
	value := os.Getenv(name)
	if value == "" {
		return def, nil
	}
	d, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("%s must be a duration such as 30m or 12h: %w", name, err)
	}
	return d, nil
}

const (
	// componentHealthProbeTimeout bounds one optional component probe.
	componentHealthProbeTimeout = 2 * time.Second
	// componentHealthCacheTTL is how long one report serves repeated viewers.
	componentHealthCacheTTL = 15 * time.Second
	// componentHealthRefreshInterval keeps the report and its metrics current
	// without an operator polling.
	componentHealthRefreshInterval = time.Minute
)

var backoff = wait.Backoff{
	Steps:    5,
	Duration: 500 * time.Millisecond,
	Factor:   1.0,
	Jitter:   0.1,
}

func (as *argoServer) Run(ctx context.Context, port int, browserOpenFunc func(string)) {
	log := logging.RequireLoggerFromContext(ctx)
	config, err := as.configController.Get(ctx)
	if err != nil {
		log.Error(ctx, err.Error())
		os.Exit(1)
	}
	if err = config.Sanitize(as.allowedLinkProtocol); err != nil {
		log.Error(ctx, err.Error())
		os.Exit(1)
	}

	// Rather than attempt to run CI with an artifact server alongside
	// lets just have a way to disable the checks in argo-server
	if os.Getenv("CI_ONLY_DISABLE_ARTIFACT_SERVER_CHECKS") != "true" {
		// Validate artifact driver images against server pod images
		if validateErr := as.validateArtifactDriverImages(ctx, config); validateErr != nil {
			log.WithError(validateErr).Error(ctx, "failed to validate artifact driver images")
			os.Exit(1)
		}

		// Validate artifact driver connections
		if validateErr := as.validateArtifactDriverConnections(ctx, config); validateErr != nil {
			log.WithError(validateErr).Error(ctx, "failed to validate artifact driver connections")
			os.Exit(1)
		}
	}

	log.WithFields(argo.GetVersion().Fields()).WithField("instanceID", config.InstanceID).Info(ctx, "Starting Argo Server")

	instanceIDService := instanceid.NewService(config.InstanceID)
	offloadRepo := persist.ExplosiveOffloadNodeStatusRepo
	wfArchive := persist.NullWorkflowArchive
	persistence := config.Persistence
	if persistence != nil {
		sessionProxy, sessionErr := sqldb.NewSessionProxy(ctx, sqldb.SessionProxyConfig{
			KubectlConfig: as.clients.Kubernetes,
			Namespace:     as.namespace,
			DBConfig:      persistence.DBConfig,
		})
		if sessionErr != nil {
			log.Error(ctx, sessionErr.Error())
			os.Exit(1)
		}
		tableName, tableErr := persist.GetTableName(persistence)
		if tableErr != nil {
			log.Error(ctx, tableErr.Error())
			os.Exit(1)
		}
		// we always enable node offload, as this is read-only for the Argo Server, i.e. you can turn it off if you
		// like and the controller won't offload newly created workflows, but you can still read them
		offloadRepo, err = persist.NewOffloadNodeStatusRepo(ctx, log, sessionProxy, persistence.GetClusterName(), tableName)
		if err != nil {
			log.WithError(err).Error(ctx, err.Error())
			os.Exit(1)
		}
		// we always enable the archive for the Argo Server, as the Argo Server does not write records, so you can
		// disable the archiving - and still read old records
		wfArchive = persist.NewWorkflowArchive(sessionProxy, persistence.GetClusterName(), as.managedNamespace, instanceIDService)
	}
	resourceCacheNamespace := getResourceCacheNamespace(as.managedNamespace)
	wftmplStore, err := workflowtemplate.NewInformer(as.restConfig, resourceCacheNamespace)
	if err != nil {
		log.Error(ctx, err.Error())
		os.Exit(1)
	}
	kubeclientset := kubernetes.NewForConfigOrDie(as.restConfig)
	var cwftmplInformer clusterworkflowtemplate.Informer
	if rbacutil.HasAccessToClusterWorkflowTemplates(ctx, kubeclientset) {
		cwftmplInformer, err = clusterworkflowtemplate.NewInformer(as.restConfig)
		if err != nil {
			log.Error(ctx, err.Error())
			os.Exit(1)
		}
	} else {
		cwftmplInformer = clusterworkflowtemplate.NewNullClusterWorkflowTemplate()
	}
	eventRecorderManager := events.NewEventRecorderManager(as.clients.Kubernetes)
	// Readers outside the controller expand compressed and offloaded node status themselves.
	wfHydrator := hydrator.New(offloadRepo)
	artifactRepositories := artifactrepositories.New(as.clients.Kubernetes, as.managedNamespace, &config.ArtifactRepository)
	artifactServer := artifacts.NewArtifactServer(as.gatekeeper, wfHydrator, wfArchive, instanceIDService, artifactRepositories, log)
	eventServer := event.NewController(ctx, instanceIDService, eventRecorderManager, as.eventQueueSize, as.eventWorkerCount, as.eventAsyncDispatch)
	wfArchiveServer := workflowarchive.NewWorkflowArchiveServer(wfArchive, offloadRepo, config.WorkflowDefaults)

	syncServer := serversync.NewSyncServer(ctx, as.clients.Kubernetes, as.namespace, config.Synchronization)
	wfStore, err := store.NewSQLiteStore(instanceIDService)
	if err != nil {
		log.Error(ctx, err.Error())
		os.Exit(1)
	}
	workflowServer := workflow.NewServer(ctx, instanceIDService, offloadRepo, wfArchive, as.clients.Workflow, wfStore, wfStore, wftmplStore, cwftmplInformer, config.WorkflowDefaults, &resourceCacheNamespace, artifactRepositories)
	grpcServer := as.newGRPCServer(ctx, instanceIDService, workflowServer, wftmplStore, cwftmplInformer, wfArchiveServer, syncServer, eventServer, config.Links, config.Columns, config.NavColor, config.WorkflowDefaults)
	// Keep fork-only egress policy out of the shared controller ConfigMap: upstream
	// controllers reject unknown fields when they load it.
	allowedHosts, err := parameter.ParseHosts(env.GetString("ARGO_SERVER_PARAMETER_SOURCE_ALLOW_HOSTS", ""))
	if err != nil {
		log.WithError(err).Error(ctx, "Invalid parameter source host policy")
		os.Exit(1)
	}
	actionHosts, err := runaction.ParseHosts(env.GetString("ARGO_SERVER_RUN_ACTION_ALLOW_HOSTS", ""))
	if err != nil {
		log.WithError(err).Error(ctx, "Invalid run action host policy")
		os.Exit(1)
	}
	runnerBrokers, err := runnerfleet.LoadBrokersFromEnv(
		env.GetString("ARGO_SERVER_RUNNER_BROKERS", ""),
		env.GetString("ARGO_SERVER_RUNNER_BROKERS_FILE", ""),
	)
	if err != nil {
		log.WithError(err).Error(ctx, "Invalid runner broker configuration")
		os.Exit(1)
	}
	warnLegacyRunnerBrokers(ctx, runnerBrokers)
	maxLogStreams, err := runnerfleet.MaxLogStreamsFromEnv()
	if err != nil {
		log.WithError(err).Error(ctx, "Invalid remote log stream limit")
		os.Exit(1)
	}
	webhook, dsn := os.Getenv("ARGO_SERVER_JOB_WEBHOOK"), os.Getenv("ARGO_SERVER_JOB_ALERT_DATABASE_URL")
	if webhook != "" || dsn != "" {
		go workflow.RunNotifications(ctx, as.managedNamespace, webhook, dsn, as.clients.Workflow.ArgoprojV1alpha1().Workflows(as.managedNamespace), instanceIDService, wfHydrator, runnerBrokers)
	}
	runView := workflow.NewRunView(wfStore)
	runnerFleetHandler := runnerfleet.NewHandler(runnerBrokers, as.managedNamespace, wfHydrator, runnerfleet.WithMaxLogStreams(maxLogStreams))
	// Component diagnostics are optional reporting: the checker runs only from
	// its protected route and the refresh loop below, never on a live request
	// path, and a failed component leaves the API serving.
	componentHealth := workflow.NewComponentHealthChecker(componentHealthProbeTimeout, componentHealthCacheTTL)
	componentHealth.Register("workflow-cache", workflow.CacheSyncProbe(wfStore))
	componentHealth.Register("workflow-archive", workflow.ArchiveProbe(wfArchive))
	go componentHealth.Run(ctx, componentHealthRefreshInterval)
	httpServer := as.newHTTPServer(ctx, port, artifactServer, allowedHosts, actionHosts, runView, runnerFleetHandler, componentHealth, workflow.NewJobAPI(instanceIDService, wfHydrator, wfStore, wfArchive))

	// Start listener
	var conn net.Listener
	var listerErr error
	address := fmt.Sprintf(":%d", port)
	err = wait.ExponentialBackoff(backoff, func() (bool, error) {
		lc := &net.ListenConfig{}
		conn, listerErr = lc.Listen(ctx, "tcp", address)
		if listerErr != nil {
			log.WithError(err).Warn(ctx, "failed to listen")
			//nolint: nilerr
			return false, nil // continue retrying
		}
		return true, nil
	})
	if err != nil {
		log.Error(ctx, err.Error())
		return
	}

	if as.tlsConfig != nil {
		conn = tls.NewListener(conn, as.tlsConfig)
	}

	handler := grpcutil.NewMuxHandler(grpcServer, httpServer)

	// Enable HTTP/1.1, HTTP/2 over TLS (via ALPN), and unencrypted HTTP/2 (h2c)
	// so gRPC can be served alongside HTTP both with and without TLS. This
	// replaces the deprecated h2c.NewHandler wrapper.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	protocols.SetUnencryptedHTTP2(true)
	muxServer := &http.Server{
		Handler:           handler,
		Protocols:         protocols,
		ReadHeaderTimeout: 30 * time.Second,
	}

	wftmplStore.Run(ctx, as.stopCh)
	if cwftmplInformer != nil {
		cwftmplInformer.Run(ctx, as.stopCh)
	}
	go eventServer.Run(ctx, as.stopCh)
	go workflowServer.Run(as.stopCh)
	go func() { as.checkServeErr(ctx, "httpServer", muxServer.Serve(conn)) }()
	url := "http://localhost" + address
	if as.tlsConfig != nil {
		url = "https://localhost" + address
	}
	log.WithFields(logging.Fields{
		"GRPC_MESSAGE_SIZE": as.maxGRPCMessageSize,
	}).Info(ctx, "GRPC Server Max Message Size, MaxGRPCMessageSize, is set")
	log.WithField("url", url).Info(ctx, "Argo Server started successfully")
	browserOpenFunc(url)

	<-as.stopCh
}

func (as *argoServer) newGRPCServer(ctx context.Context, instanceIDService instanceid.Service, workflowServer workflowpkg.WorkflowServiceServer, wftmplStore types.WorkflowTemplateStore, cwftmplStore types.ClusterWorkflowTemplateStore, wfArchiveServer workflowarchivepkg.ArchivedWorkflowServiceServer, syncServer syncpkg.SyncServiceServer, eventServer *event.Controller, links []*v1alpha1.Link, columns []*v1alpha1.Column, navColor string, wfDefaults *v1alpha1.Workflow) *grpc.Server {
	serverLog := logging.RequireLoggerFromContext(ctx)

	// "Prometheus histograms are a great way to measure latency distributions of your RPCs. However, since it is bad practice to have metrics of high cardinality the latency monitoring metrics are disabled by default. To enable them please call the following in your server initialization code:"
	grpc_prometheus.EnableHandlingTimeHistogram()

	sOpts := []grpc.ServerOption{
		// Set both the send and receive the bytes limit to be 100MB or GRPC_MESSAGE_SIZE
		// The proper way to achieve high performance is to have pagination
		// while we work toward that, we can have high limit first
		grpc.MaxRecvMsgSize(as.maxGRPCMessageSize),
		grpc.MaxSendMsgSize(as.maxGRPCMessageSize),
		grpc.ConnectionTimeout(300 * time.Second),
		grpc.UnaryInterceptor(grpc_middleware.ChainUnaryServer(
			grpc_prometheus.UnaryServerInterceptor,
			grpcutil.LoggerUnaryServerInterceptor(serverLog),
			grpcutil.PanicLoggerUnaryServerInterceptor(serverLog),
			grpcutil.ErrorTranslationUnaryServerInterceptor,
			as.gatekeeper.UnaryServerInterceptor(),
			grpcutil.RatelimitUnaryServerInterceptor(as.apiRateLimiter),
			grpcutil.SetVersionHeaderUnaryServerInterceptor(argo.GetVersion()),
		)),
		grpc.StreamInterceptor(grpc_middleware.ChainStreamServer(
			grpc_prometheus.StreamServerInterceptor,
			grpcutil.LoggerStreamServerInterceptor(serverLog),
			grpcutil.PanicLoggerStreamServerInterceptor(serverLog),
			grpcutil.ErrorTranslationStreamServerInterceptor,
			as.gatekeeper.StreamServerInterceptor(),
			grpcutil.RatelimitStreamServerInterceptor(as.apiRateLimiter),
			grpcutil.SetVersionHeaderStreamServerInterceptor(argo.GetVersion()),
		)),
	}

	grpcServer := grpc.NewServer(sOpts...)
	infopkg.RegisterInfoServiceServer(grpcServer, info.NewInfoServer(as.managedNamespace, links, columns, navColor))
	eventpkg.RegisterEventServiceServer(grpcServer, eventServer)
	eventsourcepkg.RegisterEventSourceServiceServer(grpcServer, eventsource.NewEventSourceServer())
	sensorpkg.RegisterSensorServiceServer(grpcServer, sensor.NewSensorServer())
	workflowpkg.RegisterWorkflowServiceServer(grpcServer, workflowServer)
	workflowtemplatepkg.RegisterWorkflowTemplateServiceServer(grpcServer, workflowtemplate.NewServer(instanceIDService, wftmplStore, cwftmplStore))
	cronworkflowpkg.RegisterCronWorkflowServiceServer(grpcServer, cronworkflow.NewCronWorkflowServer(instanceIDService, wftmplStore, cwftmplStore, wfDefaults))
	workflowarchivepkg.RegisterArchivedWorkflowServiceServer(grpcServer, wfArchiveServer)
	clusterwftemplatepkg.RegisterClusterWorkflowTemplateServiceServer(grpcServer, clusterworkflowtemplate.NewClusterWorkflowTemplateServer(instanceIDService, cwftmplStore, wfDefaults))
	syncpkg.RegisterSyncServiceServer(grpcServer, syncServer)
	grpc_prometheus.Register(grpcServer)
	return grpcServer
}

// newHTTPServer returns the HTTP handler to serve HTTP/HTTPS requests. This is implemented
// using grpc-gateway as a proxy to the gRPC server.
func (as *argoServer) newHTTPServer(ctx context.Context, port int, artifactServer *artifacts.ArtifactServer, parameterSourceAllowHosts, runActionAllowHosts []string, runView, runnerFleetHandler, componentHealth, jobs http.Handler) http.Handler {
	log := logging.RequireLoggerFromContext(ctx)
	endpoint := fmt.Sprintf("localhost:%d", port)
	ipKeyFunc := httplimit.IPKeyFunc()
	var ipKeyFuncHeaders []string
	if ipKeyFuncHeadersStr := env.GetString("IP_KEY_FUNC_HEADERS", ""); ipKeyFuncHeadersStr != "" {
		ipKeyFuncHeaders = strings.Split(ipKeyFuncHeadersStr, ",")
		ipKeyFunc = httplimit.IPKeyFunc(ipKeyFuncHeaders...)
	}

	rateLimitMiddleware, err := httplimit.NewMiddleware(as.apiRateLimiter, ipKeyFunc)
	if err != nil {
		log.Error(ctx, err.Error())
		os.Exit(1)
	}

	mux := http.NewServeMux()
	loggingInterceptor := accesslog.NewLoggingInterceptor(log)
	handler := apiGzipMiddleware(mux)
	handler = as.clientSession(handler)
	handler = loggingInterceptor.Interceptor(handler)
	handler = rateLimitMiddleware.Handle(handler)
	if len(ipKeyFuncHeaders) > 0 {
		handler = newMultiValueHeaderWarning(ipKeyFuncHeaders, log)(handler)
	}
	dialOpts := []grpc.DialOption{
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(as.maxGRPCMessageSize)),
	}
	if as.tlsConfig != nil {
		tlsConfig := as.tlsConfig.Clone()
		tlsConfig.InsecureSkipVerify = true
		dCreds := credentials.NewTLS(tlsConfig)
		dialOpts = append(dialOpts, grpc.WithTransportCredentials(dCreds))
	} else {
		dialOpts = append(dialOpts, grpc.WithTransportCredentials(insecure.NewCredentials()))
	}

	webhookInterceptor := webhook.NewInterceptor(log).Interceptor(as.clients.Kubernetes)

	// HTTP 1.1+JSON Server
	// grpc-ecosystem/grpc-gateway is used to proxy HTTP requests to the corresponding gRPC call
	// NOTE: if a marshaller option is not supplied, grpc-gateway will default to the jsonpb from
	// golang/protobuf. Which does not support types such as time.Time. gogo/protobuf does support
	// time.Time, but does not support custom UnmarshalJSON() and MarshalJSON() methods. Therefore
	// we use our own Marshaler
	gwMuxOpts := runtime.WithMarshalerOption(runtime.MIMEWildcard, new(json.Marshaler))
	gwmux := runtime.NewServeMux(gwMuxOpts,
		runtime.WithIncomingHeaderMatcher(grpcutil.IncomingHeaderMatcher),
		runtime.WithProtoErrorHandler(runtime.DefaultHTTPProtoErrorHandler),
	)
	mustRegisterGWHandler(ctx, infopkg.RegisterInfoServiceHandlerFromEndpoint, gwmux, endpoint, dialOpts)
	mustRegisterGWHandler(ctx, eventpkg.RegisterEventServiceHandlerFromEndpoint, gwmux, endpoint, dialOpts)
	mustRegisterGWHandler(ctx, eventsourcepkg.RegisterEventSourceServiceHandlerFromEndpoint, gwmux, endpoint, dialOpts)
	mustRegisterGWHandler(ctx, sensorpkg.RegisterSensorServiceHandlerFromEndpoint, gwmux, endpoint, dialOpts)
	mustRegisterGWHandler(ctx, workflowpkg.RegisterWorkflowServiceHandlerFromEndpoint, gwmux, endpoint, dialOpts)
	mustRegisterGWHandler(ctx, workflowtemplatepkg.RegisterWorkflowTemplateServiceHandlerFromEndpoint, gwmux, endpoint, dialOpts)
	mustRegisterGWHandler(ctx, cronworkflowpkg.RegisterCronWorkflowServiceHandlerFromEndpoint, gwmux, endpoint, dialOpts)
	mustRegisterGWHandler(ctx, workflowarchivepkg.RegisterArchivedWorkflowServiceHandlerFromEndpoint, gwmux, endpoint, dialOpts)
	mustRegisterGWHandler(ctx, clusterwftemplatepkg.RegisterClusterWorkflowTemplateServiceHandlerFromEndpoint, gwmux, endpoint, dialOpts)
	mustRegisterGWHandler(ctx, syncpkg.RegisterSyncServiceHandlerFromEndpoint, gwmux, endpoint, dialOpts)

	parameterOptionsHandler := parameter.NewOptionsHandler(parameter.OptionsHandlerConfig{
		AllowedHosts: parameterSourceAllowHosts,
	})
	mux.Handle("/api/v1/extensions/parameter-options", as.authenticatedHandler(parameterOptionsHandler))
	mux.Handle("/api/v1/extensions/run-view", as.authenticatedHandler(runView))
	mux.Handle("/api/v1/extensions/jobs/", as.authenticatedHandler(jobs))
	if componentHealth != nil {
		mux.Handle(workflow.ComponentHealthPath, as.authenticatedHandler(componentHealth))
	}
	mux.Handle("/api/v1/extensions/run-action-policy", as.authenticatedPolicyHandler(runaction.NewPolicyHandler(runActionAllowHosts)))
	if runnerFleetHandler != nil {
		resolveFleetNS := func(r *http.Request) string {
			if rest, ok := strings.CutPrefix(r.URL.Path, runnerfleet.PathPrefix+"/pools/"); ok {
				if ns, _, found := strings.Cut(rest, "/"); found && ns != "" {
					return ns
				}
			}
			if ns := r.URL.Query().Get("namespace"); ns != "" {
				return ns
			}
			return as.managedNamespace
		}
		fleetRoute := as.authenticatedHandler(runnerFleetHandler)
		if as.managedNamespace != "" {
			fleetRoute = as.authenticatedInNamespace(runnerFleetHandler, resolveFleetNS)
		}
		mux.Handle(runnerfleet.PathPrefix, fleetRoute)
		mux.Handle(runnerfleet.PathPrefix+"/", fleetRoute)
	}

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		// we must delete this header for API request to prevent "stream terminated by RST_STREAM with error code: PROTOCOL_ERROR" error
		r.Header.Del("Connection")
		webhookInterceptor(w, r, gwmux)
	})

	// emergency environment variable that allows you to disable the artifact service in case of problems
	if os.Getenv("ARGO_ARTIFACT_SERVER") != "false" {
		mux.HandleFunc("/artifacts/", artifactServer.GetOutputArtifact)
		mux.HandleFunc("/input-artifacts/", artifactServer.GetInputArtifact)
		mux.HandleFunc("/artifacts-by-uid/", artifactServer.GetOutputArtifactByUID)
		mux.HandleFunc("/input-artifacts-by-uid/", artifactServer.GetInputArtifactByUID)
		mux.HandleFunc("/artifact-files/", artifactServer.GetArtifactFile)
		mux.HandleFunc("/upload-artifacts/", artifactServer.UploadInputArtifact)
	}
	mux.Handle("/oauth2/redirect", handlers.ProxyHeaders(http.HandlerFunc(as.oAuth2Service.HandleRedirect)))
	mux.Handle("/oauth2/callback", handlers.ProxyHeaders(http.HandlerFunc(as.oAuth2Service.HandleCallback)))
	logoutURL := as.oAuth2Service.LogoutURL()
	logoutHandler, err := logout.NewHandler(as.baseHRef, as.oAuth2Service.LogoutRedirectURL(), as.tlsConfig != nil, logoutURL, as.oAuth2Service.ClientID())
	if err != nil {
		log.WithError(err).Warn(ctx, "Ignoring invalid OIDC end-session endpoint")
	}
	mux.Handle(logout.LogoutEndpoint, logoutHandler)
	mux.HandleFunc("/auth/token", as.tokenLoginHandler)
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		if os.Getenv("ARGO_SERVER_METRICS_AUTH") != "false" {
			md := metadata.New(map[string]string{authcookie.AuthorizationMetadataKey: r.Header.Get("Authorization")})
			for _, c := range r.Cookies() {
				if c.Name == authcookie.AuthorizationCookieName {
					md.Append("cookie", c.Value)
				}
			}
			ctx = metadata.NewIncomingContext(ctx, md)
			if _, err := as.gatekeeper.Context(ctx); err != nil {
				log.WithError(err).Error(ctx, "failed to authenticate /metrics endpoint")
				w.WriteHeader(http.StatusForbidden)
				return
			}
		}
		promhttp.Handler().ServeHTTP(w, r)
	})
	// we only enable HTST if we are secure mode, otherwise you would never be able access the UI
	mux.HandleFunc("/", static.NewFilesServer(as.baseHRef, as.tlsConfig != nil && as.hsts, as.xframeOptions, as.accessControlAllowOrigin, ui.Embedded).ServerFiles)
	return handler
}

// clientSession enforces the timeouts of the browser sessions that /auth/token creates.
// A session past its absolute deadline is removed from the request before any handler or the gatekeeper
// sees it, and the browser is told to forget it, so the request continues as an anonymous one.
// An active session is re-issued once a minute so its idle timeout slides with activity.
// Cookies this process did not sign, such as SSO cookies, are left alone.
func (as *argoServer) clientSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if as.session == nil || r.URL.Path == tokenLoginEndpoint || r.URL.Path == logout.LogoutEndpoint {
			next.ServeHTTP(w, r)
			return
		}
		state := as.session.Inspect(r)
		switch state.Status {
		case authcookie.ExpiredSession:
			as.serverLogger().WithField("path", r.URL.Path).Info(r.Context(), "Rejecting client-token session past its max age")
			authcookie.ClearAuthCookie(w, authcookie.NormalizePath(as.baseHRef), requestSecure(r))
			withoutCookies(r, authcookie.AuthorizationCookieName, authcookie.SessionExpiryCookieName)
		case authcookie.ActiveSession:
			if state.RenewDue {
				as.session.Renew(w, state, authcookie.NormalizePath(as.baseHRef), requestSecure(r))
			}
		}
		next.ServeHTTP(w, r)
	})
}

// serverLogger returns the server logger, which HTTP handlers mounted outside the gRPC interceptors lack in their context.
func (as *argoServer) serverLogger() logging.Logger {
	if as.logger != nil {
		return as.logger
	}
	return logging.NewSlogLogger(logging.Info, logging.Text)
}

// warnLegacyRunnerBrokers logs one warning for each broker entry that omits its mode. Such an
// entry keeps the legacy token handling for the migration window that docs/runner-broker.md
// documents. The warning names the pool and nothing about its tokens, so it is safe to keep in
// the log, and it never stops the server.
func warnLegacyRunnerBrokers(ctx context.Context, brokers []runnerfleet.BrokerEndpoint) {
	log := logging.RequireLoggerFromContext(ctx)
	for _, ep := range brokers {
		if ep.OmitsMode() {
			log.WithFields(logging.Fields{"namespace": ep.Namespace, "pool": ep.Pool}).Warn(ctx, runnerfleet.LegacyModeWarning)
		}
	}
}

// newMultiValueHeaderWarning returns middleware that logs one warning the first time a request carries more than
// one value in any of headers. For the rate-limit key headers that usually means the ingress forwards client-supplied
// values, so clients can choose their own rate-limit key.
func newMultiValueHeaderWarning(headers []string, log logging.Logger) func(http.Handler) http.Handler {
	var once sync.Once
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if header := multiValueHeader(r, headers); header != "" {
				once.Do(func() {
					log.WithField("header", header).Warn(r.Context(), "A rate-limit key header arrived with several values; the ingress may be forwarding client-supplied values, so clients can choose their own rate-limit key")
				})
			}
			next.ServeHTTP(w, r)
		})
	}
}

// multiValueHeader returns the first of headers that the request sends more than once or as a comma-separated list, or "".
func multiValueHeader(r *http.Request, headers []string) string {
	for _, header := range headers {
		values := r.Header.Values(header)
		if len(values) > 1 {
			return header
		}
		for _, value := range values {
			if strings.Contains(value, ",") {
				return header
			}
		}
	}
	return ""
}

// requestSecure reports whether the browser reached the server over TLS, directly or through an ingress that sets X-Forwarded-Proto.
func requestSecure(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// withoutCookies removes the named cookies from the request, leaving every other cookie in place.
func withoutCookies(r *http.Request, names ...string) {
	var kept []string
	for _, line := range r.Header.Values("Cookie") {
		parsed := (&http.Request{Header: http.Header{"Cookie": []string{line}}}).Cookies()
		var remaining []string
		for _, c := range parsed {
			if !slices.Contains(names, c.Name) {
				remaining = append(remaining, c.String())
			}
		}
		if len(remaining) == len(parsed) {
			kept = append(kept, line)
			continue
		}
		if len(remaining) > 0 {
			kept = append(kept, strings.Join(remaining, "; "))
		}
	}
	if len(kept) == 0 {
		r.Header.Del("Cookie")
		return
	}
	r.Header["Cookie"] = kept
}

func (as *argoServer) authenticatedHandler(next http.Handler) http.Handler {
	return as.authenticateExtension(next, true, nil)
}

func (as *argoServer) authenticatedPolicyHandler(next http.Handler) http.Handler {
	return as.authenticateExtension(next, false, nil)
}

func (as *argoServer) authenticatedInNamespace(next http.Handler, resolve func(*http.Request) string) http.Handler {
	return as.authenticateExtension(next, true, resolve)
}

func (as *argoServer) authenticateExtension(next http.Handler, requiresCallerRBAC bool, resolve func(*http.Request) string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var namespace string
		values := r.URL.Query()["namespace"]
		if resolve != nil {
			namespace = resolve(r)
			if namespace == "" {
				http.NotFound(w, r)
				return
			}
		} else if len(values) > 0 && requiresCallerRBAC {
			namespace = values[0]
		}
		if requiresCallerRBAC && (len(values) > 1 || (len(values) == 1 && values[0] != namespace)) {
			http.Error(w, "conflicting namespace", http.StatusBadRequest)
			return
		}
		if requiresCallerRBAC && as.managedNamespace != "" && namespace != as.managedNamespace {
			http.NotFound(w, r)
			return
		}
		md := metadata.New(nil)
		if authorization := r.Header.Get("Authorization"); authorization != "" {
			md.Set(authcookie.AuthorizationMetadataKey, authorization)
		}
		for _, cookie := range r.Header.Values("Cookie") {
			md.Append("cookie", cookie)
		}
		// gRPC requests get a logger from the interceptors; HTTP extension
		// routes are mounted outside them, and SSO and client auth both log.
		logger := as.logger
		if logger == nil {
			logger = logging.NewSlogLogger(logging.Info, logging.Text)
		}
		ctx := logging.WithLogger(r.Context(), logger)
		authenticatedContext, err := as.gatekeeper.ContextWithRequest(metadata.NewIncomingContext(ctx, md), types.NamespaceHolder(namespace))
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"unauthorized"}`))
			return
		}
		if requiresCallerRBAC && !auth.CanUseParameterSources(authenticatedContext) {
			http.Error(w, "this extension requires client auth or SSO with RBAC", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r.WithContext(authenticatedContext))
	})
}

// validateArtifactDriverConnections validates that all configured artifact drivers can be connected to
func (as *argoServer) validateArtifactDriverConnections(ctx context.Context, cfg *config.Config) error {
	log := logging.RequireLoggerFromContext(ctx)
	if len(cfg.ArtifactDrivers) == 0 {
		log.Info(ctx, "No artifact drivers configured, skipping connection validation")
		return nil
	}

	log.Info(ctx, "Validating artifact driver connections")

	var wg sync.WaitGroup
	errorChannel := make(chan error, len(cfg.ArtifactDrivers))

	// Validate each driver connection in parallel
	for _, driver := range cfg.ArtifactDrivers {
		wg.Go(func() {
			// Create a new driver connection
			pluginDriver, err := plugin.NewDriver(ctx, driver.Name, driver.Name.SocketPath(), driver.ConnectionTimeout())
			if err != nil {
				errorChannel <- fmt.Errorf("failed to connect to artifact driver %s: %w", driver.Name, err)
				return
			}

			// Close the connection after validation
			defer func() {
				if closeErr := pluginDriver.Close(); closeErr != nil {
					log.WithError(closeErr).WithField("driver", driver.Name).Warn(ctx, "Failed to close connection to artifact driver")
				}
			}()

			log.WithField("driver", driver.Name).Info(ctx, "Successfully validated connection to artifact driver")
		})
	}

	// Wait for all validations to complete
	wg.Wait()
	close(errorChannel)

	// Collect any errors
	var connectionErrors []string
	for err := range errorChannel {
		connectionErrors = append(connectionErrors, err.Error())
	}

	if len(connectionErrors) > 0 {
		errorMsg := fmt.Sprintf("Artifact driver connection validation failed: %v", connectionErrors)
		log.WithField("errors", connectionErrors).Error(ctx, errorMsg)
		return errors.New(errorMsg)
	}

	log.WithField("driverCount", len(cfg.ArtifactDrivers)).Info(ctx, "Artifact driver connection validation passed: All configured artifact drivers are accessible")
	return nil
}

// validateArtifactDriverImages validates that the artifact driver images are present in the server pod
func (as *argoServer) validateArtifactDriverImages(ctx context.Context, cfg *config.Config) error {
	log := logging.RequireLoggerFromContext(ctx)
	if len(cfg.ArtifactDrivers) == 0 {
		log.Info(ctx, "No artifact drivers configured, skipping validation")
		return nil
	}

	log.Info(ctx, "Validating artifact driver images against server pod")

	// Get the current pod name using the standard Argo pattern
	podName, err := k8sutil.GetCurrentPodName(ctx, as.clients.Kubernetes, as.namespace, "app=argo-server")
	if err != nil {
		log.WithError(err).Warn(ctx, "Failed to get current pod name, cannot validate artifact driver images")
		return nil
	}

	log.WithField("podName", podName).Debug(ctx, "Found argo-server pod for validation")

	// Get the current pod to check the available images
	pod, err := as.clients.Kubernetes.CoreV1().Pods(as.namespace).Get(ctx, podName, metav1.GetOptions{})
	if err != nil {
		log.WithError(err).WithField("podName", podName).Warn(ctx, "Failed to get current pod, cannot validate artifact driver images")
		return nil
	}

	// Get missing images
	images := make([]string, 0, len(cfg.ArtifactDrivers))
	for _, driver := range cfg.ArtifactDrivers {
		images = append(images, driver.Image)
	}

	for _, container := range pod.Spec.Containers {
		images = slices.DeleteFunc(images, func(image string) bool {
			return image == container.Image
		})
	}

	if len(images) > 0 {
		errorMsg := fmt.Sprintf("Artifact driver validation failed: The following artifact driver images are not present in the server pod: %v. Please ensure all artifact driver images are included in the argo-server pod.", images)
		log.Error(ctx, errorMsg)
		return errors.New(errorMsg)
	}

	log.WithField("driverCount", len(cfg.ArtifactDrivers)).Info(ctx, "Artifact driver validation passed: All configured artifact driver images are present in the server pod")
	return nil
}

type registerFunc func(ctx context.Context, mux *runtime.ServeMux, endpoint string, opts []grpc.DialOption) error

// mustRegisterGWHandler is a convenience function to register a gateway handler
func mustRegisterGWHandler(ctx context.Context, register registerFunc, mux *runtime.ServeMux, endpoint string, opts []grpc.DialOption) {
	err := register(ctx, mux, endpoint, opts)
	if err != nil {
		panic(err)
	}
}

// checkServeErr checks the error from a .Serve() call to decide if it was a graceful shutdown
func (as *argoServer) checkServeErr(ctx context.Context, name string, err error) {
	log := logging.RequireLoggerFromContext(ctx)
	nameField := logging.Fields{"name": name}
	if err != nil {
		if as.stopCh != nil {
			log.WithFields(nameField).WithError(err).Error(ctx, "server failure")
			os.Exit(1)
		}
		// a nil stopCh indicates a graceful shutdown
		log.WithFields(nameField).WithError(err).Info(ctx, "graceful shutdown with error")
	} else {
		log.WithFields(nameField).Info(ctx, "graceful shutdown")
	}
}
