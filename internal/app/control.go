package app

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/control"
	"github.com/tai-kun/motherbase/internal/gateway"
	"github.com/tai-kun/motherbase/internal/store"
)

const (
	defaultControlDataDir            = "./data"
	defaultControlListen             = ":8080"
	defaultControlNamespace          = "motherbase"
	defaultControlImage              = "motherbase:dev"
	defaultControlPort               = 8080
	defaultInClusterControlURL       = "https://motherbase-control"
	defaultInClusterIsolateRunnerURL = "http://motherbase-isolate-runner:8082"
	defaultLocalIsolateRunnerURL     = "http://127.0.0.1:8082"
	defaultInternalTLSListen         = ":8443"
	internalSecretFile               = "internal-secret"
	bootstrapTokenFile               = "bootstrap-token"
	secretSize                       = 32
	inClusterServiceAccountFile      = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	controlShutdownTimeout           = 15 * time.Second
)

// ControlOptions holds the resolved startup configuration for the control-plane role.
type ControlOptions struct {
	DataDir          string
	Listen           string
	ControlURL       string
	PublicURL        string
	WorkloadURL      string
	IsolateRunnerURL string
	Namespace        string
	Image            string
	Kubeconfig       string
	SecureCookies    bool
	InternalSecret   string
	BootstrapToken   string
	// InternalTLSListen, InternalTLSCert, and InternalTLSKey configure the
	// always-on internal-communication TLS listener. The listener starts only
	// when both cert and key are provided (installer-managed Secret volume);
	// local runs without them stay plaintext-only.
	InternalTLSListen string
	InternalTLSCert   string
	InternalTLSKey    string

	internalSecretFromFile bool
	bootstrapTokenFromFile bool
}

// ParseControlOptions resolves control-plane options from flags and environment
// variables. Flags take precedence over environment values, and missing secrets
// are generated and persisted under the data directory.
func ParseControlOptions(args []string, getenv func(string) string) (ControlOptions, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	var opts ControlOptions
	fs := flag.NewFlagSet("control", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if err := bindControlFlags(fs, &opts, getenv); err != nil {
		return ControlOptions{}, err
	}
	if err := fs.Parse(args); err != nil {
		return ControlOptions{}, err
	}
	if fs.NArg() > 0 {
		return ControlOptions{}, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	return finishControlOptions(&opts, getenv)
}

func bindControlFlags(fs *flag.FlagSet, opts *ControlOptions, getenv func(string) string) error {
	fs.StringVar(&opts.DataDir, "data-dir", envOr(getenv, "MOTHERBASE_DATA_DIR", defaultControlDataDir), "data directory (env MOTHERBASE_DATA_DIR)")
	fs.StringVar(&opts.Listen, "listen", envOr(getenv, "MOTHERBASE_LISTEN", defaultControlListen), "listen address (env MOTHERBASE_LISTEN)")
	fs.StringVar(&opts.ControlURL, "control-url", envOr(getenv, "MOTHERBASE_CONTROL_URL", ""), "internal control URL (env MOTHERBASE_CONTROL_URL)")
	fs.StringVar(&opts.PublicURL, "public-url", envOr(getenv, "MOTHERBASE_PUBLIC_URL", ""), "public base URL (env MOTHERBASE_PUBLIC_URL)")
	fs.StringVar(&opts.WorkloadURL, "workload-url", envOr(getenv, "MOTHERBASE_WORKLOAD_URL", ""), "public workload base URL for signed URLs (env MOTHERBASE_WORKLOAD_URL)")
	fs.StringVar(&opts.IsolateRunnerURL, "isolate-runner-url", envOr(getenv, "MOTHERBASE_ISOLATE_RUNNER_URL", ""), "isolate runner URL (env MOTHERBASE_ISOLATE_RUNNER_URL)")
	fs.StringVar(&opts.Namespace, "namespace", envOr(getenv, "MOTHERBASE_NAMESPACE", defaultControlNamespace), "Kubernetes namespace (env MOTHERBASE_NAMESPACE)")
	fs.StringVar(&opts.Image, "image", envOr(getenv, "MOTHERBASE_IMAGE", defaultControlImage), "workload container image (env MOTHERBASE_IMAGE)")
	fs.StringVar(&opts.Kubeconfig, "kubeconfig", envOr(getenv, "MOTHERBASE_KUBECONFIG", ""), "kubeconfig path (env MOTHERBASE_KUBECONFIG, fallback KUBECONFIG)")
	secureDefault, err := envBool(getenv, "MOTHERBASE_SECURE_COOKIES", false)
	if err != nil {
		return err
	}
	fs.BoolVar(&opts.SecureCookies, "secure-cookies", secureDefault, "mark cookies Secure (env MOTHERBASE_SECURE_COOKIES)")
	fs.StringVar(&opts.InternalTLSListen, "internal-tls-listen", envOr(getenv, "MOTHERBASE_INTERNAL_TLS_LISTEN", ""), "internal TLS listen address (env MOTHERBASE_INTERNAL_TLS_LISTEN, default :8443 when TLS is configured)")
	fs.StringVar(&opts.InternalTLSCert, "internal-tls-cert", envOr(getenv, "MOTHERBASE_INTERNAL_TLS_CERT", ""), "internal TLS certificate path (env MOTHERBASE_INTERNAL_TLS_CERT)")
	fs.StringVar(&opts.InternalTLSKey, "internal-tls-key", envOr(getenv, "MOTHERBASE_INTERNAL_TLS_KEY", ""), "internal TLS key path (env MOTHERBASE_INTERNAL_TLS_KEY)")
	return nil
}

func finishControlOptions(opts *ControlOptions, getenv func(string) string) (ControlOptions, error) {
	opts.DataDir = strings.TrimSpace(opts.DataDir)
	if opts.DataDir == "" {
		return ControlOptions{}, errors.New("data-dir is required")
	}
	opts.Listen = strings.TrimSpace(opts.Listen)
	if opts.Listen == "" {
		return ControlOptions{}, errors.New("listen address is required")
	}
	opts.Namespace = strings.TrimSpace(opts.Namespace)
	if opts.Namespace == "" {
		opts.Namespace = defaultControlNamespace
	}
	opts.Image = strings.TrimSpace(opts.Image)
	if opts.Image == "" {
		opts.Image = defaultControlImage
	}
	opts.Kubeconfig = strings.TrimSpace(opts.Kubeconfig)
	if opts.Kubeconfig == "" {
		opts.Kubeconfig = strings.TrimSpace(getenv("KUBECONFIG"))
	}

	inCluster := strings.TrimSpace(getenv("KUBERNETES_SERVICE_HOST")) != ""
	port := listenPort(opts.Listen)

	controlURL := strings.TrimSpace(opts.ControlURL)
	if controlURL == "" {
		if inCluster {
			controlURL = defaultInClusterControlURL
		} else {
			controlURL = fmt.Sprintf("http://127.0.0.1:%d", port)
		}
	}
	normalizedControlURL, err := validateHTTPURL(controlURL, "control-url")
	if err != nil {
		return ControlOptions{}, err
	}
	opts.ControlURL = normalizedControlURL

	publicURL := strings.TrimSpace(opts.PublicURL)
	if publicURL == "" {
		if inCluster {
			publicURL = opts.ControlURL
		} else {
			publicURL = fmt.Sprintf("http://localhost:%d", port)
		}
	}
	normalizedPublicURL, err := validateHTTPURL(publicURL, "public-url")
	if err != nil {
		return ControlOptions{}, err
	}
	opts.PublicURL = normalizedPublicURL

	workloadURL := strings.TrimSpace(opts.WorkloadURL)
	if workloadURL != "" {
		normalizedWorkloadURL, workloadErr := validateHTTPURL(workloadURL, "workload-url")
		if workloadErr != nil {
			return ControlOptions{}, workloadErr
		}
		parsedWorkloadURL, parseErr := url.Parse(normalizedWorkloadURL)
		if parseErr != nil || (parsedWorkloadURL.Path != "" && parsedWorkloadURL.Path != "/") || parsedWorkloadURL.RawQuery != "" || parsedWorkloadURL.Fragment != "" {
			return ControlOptions{}, errors.New("workload-url must not include a path, query, or fragment")
		}
		workloadURL = normalizedWorkloadURL
	}
	opts.WorkloadURL = workloadURL

	runnerURL := strings.TrimSpace(opts.IsolateRunnerURL)
	if runnerURL == "" {
		if inCluster {
			runnerURL = defaultInClusterIsolateRunnerURL
		} else {
			runnerURL = defaultLocalIsolateRunnerURL
		}
	}
	normalizedRunnerURL, err := validateHTTPURL(runnerURL, "isolate-runner-url")
	if err != nil {
		return ControlOptions{}, err
	}
	opts.IsolateRunnerURL = normalizedRunnerURL

	if strings.HasPrefix(strings.ToLower(opts.PublicURL), "https://") {
		opts.SecureCookies = true
	}

	opts.InternalSecret = strings.TrimSpace(getenv("MOTHERBASE_INTERNAL_SECRET"))
	opts.internalSecretFromFile = false
	if opts.InternalSecret == "" {
		value, secretErr := loadOrCreateSecretFile(opts.DataDir, internalSecretFile)
		if secretErr != nil {
			return ControlOptions{}, fmt.Errorf("load internal secret: %w", secretErr)
		}
		opts.InternalSecret = value
		opts.internalSecretFromFile = true
	}

	opts.BootstrapToken = strings.TrimSpace(getenv("MOTHERBASE_BOOTSTRAP_TOKEN"))
	opts.bootstrapTokenFromFile = false
	if opts.BootstrapToken == "" {
		value, secretErr := loadOrCreateSecretFile(opts.DataDir, bootstrapTokenFile)
		if secretErr != nil {
			return ControlOptions{}, fmt.Errorf("load bootstrap token: %w", secretErr)
		}
		opts.BootstrapToken = value
		opts.bootstrapTokenFromFile = true
	}

	opts.InternalTLSCert = strings.TrimSpace(opts.InternalTLSCert)
	opts.InternalTLSKey = strings.TrimSpace(opts.InternalTLSKey)
	if (opts.InternalTLSCert == "") != (opts.InternalTLSKey == "") {
		return ControlOptions{}, errors.New("internal TLS requires both certificate and key: set MOTHERBASE_INTERNAL_TLS_CERT and MOTHERBASE_INTERNAL_TLS_KEY")
	}
	if opts.InternalTLSCert != "" {
		opts.InternalTLSListen = strings.TrimSpace(opts.InternalTLSListen)
		if opts.InternalTLSListen == "" {
			opts.InternalTLSListen = defaultInternalTLSListen
		}
	}

	return *opts, nil
}

// RunControl constructs and serves the control plane until ctx is canceled.
//
//nolint:gocritic // Role runner accepts resolved options by value.
func RunControl(ctx context.Context, opts ControlOptions) error {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := ensureDataDir(opts.DataDir); err != nil {
		return fmt.Errorf("control: prepare data directory: %w", err)
	}
	if opts.internalSecretFromFile {
		logger.Warn("internal secret loaded from file", "path", filepath.Join(opts.DataDir, internalSecretFile))
	}
	if opts.bootstrapTokenFromFile {
		logger.Info("bootstrap token loaded from file", "path", filepath.Join(opts.DataDir, bootstrapTokenFile))
	}
	secureCookies := opts.SecureCookies ||
		strings.HasPrefix(strings.ToLower(opts.PublicURL), "https://") ||
		controlTLSConfigured(opts.DataDir)

	kubeClient, err := newKubeClient(opts.Kubeconfig, os.Getenv)
	if err != nil {
		return fmt.Errorf("control: %w", err)
	}
	if kubeClient == nil {
		logger.Info("kubernetes reconciler disabled", "reason", "no kubeconfig or in-cluster service account")
	}

	srv, err := control.New(control.Options{
		DataDir:          opts.DataDir,
		InternalSecret:   opts.InternalSecret,
		BootstrapToken:   opts.BootstrapToken,
		SecureCookies:    secureCookies,
		ControlPlaneURL:  opts.ControlURL,
		PublicBaseURL:    opts.PublicURL,
		WorkloadBaseURL:  opts.WorkloadURL,
		IsolateRunnerURL: opts.IsolateRunnerURL,
		Namespace:        opts.Namespace,
		Image:            opts.Image,
		KubeClient:       kubeClient,
		Logger:           logger,
	})
	if err != nil {
		return err
	}

	tlsConfig := srv.TLSConfig()
	tlsMode := tlsConfig.Mode
	if tlsMode == "" {
		tlsMode = "off"
	}
	logger.Info("control plane listening", "addr", opts.Listen, "control_url", opts.ControlURL, "public_url", opts.PublicURL, "tls_mode", tlsMode)

	var internalTLS *internalTLSServer
	if opts.InternalTLSCert != "" {
		internalTLS, err = startInternalTLSListener(&opts, srv.Handler(), logger)
		if err != nil {
			closeCtx, cancelClose := context.WithTimeout(context.Background(), controlShutdownTimeout)
			if closeErr := srv.Close(closeCtx); closeErr != nil {
				logger.Warn("close control plane", "error", closeErr)
			}
			cancelClose()
			return err
		}
	}

	serveErr := gateway.Serve(ctx, gateway.ServerOptions{
		Addr:          opts.Listen,
		Handler:       srv.Handler(),
		TLS:           tlsConfig,
		TLSConfigFunc: srv.TLSConfig,
		Logger:        logger,
	})

	closeCtx, cancel := context.WithTimeout(context.Background(), controlShutdownTimeout)
	defer cancel()
	if internalTLS != nil {
		if shutdownErr := internalTLS.shutdown(closeCtx); shutdownErr != nil {
			logger.Warn("close internal TLS listener", "error", shutdownErr)
			serveErr = errors.Join(serveErr, shutdownErr)
		}
	}
	if closeErr := srv.Close(closeCtx); closeErr != nil {
		logger.Warn("close control plane", "error", closeErr)
		if serveErr == nil {
			serveErr = closeErr
		}
	}
	return serveErr
}

// internalTLSServer runs the always-on internal-communication HTTPS listener
// that presents the installer-managed server certificate.
type internalTLSServer struct {
	server   *http.Server
	serveErr <-chan error
}

func startInternalTLSListener(opts *ControlOptions, handler http.Handler, logger *slog.Logger) (*internalTLSServer, error) {
	certificate, err := tls.LoadX509KeyPair(opts.InternalTLSCert, opts.InternalTLSKey)
	if err != nil {
		return nil, fmt.Errorf("control: load internal TLS key pair: %w", err)
	}
	listener, err := net.Listen("tcp", opts.InternalTLSListen)
	if err != nil {
		return nil, fmt.Errorf("control: internal TLS listen on %s: %w", opts.InternalTLSListen, err)
	}
	tlsConfig := &tls.Config{
		Certificates: []tls.Certificate{certificate},
		MinVersion:   tls.VersionTLS12,
	}
	server := &http.Server{
		Addr:              opts.InternalTLSListen,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       120 * time.Second,
		MaxHeaderBytes:    32 << 10,
		IdleTimeout:       120 * time.Second,
	}
	serveErrCh := make(chan error, 1)
	go func() {
		serveErrCh <- server.Serve(tls.NewListener(listener, tlsConfig))
	}()
	logger.Info("control internal TLS listener", "addr", opts.InternalTLSListen)
	return &internalTLSServer{server: server, serveErr: serveErrCh}, nil
}

func (t *internalTLSServer) shutdown(ctx context.Context) error {
	shutdownErr := t.server.Shutdown(ctx)
	if shutdownErr != nil {
		_ = t.server.Close()
	}
	return errors.Join(shutdownErr, ignoreServerClosed(<-t.serveErr))
}

func controlTLSConfigured(dataDir string) bool {
	st, err := store.Open(filepath.Join(dataDir, "control.db"))
	if err != nil {
		return false
	}
	defer func() {
		_ = st.Close()
	}()
	revision, err := st.CurrentConfig(context.Background())
	if err != nil {
		return false
	}
	spec, err := configspec.ParseStored([]byte(revision.YAML))
	if err != nil {
		return false
	}
	mode := strings.ToLower(strings.TrimSpace(spec.Gateway.TLS.Mode))
	return mode != "" && mode != "off"
}

func newKubeClient(kubeconfig string, getenv func(string) string) (kubernetes.Interface, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if path := strings.TrimSpace(kubeconfig); path != "" {
		config, err := clientcmd.BuildConfigFromFlags("", path)
		if err != nil {
			return nil, fmt.Errorf("load kubeconfig %s: %w", path, err)
		}
		client, err := kubernetes.NewForConfig(config)
		if err != nil {
			return nil, fmt.Errorf("create kubernetes client: %w", err)
		}
		return client, nil
	}
	if strings.TrimSpace(getenv("KUBERNETES_SERVICE_HOST")) == "" {
		return nil, nil //nolint:nilnil // Missing kubeconfig and in-cluster host disables the Kubernetes client.
	}
	if _, err := os.ReadFile(inClusterServiceAccountFile); err != nil { //nolint:gosec // Fixed Kubernetes service account path.
		return nil, nil //nolint:nilerr,nilnil // A missing service account token disables the in-cluster client.
	}
	config, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("load in-cluster kubernetes config: %w", err)
	}
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("create kubernetes client: %w", err)
	}
	return client, nil
}

type secretFileOps struct {
	syncFile func(*os.File) error
	link     func(string, string) error
	syncDir  func(string) error
}

func prodSecretFileOps() secretFileOps {
	return secretFileOps{
		syncFile: func(file *os.File) error { return file.Sync() },
		link:     os.Link,
		syncDir:  syncSecretDirectory,
	}
}

func syncSecretDirectory(path string) error {
	handle, err := os.Open(path) //nolint:gosec // path is the configured secret data directory
	if err != nil {
		return err
	}
	syncErr := handle.Sync()
	closeErr := handle.Close()
	if syncErr != nil && !errors.Is(syncErr, syscall.EINVAL) && !errors.Is(syncErr, syscall.ENOTSUP) {
		return syncErr
	}
	return closeErr
}

func cleanupSecretFileTemps(dataDir, name string) {
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return
	}
	prefix := "." + name + ".tmp-"
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) {
			_ = os.Remove(filepath.Join(dataDir, entry.Name()))
		}
	}
}

func loadOrCreateSecretFile(dataDir, name string) (string, error) {
	return loadOrCreateSecretFileWith(dataDir, name, prodSecretFileOps())
}

func loadOrCreateSecretFileWith(dataDir, name string, ops secretFileOps) (string, error) {
	if err := ensureDataDir(dataDir); err != nil {
		return "", err
	}
	cleanupSecretFileTemps(dataDir, name)
	path := filepath.Join(dataDir, name)
	if value, err := readSecretFile(path); err == nil {
		return value, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	encoded, err := randomToken()
	if err != nil {
		return "", err
	}
	temp, err := os.CreateTemp(dataDir, "."+name+".tmp-*")
	if err != nil {
		return "", fmt.Errorf("create secret temp file %s: %w", name, err)
	}
	tempName := temp.Name()
	closed := false
	defer func() {
		if !closed {
			_ = temp.Close()
		}
		_ = os.Remove(tempName)
	}()
	if err := temp.Chmod(0o600); err != nil {
		return "", fmt.Errorf("chmod secret temp file %s: %w", name, err)
	}
	if _, err := temp.WriteString(encoded); err != nil {
		return "", fmt.Errorf("write secret file %s: %w", name, err)
	}
	if err := ops.syncFile(temp); err != nil {
		return "", fmt.Errorf("sync secret file %s: %w", name, err)
	}
	if err := temp.Close(); err != nil {
		return "", fmt.Errorf("close secret file %s: %w", name, err)
	}
	closed = true
	if err := ops.link(tempName, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			value, readErr := readSecretFile(path)
			if readErr != nil {
				return "", readErr
			}
			return value, nil
		}
		return "", fmt.Errorf("commit secret file %s: %w", name, err)
	}
	_ = os.Remove(tempName)
	if err := ops.syncDir(dataDir); err != nil {
		return "", fmt.Errorf("sync secret directory: %w", err)
	}
	return encoded, nil
}

//nolint:gosec // Secret files use fixed names under the configured data directory.
func readSecretFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(data))
	if value == "" {
		return "", fmt.Errorf("secret file %s is empty", path)
	}
	if strings.ContainsAny(value, " \t\r\n") {
		return "", fmt.Errorf("secret file %s contains whitespace", path)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(decoded) != secretSize || len(value) != base64.RawURLEncoding.EncodedLen(secretSize) {
		return "", fmt.Errorf("secret file %s is invalid or truncated", path)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return "", fmt.Errorf("secure secret file %s: %w", path, err)
	}
	return value, nil
}

type dataDirOps struct {
	chmod      func(string, os.FileMode) error
	createTemp func(string) (*os.File, error)
}

func ensureDataDir(dir string) error {
	return ensureDataDirWith(dir, dataDirOps{
		chmod:      os.Chmod,
		createTemp: createProbeFile,
	})
}

func ensureDataDirWith(dir string, ops dataDirOps) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create data directory: %w", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("stat data directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("data directory %s is not a directory", dir)
	}
	if err := ops.chmod(dir, 0o700); err != nil { //nolint:gosec // Data directory needs owner access and execute bits.
		if !isPermissionOrReadOnlyError(err) {
			return fmt.Errorf("secure data directory %s: %w", dir, err)
		}
		if probeErr := probeDataDirWritable(dir, ops.createTemp); probeErr != nil {
			return fmt.Errorf("data directory %s is not writable: %w", dir, probeErr)
		}
	}
	return nil
}

func createProbeFile(dir string) (*os.File, error) {
	return os.CreateTemp(dir, ".motherbase-probe-*")
}

func probeDataDirWritable(dir string, createTemp func(string) (*os.File, error)) error {
	file, err := createTemp(dir)
	if err != nil {
		return fmt.Errorf("create probe file: %w", err)
	}
	path := file.Name()
	closeErr := file.Close()
	removeErr := os.Remove(path)
	if closeErr != nil {
		return fmt.Errorf("close probe file: %w", closeErr)
	}
	if removeErr != nil {
		return fmt.Errorf("remove probe file: %w", removeErr)
	}
	return nil
}

func isPermissionOrReadOnlyError(err error) bool {
	return errors.Is(err, os.ErrPermission) ||
		errors.Is(err, syscall.EPERM) ||
		errors.Is(err, syscall.EACCES) ||
		errors.Is(err, syscall.EROFS)
}

func randomToken() (string, error) {
	raw := make([]byte, secretSize)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate random secret: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func listenPort(listen string) int {
	_, portString, err := net.SplitHostPort(strings.TrimSpace(listen))
	if err != nil {
		return defaultControlPort
	}
	port, err := strconv.Atoi(portString)
	if err != nil || port <= 0 || port > 65535 {
		return defaultControlPort
	}
	return port
}

func validateHTTPURL(raw, field string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%s is required", field)
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "", fmt.Errorf("%s must not contain whitespace", field)
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || !parsed.IsAbs() || parsed.Host == "" {
		return "", fmt.Errorf("%s must be an absolute http(s) URL", field)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("%s must be an absolute http(s) URL", field)
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("%s must not include a query or fragment", field)
	}
	return strings.TrimRight(trimmed, "/"), nil
}

func envOr(getenv func(string) string, key, fallback string) string {
	if value := strings.TrimSpace(getenv(key)); value != "" {
		return value
	}
	return fallback
}

func envBool(getenv func(string) string, key string, fallback bool) (bool, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("invalid %s value %q: must be a boolean", key, raw)
	}
	return value, nil
}

func envDuration(getenv func(string) string, key string, fallback time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return fallback, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid %s value %q: %w", key, raw, err)
	}
	return value, nil
}

func envInt64(getenv func(string) string, key string, fallback int64) (int64, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid %s value %q: must be an integer", key, raw)
	}
	return value, nil
}
