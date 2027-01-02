// Package control wires the MotherBase control plane into a single HTTP server:
// authentication, configuration, workloads, artifacts, secrets, logs, host
// metrics, data services, gateway routing, and internal runtime endpoints.
package control

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/tai-kun/ctxlock"
	"k8s.io/client-go/kubernetes"

	"github.com/tai-kun/motherbase/internal/artifacts"
	"github.com/tai-kun/motherbase/internal/auth"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/data/kv"
	"github.com/tai-kun/motherbase/internal/data/s3"
	"github.com/tai-kun/motherbase/internal/data/sqlitedb"
	"github.com/tai-kun/motherbase/internal/gateway"
	"github.com/tai-kun/motherbase/internal/hostmonitor"
	"github.com/tai-kun/motherbase/internal/logging"
	"github.com/tai-kun/motherbase/internal/mesh"
	"github.com/tai-kun/motherbase/internal/runtime/k8s"
	"github.com/tai-kun/motherbase/internal/secrets"
	"github.com/tai-kun/motherbase/internal/store"
	"github.com/tai-kun/motherbase/internal/webui"
)

const (
	defaultConfigYAML       = "project:\n  name: motherbase\n  env: prod\n"
	gatewayTLSModeEnv       = "MOTHERBASE_GATEWAY_TLS_MODE"
	gatewayTLSEmailEnv      = "MOTHERBASE_GATEWAY_TLS_EMAIL"
	gatewayTLSDomainsEnv    = "MOTHERBASE_GATEWAY_TLS_DOMAINS"
	gatewayTLSStorageDirEnv = "MOTHERBASE_GATEWAY_TLS_STORAGE_DIR"
	workloadURLEnv          = "MOTHERBASE_WORKLOAD_URL"
	defaultNamespace        = "motherbase"
	defaultImage            = "motherbase:dev"
	defaultIsolateRunnerURL = "http://motherbase-isolate-runner:8082"
	defaultControlPort      = 8080
	defaultS3Region         = "us-east-1"
	defaultWorkloadHost     = "mb.localhost"
	artifactReadMaxBytes    = 256 << 20
	runtimeLogBodyMaxBytes  = 2 << 20
	maxRuntimeLogEntries    = 1000
	maxRuntimeLogMessage    = 64 << 10
	capabilityRefreshLead   = 60
	minCapabilityRefresh    = 30
	// workloadBootstrapTokenTTL bounds the lifetime of workload bootstrap
	// tokens: a token minted under a configuration revision stops granting
	// capabilities 24h after that revision was recorded (fail-closed).
	workloadBootstrapTokenTTL = 24 * time.Hour
	artifactUploadLimit       = 2
	janitorInterval           = 5 * time.Minute
	janitorSweepTimeout       = 30 * time.Second
	defaultReconcileTimeout   = 30 * time.Second
	logRetention              = 30 * 24 * time.Hour
	logPruneMaxRows           = int64(1_000_000)
)

// Options configures a control-plane Server.
type Options struct {
	DataDir              string
	InternalSecret       string
	BootstrapToken       string
	MasterKey            []byte
	SecureCookies        bool
	ControlPlaneURL      string
	PublicBaseURL        string
	WorkloadBaseURL      string
	AdminHost            string
	IsolateRunnerURL     string
	Namespace            string
	Image                string
	StandardStorageClass string
	FastStorageClass     string
	GPUResourceName      string
	ControlPlanePort     int32
	KubeClient           kubernetes.Interface
	Logger               *slog.Logger
	Now                  func() time.Time
	HostProcRoot         string
	ReconcileTimeout     time.Duration
}

type snapshot struct {
	spec          *configspec.Spec
	active        map[string]k8s.ActiveArtifact
	revision      store.ConfigRevision
	canonicalYAML string
}

// Server is the wired MotherBase control plane.
type Server struct {
	opts Options

	store         *store.Store
	secretStore   *secrets.Store
	artifactStore *artifacts.Store
	broadcaster   *logging.Broadcaster
	logger        *slog.Logger
	authService   *auth.Service
	sqliteService *sqlitedb.Service
	kvService     *kv.Service
	s3Service     *s3.Service
	logService    *logging.Service
	hostCollector *hostmonitor.Collector
	authorizer    *mesh.Authorizer
	capabilities  *mesh.CapabilityManager
	reconciler    workloadReconciler
	gateway       *gateway.Gateway
	webUI         http.Handler
	uploadSlots   chan struct{}

	state       atomic.Pointer[snapshot]
	configMu    ctxlock.Mutex
	reconcileMu ctxlock.Mutex

	janitorCtx    context.Context
	janitorCancel context.CancelFunc
	janitorDone   chan struct{}

	closeOnce sync.Once
	closeErr  error

	tls atomic.Pointer[gateway.TLSConfig]
}

// WorkloadBootstrapToken derives the bootstrap token for a workload from the
// control-plane internal secret.
func WorkloadBootstrapToken(internalSecret, workload string) string {
	mac := hmac.New(sha256.New, []byte(internalSecret))
	_, _ = mac.Write([]byte("motherbase-workload:" + workload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func deriveS3SecretKey(internalSecret string) string {
	mac := hmac.New(sha256.New, []byte(internalSecret))
	_, _ = mac.Write([]byte("motherbase-s3-secret-key"))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func ensurePrivateDataDir(path string) error {
	return ensurePrivateDataDirWith(path, os.Chmod, probeDataDirWritable)
}

func ensurePrivateDataDirWith(path string, chmod func(string, fs.FileMode) error, probe func(string) error) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("control: create data directory: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("control: stat data directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("control: data directory %q is not a directory", path)
	}
	if chmod == nil {
		chmod = os.Chmod
	}
	if err := chmod(path, 0o700); err != nil {
		if !isChmodPermissionError(err) {
			return fmt.Errorf("control: secure data directory: %w", err)
		}
		if probe == nil {
			probe = probeDataDirWritable
		}
		if probeErr := probe(path); probeErr != nil {
			return fmt.Errorf("control: data directory is not writable: %w", errors.Join(err, probeErr))
		}
		return nil
	}
	return nil
}

func isChmodPermissionError(err error) bool {
	return errors.Is(err, os.ErrPermission) ||
		errors.Is(err, syscall.EPERM) ||
		errors.Is(err, syscall.EACCES) ||
		errors.Is(err, syscall.EROFS)
}

func probeDataDirWritable(path string) error {
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return fmt.Errorf("control: generate probe name: %w", err)
	}
	probe := filepath.Join(path, ".motherbase-write-probe-"+hex.EncodeToString(random[:]))
	file, err := os.OpenFile(probe, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // probe file is created inside the configured data directory
	if err != nil {
		return err
	}
	closeErr := file.Close()
	removeErr := os.Remove(probe)
	return errors.Join(closeErr, removeErr)
}

func normalizeHTTPURL(raw, field string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("control: %s is required", field)
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "", fmt.Errorf("control: %s must not contain whitespace", field)
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || !parsed.IsAbs() || parsed.Host == "" {
		return "", fmt.Errorf("control: %s must be an absolute http(s) URL", field)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("control: %s must be an absolute http(s) URL", field)
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("control: %s must not include a query or fragment", field)
	}
	return strings.TrimRight(trimmed, "/"), nil
}

func rejectBaseURLPath(raw, field string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return fmt.Errorf("control: %s must be an absolute http(s) URL", field)
	}
	if (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("control: %s must not include a path, query, or fragment", field)
	}
	return nil
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func resolveWorkloadBaseURL(opts *Options) (string, error) {
	adminHost := startupAdminHost(opts)
	raw := strings.TrimSpace(opts.WorkloadBaseURL)
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv(workloadURLEnv))
	}
	if raw != "" {
		workloadURL, err := normalizeHTTPURL(raw, "workload base URL")
		if err != nil {
			return "", err
		}
		if err := rejectBaseURLPath(workloadURL, "workload base URL"); err != nil {
			return "", err
		}
		parsed, parseErr := url.Parse(workloadURL)
		if parseErr != nil || parsed.Host == "" {
			return "", errors.New("control: workload base URL must be an absolute http(s) URL")
		}
		if hostValuesEqual(parsed.Host, adminHost) {
			return "", fmt.Errorf("control: workload base URL host %q must differ from admin host %q", parsed.Host, adminHost)
		}
		return workloadURL, nil
	}
	public, err := url.Parse(opts.PublicBaseURL)
	if err != nil || public.Host == "" {
		return "", errors.New("control: public base URL must be an absolute http(s) URL")
	}
	if !isLoopbackHost(strings.ToLower(public.Hostname())) {
		return "", errors.New("control: workload base URL is required when public base URL is not loopback: set MOTHERBASE_WORKLOAD_URL")
	}
	if hostValuesEqual(public.Host, adminHost) {
		replacement := *public
		replacement.Host = defaultWorkloadHost
		if port := public.Port(); port != "" {
			replacement.Host = defaultWorkloadHost + ":" + port
		}
		replacement.Path = ""
		replacement.RawPath = ""
		if hostValuesEqual(replacement.Host, adminHost) {
			return "", fmt.Errorf("control: workload base URL host must differ from admin host %q: set MOTHERBASE_WORKLOAD_URL", adminHost)
		}
		return replacement.String(), nil
	}
	return opts.PublicBaseURL, nil
}

func normalizeOptions(options *Options) (Options, error) {
	opts := *options
	dataDir := strings.TrimSpace(opts.DataDir)
	if dataDir == "" {
		return Options{}, errors.New("control: data dir is required")
	}
	opts.DataDir = dataDir
	if strings.TrimSpace(opts.InternalSecret) == "" {
		return Options{}, errors.New("control: internal secret is required")
	}
	controlURL, err := normalizeHTTPURL(opts.ControlPlaneURL, "control plane URL")
	if err != nil {
		return Options{}, err
	}
	opts.ControlPlaneURL = controlURL
	if strings.TrimSpace(opts.PublicBaseURL) == "" {
		opts.PublicBaseURL = controlURL
	} else {
		publicURL, publicErr := normalizeHTTPURL(opts.PublicBaseURL, "public base URL")
		if publicErr != nil {
			return Options{}, publicErr
		}
		opts.PublicBaseURL = publicURL
	}
	if err := rejectBaseURLPath(opts.PublicBaseURL, "public base URL"); err != nil {
		return Options{}, err
	}
	workloadURL, err := resolveWorkloadBaseURL(&opts)
	if err != nil {
		return Options{}, err
	}
	opts.WorkloadBaseURL = workloadURL
	if strings.TrimSpace(opts.IsolateRunnerURL) == "" {
		opts.IsolateRunnerURL = defaultIsolateRunnerURL
	} else {
		runnerURL, runnerErr := normalizeHTTPURL(opts.IsolateRunnerURL, "isolate runner URL")
		if runnerErr != nil {
			return Options{}, runnerErr
		}
		opts.IsolateRunnerURL = runnerURL
	}
	if opts.Namespace == "" {
		opts.Namespace = defaultNamespace
	}
	if opts.Image == "" {
		opts.Image = defaultImage
	}
	if opts.ControlPlanePort == 0 {
		opts.ControlPlanePort = defaultControlPort
	}
	if opts.ControlPlanePort < 1 || opts.ControlPlanePort > 65535 {
		return Options{}, fmt.Errorf("control: control plane port %d is out of range", opts.ControlPlanePort)
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.ReconcileTimeout <= 0 {
		opts.ReconcileTimeout = defaultReconcileTimeout
	}
	return opts, nil
}

// New constructs a control-plane Server from opts, loading persisted state and
// wiring all services and the HTTP gateway.
func New(opts Options) (*Server, error) { //nolint:gocritic // public API takes Options by value
	normalized, err := normalizeOptions(&opts)
	if err != nil {
		return nil, err
	}
	if err := ensurePrivateDataDir(normalized.DataDir); err != nil {
		return nil, err
	}

	st, err := store.Open(filepath.Join(normalized.DataDir, "control.db"))
	if err != nil {
		return nil, err
	}
	var cleanups []func() error
	runCleanup := func() {
		for i := len(cleanups) - 1; i >= 0; i-- {
			_ = cleanups[i]()
		}
	}
	fail := func(err error) (*Server, error) {
		runCleanup()
		return nil, err
	}
	cleanups = append(cleanups, st.Close)

	initial, err := loadInitialState(context.Background(), st)
	if err != nil {
		return fail(err)
	}

	key := normalized.MasterKey
	if key == nil {
		key, err = secrets.LoadOrCreateMasterKey(normalized.DataDir)
		if err != nil {
			return fail(fmt.Errorf("control: load master key: %w", err))
		}
	}
	secretStore, err := secrets.New(st, key)
	if err != nil {
		return fail(fmt.Errorf("control: create secret store: %w", err))
	}
	normalized.MasterKey = nil

	artifactStore, err := artifacts.New(normalized.DataDir, st)
	if err != nil {
		return fail(err)
	}

	broadcaster := logging.NewBroadcaster()
	cleanups = append(cleanups, func() error {
		broadcaster.Close()
		return nil
	})
	storeHandler := logging.NewHandler(st, broadcaster, logging.HandlerOptions{
		Source:   "control",
		MinLevel: slog.LevelInfo,
	})
	var logger *slog.Logger
	if normalized.Logger != nil {
		logger = slog.New(teeHandler{handlers: []slog.Handler{normalized.Logger.Handler(), storeHandler}})
	} else {
		logger = slog.New(storeHandler)
	}

	capabilities, err := mesh.NewCapabilityManager([]byte(normalized.InternalSecret), mesh.DefaultCapabilityTTL)
	if err != nil {
		return fail(fmt.Errorf("control: create capability manager: %w", err))
	}
	authorizer, err := mesh.NewAuthorizer(initial.spec)
	if err != nil {
		return fail(fmt.Errorf("control: create authorizer: %w", err))
	}

	srv := &Server{
		opts:          normalized,
		store:         st,
		secretStore:   secretStore,
		artifactStore: artifactStore,
		broadcaster:   broadcaster,
		logger:        logger,
		authorizer:    authorizer,
		capabilities:  capabilities,
		webUI:         webui.Handler(),
		uploadSlots:   make(chan struct{}, artifactUploadLimit),
	}
	srv.state.Store(initial)

	authService, err := auth.NewService(auth.Options{
		Store:          st,
		Spec:           srv.currentSpec,
		SecretResolver: secretStore,
		BootstrapToken: normalized.BootstrapToken,
		SecureCookies:  normalized.SecureCookies,
		PublicURL:      normalized.PublicBaseURL,
		AdminHost:      normalized.AdminHost,
		AdminHostFunc:  srv.adminHost,
		FlowKey:        []byte(normalized.InternalSecret),
		Now:            normalized.Now,
		Logger:         logger,
	})
	if err != nil {
		return fail(fmt.Errorf("control: create auth service: %w", err))
	}
	srv.authService = authService

	sqliteService, err := sqlitedb.New(sqlitedb.Options{
		DataDir: normalized.DataDir,
		Spec:    srv.currentSQLiteSpec,
		Authz:   authorizer,
		Logger:  logger,
	})
	if err != nil {
		return fail(err)
	}
	srv.sqliteService = sqliteService
	cleanups = append(cleanups, sqliteService.Close)

	kvOpts := kv.Options{
		Spec:            srv.currentSpec,
		Authz:           authorizer,
		Now:             normalized.Now,
		Logger:          logger,
		FenceSource:     st,
		JanitorInterval: time.Minute,
	}
	kvStore := kv.New(kvOpts)
	kvService := kv.NewServiceWithStore(kvStore, kvOpts)
	srv.kvService = kvService
	cleanups = append(cleanups, kvService.Close)

	s3Service, err := s3.New(s3.Options{
		DataDir:   normalized.DataDir,
		Spec:      srv.currentSpec,
		Authz:     authorizer,
		BaseURL:   normalized.WorkloadBaseURL,
		AccessKey: "motherbase",
		SecretKey: deriveS3SecretKey(normalized.InternalSecret),
		Region:    defaultS3Region,
		Now:       normalized.Now,
		Logger:    logger,
	})
	if err != nil {
		return fail(err)
	}
	srv.s3Service = s3Service
	cleanups = append(cleanups, s3Service.Close)
	if reconcileErr := srv.reconcileS3BucketStorage(context.Background()); reconcileErr != nil {
		logger.Error("reconcile s3 bucket storage at startup failed", "error", reconcileErr)
	}
	if retryErr := srv.retryS3PurgeDebts(context.Background()); retryErr != nil {
		logger.Error("retry pending s3 bucket purges at startup failed", "error", retryErr)
	}

	srv.logService = logging.NewService(st, broadcaster, authorizer)
	srv.hostCollector = hostmonitor.New(hostmonitor.Options{
		ProcRoot: normalized.HostProcRoot,
		DiskPath: normalized.DataDir,
		Now:      normalized.Now,
	})
	if normalized.KubeClient != nil {
		srv.reconciler = &k8sReconciler{
			client: normalized.KubeClient,
			base: k8s.ReconcilerOptions{
				RenderOptions: renderOptionsFrom(&normalized),
				Logger:        logger,
			},
			internalSecret: normalized.InternalSecret,
		}
	} else {
		srv.reconciler = &noopReconciler{namespace: normalized.Namespace}
	}

	apiHandler := srv.apiHandler()
	gw, err := gateway.New(gateway.Options{
		Next:          apiHandler,
		Routes:        &routeProvider{srv: srv},
		Auth:          humanAuthenticator{svc: authService},
		Authz:         authorizer,
		Capabilities:  capabilityAdapter{mgr: capabilities},
		Logger:        logger,
		Now:           normalized.Now,
		AdminHostFunc: srv.adminHost,
		TrustedProxies: func() []string {
			return append([]string(nil), srv.currentSpec().Auth.Perimeter.TrustedProxies...)
		},
	})
	if err != nil {
		return fail(fmt.Errorf("control: create gateway: %w", err))
	}
	if err := gw.UpdateSecurity(gatewaySecurity(srv.currentSpec())); err != nil {
		return fail(fmt.Errorf("control: apply initial gateway security: %w", err))
	}
	srv.gateway = gw
	srv.updateTLSConfig(srv.currentSpec())

	if reconcileErr := srv.reconcileWithTimeout(context.Background()); reconcileErr != nil {
		logger.Error("initial reconciliation failed", "error", reconcileErr)
	}
	srv.startJanitor()
	return srv, nil
}

func renderOptionsFrom(opts *Options) k8s.RenderOptions {
	renderOpts := k8s.RenderOptions{
		Namespace:             opts.Namespace,
		Image:                 opts.Image,
		ControlPlaneURL:       opts.ControlPlaneURL,
		ControlPlanePort:      opts.ControlPlanePort,
		ControlPlaneNamespace: opts.Namespace,
	}
	if opts.StandardStorageClass != "" {
		renderOpts.StandardStorageClass = opts.StandardStorageClass
	}
	if opts.FastStorageClass != "" {
		renderOpts.FastStorageClass = opts.FastStorageClass
	}
	if opts.GPUResourceName != "" {
		renderOpts.GPUResourceName = opts.GPUResourceName
	}
	return renderOpts
}

func defaultConfigSpec() (*configspec.Spec, error) {
	spec, err := configspec.Parse([]byte(defaultConfigYAML))
	if err != nil {
		return nil, fmt.Errorf("control: parse default configuration: %w", err)
	}
	mode := strings.ToLower(strings.TrimSpace(os.Getenv(gatewayTLSModeEnv)))
	email := strings.TrimSpace(os.Getenv(gatewayTLSEmailEnv))
	domainsRaw := strings.TrimSpace(os.Getenv(gatewayTLSDomainsEnv))
	storageDir := strings.TrimSpace(os.Getenv(gatewayTLSStorageDirEnv))
	if mode == "" && email == "" && domainsRaw == "" && storageDir == "" {
		return spec, nil
	}
	if mode == "" {
		return nil, errors.New("control: gateway TLS configuration requires MOTHERBASE_GATEWAY_TLS_MODE")
	}
	var domains []string
	if domainsRaw != "" {
		for _, raw := range strings.Split(domainsRaw, ",") {
			domain := strings.TrimSpace(raw)
			if domain == "" {
				return nil, errors.New("control: gateway TLS domains must not contain empty entries")
			}
			domains = append(domains, domain)
		}
	}
	tls := &spec.Gateway.TLS
	tls.Mode = mode
	tls.Email = email
	tls.Domains = domains
	tls.StorageDir = storageDir
	if errs := configspec.Validate(spec); len(errs) > 0 {
		return nil, fmt.Errorf("control: invalid gateway TLS configuration: %w", errs)
	}
	return spec, nil
}

func loadInitialState(ctx context.Context, st *store.Store) (*snapshot, error) {
	revision, err := st.CurrentConfig(ctx)
	var spec *configspec.Spec
	var canonicalYAML string
	switch {
	case errors.Is(err, store.ErrNotFound):
		spec, err = defaultConfigSpec()
		if err != nil {
			return nil, err
		}
		encoded, encodeErr := configspec.EncodeYAML(spec)
		if encodeErr != nil {
			return nil, encodeErr
		}
		canonicalYAML = string(encoded)
		sum := sha256.Sum256(encoded)
		revision = store.ConfigRevision{
			Revision: 0,
			YAML:     canonicalYAML,
			ETag:     hex.EncodeToString(sum[:]),
		}
	case err != nil:
		return nil, fmt.Errorf("control: load configuration: %w", err)
	default:
		spec, err = configspec.ParseStored([]byte(revision.YAML))
		if err != nil {
			return nil, fmt.Errorf("control: parse stored configuration revision %d: %w", revision.Revision, err)
		}
		encoded, encodeErr := configspec.EncodeYAML(spec)
		if encodeErr != nil {
			return nil, encodeErr
		}
		canonicalYAML = string(encoded)
	}
	active, err := hydrateActive(ctx, st, spec)
	if err != nil {
		return nil, err
	}
	if revision.Revision > 0 {
		expected := configRevisionETag(revision.YAML, revision.Revision)
		if revision.ETag != expected {
			if err := st.UpdateConfigETag(ctx, revision.Revision, expected); err != nil {
				return nil, fmt.Errorf("control: correct stored configuration etag for revision %d: %w", revision.Revision, err)
			}
			revision.ETag = expected
		}
	}
	return &snapshot{
		spec:          spec,
		active:        active,
		revision:      revision,
		canonicalYAML: canonicalYAML,
	}, nil
}

func configRevisionETag(yaml string, revision int64) string {
	sum := sha256.Sum256([]byte(yaml + strconv.FormatInt(revision, 10)))
	return hex.EncodeToString(sum[:])
}

func hydrateActive(ctx context.Context, st *store.Store, spec *configspec.Spec) (map[string]k8s.ActiveArtifact, error) {
	states, err := st.ListWorkloadStates(ctx)
	if err != nil {
		return nil, fmt.Errorf("control: list workload states: %w", err)
	}
	active := make(map[string]k8s.ActiveArtifact)
	for i := range states {
		state := states[i]
		if state.ActiveDigest == "" {
			continue
		}
		workload, exists := spec.Workloads[state.Name]
		if !exists || workload.Runtime == "oci-pod" {
			continue
		}
		artifact, artifactErr := st.ArtifactByDigest(ctx, state.Name, state.ActiveDigest)
		if errors.Is(artifactErr, store.ErrNotFound) {
			continue
		}
		if artifactErr != nil {
			return nil, fmt.Errorf("control: load active artifact for workload %q: %w", state.Name, artifactErr)
		}
		active[state.Name] = k8s.ActiveArtifact{
			Digest:     artifact.Digest,
			Generation: artifact.Generation,
		}
	}
	return active, nil
}

func (s *Server) currentState() *snapshot {
	return s.state.Load()
}

func (s *Server) currentSpec() *configspec.Spec {
	snap := s.state.Load()
	if snap == nil || snap.spec == nil {
		return &configspec.Spec{}
	}
	return snap.spec
}

func (s *Server) adminHost() string {
	if spec := s.currentSpec(); spec != nil {
		if h := strings.ToLower(strings.TrimSpace(spec.Gateway.AdminHost)); h != "" {
			return h
		}
	}
	return startupAdminHost(&s.opts)
}

func startupAdminHost(opts *Options) string {
	if h := strings.ToLower(strings.TrimSpace(opts.AdminHost)); h != "" {
		return h
	}
	if h := publicURLHostLower(os.Getenv("MOTHERBASE_PUBLIC_URL")); h != "" {
		return h
	}
	return "localhost"
}

func publicURLHostLower(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" {
		return ""
	}
	return strings.ToLower(parsed.Host)
}

func hostBareName(host string) string {
	u := &url.URL{Host: strings.TrimSpace(host)}
	return strings.ToLower(u.Hostname())
}

func hostValuesEqual(a, b string) bool {
	a = strings.ToLower(strings.TrimSpace(a))
	b = strings.ToLower(strings.TrimSpace(b))
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	return hostBareName(a) == hostBareName(b)
}

func (s *Server) isAdminHost(requestHost string) bool {
	return hostValuesEqual(requestHost, s.adminHost())
}

func (s *Server) currentSQLiteSpec() *configspec.Spec {
	spec := s.currentSpec()
	view := spec.Clone()
	for name, db := range view.Databases {
		if len(configspec.UnsupportedDatabaseFeatures(name, &db)) == 0 {
			continue
		}
		db.PITR = false
		db.Extensions = []string{"fts5", "sqlite-vec"}
		view.Databases[name] = db
	}
	return view
}

func (s *Server) now() time.Time {
	return s.opts.Now().UTC()
}

// Handler returns the gateway-wrapped HTTP handler exposing the full control
// plane surface.
func (s *Server) Handler() http.Handler {
	if s == nil || s.gateway == nil {
		return http.NotFoundHandler()
	}
	return s.gateway.Handler()
}

// TLSConfig returns the current gateway TLS configuration mapped from the
// active configuration.
func (s *Server) TLSConfig() gateway.TLSConfig {
	if s == nil {
		return gateway.TLSConfig{}
	}
	current := s.tls.Load()
	if current == nil {
		return gateway.TLSConfig{}
	}
	cfg := *current
	cfg.Domains = append([]string(nil), cfg.Domains...)
	return cfg
}

func (s *Server) updateTLSConfig(spec *configspec.Spec) {
	cfg := tlsConfigFromSpec(spec, s.opts.DataDir)
	s.tls.Store(&cfg)
}

func tlsConfigFromSpec(spec *configspec.Spec, dataDir string) gateway.TLSConfig {
	if spec == nil {
		return gateway.TLSConfig{}
	}
	tls := spec.Gateway.TLS
	cfg := gateway.TLSConfig{
		Mode:       tls.Mode,
		Email:      tls.Email,
		Domains:    append([]string(nil), tls.Domains...),
		CertFile:   tls.CertFile,
		KeyFile:    tls.KeyFile,
		StorageDir: tls.StorageDir,
	}
	if cfg.Mode == "acme" && strings.TrimSpace(cfg.StorageDir) == "" {
		cfg.StorageDir = filepath.Join(dataDir, "acme")
	}
	return cfg
}

func (s *Server) startJanitor() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.janitorCtx = ctx
	s.janitorCancel = cancel
	s.janitorDone = done
	go func() {
		defer close(done)
		ticker := time.NewTicker(janitorInterval)
		defer ticker.Stop()
		s.runJanitorSweep()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.runJanitorSweep()
			}
		}
	}()
}

func (s *Server) runJanitorSweep() {
	if s == nil || s.store == nil {
		return
	}
	now := s.now()
	s.runJanitorOperation("delete expired sessions", func(ctx context.Context) error {
		return s.store.DeleteExpiredSessions(ctx, now)
	})
	s.runJanitorOperation("prune logs", func(ctx context.Context) error {
		return s.store.PruneLogs(ctx, now.Add(-logRetention), logPruneMaxRows)
	})
	type orphanGC interface {
		GCOrphans(context.Context) error
	}
	if gc, ok := any(s.s3Service).(orphanGC); ok {
		s.runJanitorOperation("collect s3 orphans", gc.GCOrphans)
	}
}

func (s *Server) runJanitorOperation(name string, operation func(context.Context) error) {
	parent := s.janitorCtx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, janitorSweepTimeout)
	defer cancel()
	if err := operation(ctx); err != nil && !errors.Is(err, context.Canceled) {
		if s.logger != nil {
			s.logger.Warn("control janitor operation failed", "operation", name, "error", err)
		}
	}
}

// Close gracefully releases the resources owned by the server. It is safe to
// call multiple times.
func (s *Server) Close(ctx context.Context) error {
	if s == nil {
		return nil
	}
	_ = ctx
	s.closeOnce.Do(func() {
		var errs []error
		if s.janitorCancel != nil {
			s.janitorCancel()
			if s.janitorDone != nil {
				<-s.janitorDone
			}
		}
		if s.sqliteService != nil {
			if err := s.sqliteService.Close(); err != nil {
				errs = append(errs, err)
			}
		}
		if s.s3Service != nil {
			if err := s.s3Service.Close(); err != nil {
				errs = append(errs, err)
			}
		}
		if s.kvService != nil {
			if err := s.kvService.Close(); err != nil {
				errs = append(errs, err)
			}
		}
		if s.broadcaster != nil {
			s.broadcaster.Close()
		}
		if s.store != nil {
			if err := s.store.Close(); err != nil {
				errs = append(errs, err)
			}
		}
		s.closeErr = errors.Join(errs...)
	})
	return s.closeErr
}

type teeHandler struct {
	handlers []slog.Handler
}

func (t teeHandler) Enabled(ctx context.Context, level slog.Level) bool {
	for _, handler := range t.handlers {
		if handler.Enabled(ctx, level) {
			return true
		}
	}
	return false
}

//nolint:gocritic // slog.Handler interface requires slog.Record by value
func (t teeHandler) Handle(ctx context.Context, record slog.Record) error {
	var errs []error
	for _, handler := range t.handlers {
		if !handler.Enabled(ctx, record.Level) {
			continue
		}
		if err := handler.Handle(ctx, record); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (t teeHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := make([]slog.Handler, len(t.handlers))
	for i, handler := range t.handlers {
		next[i] = handler.WithAttrs(attrs)
	}
	return teeHandler{handlers: next}
}

func (t teeHandler) WithGroup(name string) slog.Handler {
	next := make([]slog.Handler, len(t.handlers))
	for i, handler := range t.handlers {
		next[i] = handler.WithGroup(name)
	}
	return teeHandler{handlers: next}
}
