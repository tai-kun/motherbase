package acceptance_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"k8s.io/client-go/kubernetes/fake"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/gen/go/motherbase/v1/motherbasev1connect"
	"github.com/tai-kun/motherbase/internal/control"
)

const (
	defaultInternalSecret = "acceptance-internal-secret-0123456789abcdef" //gitleaks:allow test-only fake secret
	defaultBootstrapToken = "mbadmin_acceptance-bootstrap-token-0123456789"
	defaultNamespace      = "motherbase"
)

var cliBinary string

func TestMain(m *testing.M) {
	binary, cleanup, err := buildCLI()
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "build mb CLI: %v\n", err)
		os.Exit(1)
	}
	cliBinary = binary
	code := m.Run()
	cleanup()
	os.Exit(code)
}

func buildCLI() (binary string, cleanup func(), err error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", nil, errors.New("resolve test source path")
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(file)))
	goBin, err := exec.LookPath("go")
	if err != nil {
		return "", nil, fmt.Errorf("locate go binary: %w", err)
	}
	tempBase := "/tmp/opencode"
	if info, statErr := os.Stat(tempBase); statErr != nil || !info.IsDir() {
		tempBase = os.TempDir()
	}
	dir, err := os.MkdirTemp(tempBase, "mb-acceptance-cli-*")
	if err != nil {
		return "", nil, err
	}
	outputPath := filepath.Join(dir, "mb")
	cmd := exec.Command(goBin, "build", "-o", outputPath, "./cmd/mb")
	cmd.Dir = root
	cmd.Env = os.Environ()
	if output, buildErr := cmd.CombinedOutput(); buildErr != nil {
		_ = os.RemoveAll(dir)
		return "", nil, fmt.Errorf("%w: %s", buildErr, output)
	}
	return outputPath, func() { _ = os.RemoveAll(dir) }, nil
}

type envConfig struct {
	DataDir        string
	InternalSecret string
	BootstrapToken string
}

type testEnv struct {
	t              *testing.T
	srv            *control.Server
	baseURL        string
	adminBaseURL   string
	internalSecret string
	bootstrapToken string
	httpServer     *http.Server
	serveDone      chan error
	shutdownOnce   sync.Once

	adminToken string
	admin      *apiClients
	cookies    *apiClients
	cookieJar  http.CookieJar
}

func startEnv(t *testing.T, cfg *envConfig) *testEnv {
	t.Helper()
	if cfg.DataDir == "" {
		cfg.DataDir = t.TempDir()
	}
	if cfg.InternalSecret == "" {
		cfg.InternalSecret = defaultInternalSecret
	}
	if cfg.BootstrapToken == "" {
		cfg.BootstrapToken = defaultBootstrapToken
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen() error = %v", err)
	}
	baseURL := "http://" + listener.Addr().String()
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		_ = listener.Close()
		t.Fatalf("net.SplitHostPort() error = %v", err)
	}
	adminBaseURL := "http://localhost:" + port
	// Pin the admin-host resolution (contract path 2: MOTHERBASE_PUBLIC_URL) to
	// localhost so management-plane clients (Host: localhost) reach the API.
	t.Setenv("MOTHERBASE_PUBLIC_URL", adminBaseURL)
	opts := control.Options{
		DataDir:         cfg.DataDir,
		InternalSecret:  cfg.InternalSecret,
		BootstrapToken:  cfg.BootstrapToken,
		ControlPlaneURL: baseURL,
		PublicBaseURL:   baseURL,
		KubeClient:      fake.NewSimpleClientset(),
		Namespace:       defaultNamespace,
		Logger:          slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError})),
	}
	srv, err := control.New(opts)
	if err != nil {
		_ = listener.Close()
		t.Fatalf("control.New() error = %v", err)
	}
	httpServer := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- httpServer.Serve(listener)
	}()
	env := &testEnv{
		t:              t,
		srv:            srv,
		baseURL:        baseURL,
		adminBaseURL:   adminBaseURL,
		internalSecret: cfg.InternalSecret,
		bootstrapToken: cfg.BootstrapToken,
		httpServer:     httpServer,
		serveDone:      serveDone,
	}
	t.Cleanup(env.shutdown)
	return env
}

func (e *testEnv) shutdown() {
	e.shutdownOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = e.httpServer.Shutdown(ctx)
		_ = e.httpServer.Close()
		select {
		case <-e.serveDone:
		case <-time.After(time.Second):
		}
		if err := e.srv.Close(ctx); err != nil {
			e.t.Errorf("control.Close() error = %v", err)
		}
	})
}

// acceptanceAdminHost is the default admin host (contract: admin_host unset
// resolves to localhost) used by management-plane test clients.
const acceptanceAdminHost = "localhost"

type adminHostTransport struct {
	base http.RoundTripper
}

func (t adminHostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Host = acceptanceAdminHost
	if clone.Header.Get("Origin") == "" {
		clone.Header.Set("Origin", "http://"+acceptanceAdminHost)
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

type bearerTransport struct {
	base  http.RoundTripper
	token string
}

func (b bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+b.token)
	base := b.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

type apiClients struct {
	auth   motherbasev1connect.AuthServiceClient
	config motherbasev1connect.ConfigServiceClient
}

func newAPIClients(baseURL, token string, httpClient *http.Client) *apiClients {
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout:   20 * time.Second,
			Transport: &http.Transport{DisableKeepAlives: true},
		}
	}
	httpClient = &http.Client{
		Timeout:   httpClient.Timeout,
		Jar:       httpClient.Jar,
		Transport: adminHostTransport{base: httpClient.Transport},
	}
	if token != "" {
		httpClient = &http.Client{
			Timeout:   httpClient.Timeout,
			Transport: bearerTransport{base: httpClient.Transport, token: token},
		}
	}
	return &apiClients{
		auth:   motherbasev1connect.NewAuthServiceClient(httpClient, baseURL),
		config: motherbasev1connect.NewConfigServiceClient(httpClient, baseURL),
	}
}

func (e *testEnv) clients(token string) *apiClients {
	return newAPIClients(e.baseURL, token, nil)
}

func (e *testEnv) setupAdmin() *apiClients {
	e.t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		e.t.Fatalf("cookiejar.New() error = %v", err)
	}
	e.cookieJar = jar
	cookieHTTP := &http.Client{
		Jar:     jar,
		Timeout: 20 * time.Second,
		Transport: adminHostTransport{
			base: &http.Transport{DisableKeepAlives: true},
		},
	}
	e.cookies = newAPIClients(e.baseURL, "", cookieHTTP)
	setupResp, err := e.cookies.auth.SetupAdmin(context.Background(), connect.NewRequest(&motherbasev1.SetupAdminRequest{
		BootstrapToken: e.bootstrapToken,
		Username:       "admin",
		Password:       "admin-password-123",
	}))
	if err != nil {
		e.t.Fatalf("SetupAdmin() error = %v", err)
	}
	if setupResp.Msg.GetUser().GetRole() != motherbasev1.Role_ROLE_ADMIN {
		e.t.Fatalf("SetupAdmin() role = %v, want admin", setupResp.Msg.GetUser().GetRole())
	}
	tokenResp, err := e.cookies.auth.CreateAPIToken(context.Background(), connect.NewRequest(&motherbasev1.CreateAPITokenRequest{
		Name: "acceptance-admin",
		Role: motherbasev1.Role_ROLE_ADMIN,
	}))
	if err != nil {
		e.t.Fatalf("CreateAPIToken() error = %v", err)
	}
	e.adminToken = tokenResp.Msg.GetSecret()
	if e.adminToken == "" {
		e.t.Fatal("CreateAPIToken() returned empty secret")
	}
	e.admin = e.clients(e.adminToken)
	return e.admin
}

func getConfig(t *testing.T, clients *apiClients) *motherbasev1.ConfigRevision {
	t.Helper()
	resp, err := clients.config.GetConfig(context.Background(), connect.NewRequest(&motherbasev1.GetConfigRequest{}))
	if err != nil {
		t.Fatalf("GetConfig() error = %v", err)
	}
	return resp.Msg.GetConfig()
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll(%s) error = %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile(%s) error = %v", path, err)
	}
}

func runCLI(t *testing.T, dir string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cliBinary, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	var env []string
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "MOTHERBASE_URL=") || strings.HasPrefix(entry, "MOTHERBASE_TOKEN=") {
			continue
		}
		env = append(env, entry)
	}
	cmd.Env = env
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	err := cmd.Run()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), out.String(), errOut.String()
		}
		t.Fatalf("run CLI %v error = %v (stderr=%s)", args, err, errOut.String())
	}
	return 0, out.String(), errOut.String()
}
