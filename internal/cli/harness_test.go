package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"connectrpc.com/connect"

	"github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/gen/go/motherbase/v1/motherbasev1connect"
)

type fakeBackend struct {
	motherbasev1connect.UnimplementedConfigServiceHandler
	motherbasev1connect.UnimplementedWorkloadServiceHandler
	motherbasev1connect.UnimplementedArtifactServiceHandler
	motherbasev1connect.UnimplementedSecretServiceHandler
	motherbasev1connect.UnimplementedAuthServiceHandler

	mu           sync.Mutex
	methods      []string
	authHeaders  []string
	extraHeaders []http.Header

	diffReq   *motherbasev1.DiffConfigRequest
	diffResp  *motherbasev1.DiffConfigResponse
	diffErr   error
	pushReq   *motherbasev1.PushConfigRequest
	pushResp  *motherbasev1.PushConfigResponse
	pushErr   error
	getResp   *motherbasev1.GetConfigResponse
	getErr    error
	uploadReq []*motherbasev1.UploadArtifactRequest
	uploads   map[string]string
	uploadErr error

	listWorkloadsResp *motherbasev1.ListWorkloadsResponse
	listWorkloadsErr  error
	listArtifactsResp *motherbasev1.ListArtifactsResponse
	rollbackReq       *motherbasev1.RollbackWorkloadRequest
	rollbackResp      *motherbasev1.RollbackWorkloadResponse
	rollbackErr       error

	setSecretReq    *motherbasev1.SetSecretRequest
	setSecretResp   *motherbasev1.SetSecretResponse
	listSecretsResp *motherbasev1.ListSecretsResponse
	deleteSecretReq *motherbasev1.DeleteSecretRequest

	createTokenReq  *motherbasev1.CreateAPITokenRequest
	createTokenResp *motherbasev1.CreateAPITokenResponse
	listTokensResp  *motherbasev1.ListAPITokensResponse
	revokeTokenReq  *motherbasev1.RevokeAPITokenRequest

	setupAdminReq    *motherbasev1.SetupAdminRequest
	setupAdminResp   *motherbasev1.SetupAdminResponse
	setupAdminErr    error
	setupAdminCookie string
}

func (b *fakeBackend) record(method string) {
	b.methods = append(b.methods, method)
}

func (b *fakeBackend) recordedMethods() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.methods...)
}

func (b *fakeBackend) recordedAuthHeaders() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.authHeaders...)
}

func (b *fakeBackend) GetConfig(ctx context.Context, req *connect.Request[motherbasev1.GetConfigRequest]) (*connect.Response[motherbasev1.GetConfigResponse], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.record("GetConfig")
	if b.getErr != nil {
		return nil, b.getErr
	}
	resp := b.getResp
	if resp == nil {
		resp = &motherbasev1.GetConfigResponse{
			Config: &motherbasev1.ConfigRevision{Revision: 1, Yaml: "project:\n  name: demo\n  env: dev\n"},
		}
	}
	return connect.NewResponse(resp), nil
}

func (b *fakeBackend) PushConfig(ctx context.Context, req *connect.Request[motherbasev1.PushConfigRequest]) (*connect.Response[motherbasev1.PushConfigResponse], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.record("PushConfig")
	b.pushReq = req.Msg
	if b.pushErr != nil {
		return nil, b.pushErr
	}
	resp := b.pushResp
	if resp == nil {
		resp = &motherbasev1.PushConfigResponse{Config: &motherbasev1.ConfigRevision{Revision: 1}}
	}
	return connect.NewResponse(resp), nil
}

func (b *fakeBackend) DiffConfig(ctx context.Context, req *connect.Request[motherbasev1.DiffConfigRequest]) (*connect.Response[motherbasev1.DiffConfigResponse], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.record("DiffConfig")
	b.diffReq = req.Msg
	if b.diffErr != nil {
		return nil, b.diffErr
	}
	resp := b.diffResp
	if resp == nil {
		resp = &motherbasev1.DiffConfigResponse{Valid: true}
	}
	return connect.NewResponse(resp), nil
}

func (b *fakeBackend) ListWorkloads(ctx context.Context, req *connect.Request[motherbasev1.ListWorkloadsRequest]) (*connect.Response[motherbasev1.ListWorkloadsResponse], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.record("ListWorkloads")
	if b.listWorkloadsErr != nil {
		return nil, b.listWorkloadsErr
	}
	resp := b.listWorkloadsResp
	if resp == nil {
		resp = &motherbasev1.ListWorkloadsResponse{}
	}
	return connect.NewResponse(resp), nil
}

func (b *fakeBackend) RollbackWorkload(ctx context.Context, req *connect.Request[motherbasev1.RollbackWorkloadRequest]) (*connect.Response[motherbasev1.RollbackWorkloadResponse], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.record("RollbackWorkload")
	b.rollbackReq = req.Msg
	if b.rollbackErr != nil {
		return nil, b.rollbackErr
	}
	resp := b.rollbackResp
	if resp == nil {
		resp = &motherbasev1.RollbackWorkloadResponse{
			Workload: &motherbasev1.WorkloadStatus{
				Name:             req.Msg.GetName(),
				ActiveGeneration: req.Msg.GetGeneration(),
				Status:           "deployed",
			},
		}
	}
	return connect.NewResponse(resp), nil
}

func (b *fakeBackend) UploadArtifact(ctx context.Context, req *connect.Request[motherbasev1.UploadArtifactRequest]) (*connect.Response[motherbasev1.UploadArtifactResponse], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.record("UploadArtifact")
	b.uploadReq = append(b.uploadReq, req.Msg)
	if b.uploadErr != nil {
		return nil, b.uploadErr
	}
	digest := b.uploads[req.Msg.GetWorkload()]
	if digest == "" {
		sum := sha256.Sum256(req.Msg.GetContent())
		digest = "sha256:" + hex.EncodeToString(sum[:])
	}
	return connect.NewResponse(&motherbasev1.UploadArtifactResponse{
		Artifact: &motherbasev1.Artifact{
			Workload:  req.Msg.GetWorkload(),
			Digest:    digest,
			Filename:  req.Msg.GetFilename(),
			SizeBytes: int64(len(req.Msg.GetContent())),
		},
	}), nil
}

func (b *fakeBackend) ListArtifacts(ctx context.Context, req *connect.Request[motherbasev1.ListArtifactsRequest]) (*connect.Response[motherbasev1.ListArtifactsResponse], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.record("ListArtifacts")
	resp := b.listArtifactsResp
	if resp == nil {
		resp = &motherbasev1.ListArtifactsResponse{}
	}
	return connect.NewResponse(resp), nil
}

func (b *fakeBackend) ListSecrets(ctx context.Context, req *connect.Request[motherbasev1.ListSecretsRequest]) (*connect.Response[motherbasev1.ListSecretsResponse], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.record("ListSecrets")
	resp := b.listSecretsResp
	if resp == nil {
		resp = &motherbasev1.ListSecretsResponse{}
	}
	return connect.NewResponse(resp), nil
}

func (b *fakeBackend) SetSecret(ctx context.Context, req *connect.Request[motherbasev1.SetSecretRequest]) (*connect.Response[motherbasev1.SetSecretResponse], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.record("SetSecret")
	b.setSecretReq = req.Msg
	resp := b.setSecretResp
	if resp == nil {
		resp = &motherbasev1.SetSecretResponse{
			Secret: &motherbasev1.SecretMetadata{
				Name:            req.Msg.GetName(),
				Generation:      1,
				ActiveVersion:   1,
				PreviousVersion: 0,
			},
		}
	}
	return connect.NewResponse(resp), nil
}

func (b *fakeBackend) DeleteSecret(ctx context.Context, req *connect.Request[motherbasev1.DeleteSecretRequest]) (*connect.Response[motherbasev1.DeleteSecretResponse], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.record("DeleteSecret")
	b.deleteSecretReq = req.Msg
	return connect.NewResponse(&motherbasev1.DeleteSecretResponse{}), nil
}

func (b *fakeBackend) SetupAdmin(ctx context.Context, req *connect.Request[motherbasev1.SetupAdminRequest]) (*connect.Response[motherbasev1.SetupAdminResponse], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.record("SetupAdmin")
	b.setupAdminReq = req.Msg
	if b.setupAdminErr != nil {
		return nil, b.setupAdminErr
	}
	resp := b.setupAdminResp
	if resp == nil {
		resp = &motherbasev1.SetupAdminResponse{
			User: &motherbasev1.User{
				Id:       "admin-1",
				Username: req.Msg.GetUsername(),
				Role:     motherbasev1.Role_ROLE_ADMIN,
			},
		}
	}
	out := connect.NewResponse(resp)
	cookie := b.setupAdminCookie
	if cookie == "" {
		cookie = "mb_session=setup-session-token; Path=/; HttpOnly; SameSite=Lax"
	}
	out.Header().Add("Set-Cookie", cookie)
	return out, nil
}

func (b *fakeBackend) CreateAPIToken(ctx context.Context, req *connect.Request[motherbasev1.CreateAPITokenRequest]) (*connect.Response[motherbasev1.CreateAPITokenResponse], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.record("CreateAPIToken")
	b.createTokenReq = req.Msg
	resp := b.createTokenResp
	if resp == nil {
		resp = &motherbasev1.CreateAPITokenResponse{
			Token: &motherbasev1.APIToken{
				Id:     "tok-1",
				Name:   req.Msg.GetName(),
				Role:   req.Msg.GetRole(),
				Prefix: "mb_test",
			},
			Secret: "mb_secret_token_value",
		}
	}
	return connect.NewResponse(resp), nil
}

func (b *fakeBackend) ListAPITokens(ctx context.Context, req *connect.Request[motherbasev1.ListAPITokensRequest]) (*connect.Response[motherbasev1.ListAPITokensResponse], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.record("ListAPITokens")
	resp := b.listTokensResp
	if resp == nil {
		resp = &motherbasev1.ListAPITokensResponse{}
	}
	return connect.NewResponse(resp), nil
}

func (b *fakeBackend) RevokeAPIToken(ctx context.Context, req *connect.Request[motherbasev1.RevokeAPITokenRequest]) (*connect.Response[motherbasev1.RevokeAPITokenResponse], error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.record("RevokeAPIToken")
	b.revokeTokenReq = req.Msg
	return connect.NewResponse(&motherbasev1.RevokeAPITokenResponse{}), nil
}

func newTestServer(t *testing.T, backend *fakeBackend) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	configPath, configHandler := motherbasev1connect.NewConfigServiceHandler(backend)
	mux.Handle(configPath, configHandler)
	workloadPath, workloadHandler := motherbasev1connect.NewWorkloadServiceHandler(backend)
	mux.Handle(workloadPath, workloadHandler)
	artifactPath, artifactHandler := motherbasev1connect.NewArtifactServiceHandler(backend)
	mux.Handle(artifactPath, artifactHandler)
	secretPath, secretHandler := motherbasev1connect.NewSecretServiceHandler(backend)
	mux.Handle(secretPath, secretHandler)
	authPath, authHandler := motherbasev1connect.NewAuthServiceHandler(backend)
	mux.Handle(authPath, authHandler)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backend.mu.Lock()
		backend.authHeaders = append(backend.authHeaders, r.Header.Get("Authorization"))
		backend.extraHeaders = append(backend.extraHeaders, r.Header.Clone())
		backend.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func newBootstrapTestServer(t *testing.T, backend *fakeBackend) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	configPath, configHandler := motherbasev1connect.NewConfigServiceHandler(backend)
	mux.Handle(configPath, configHandler)
	workloadPath, workloadHandler := motherbasev1connect.NewWorkloadServiceHandler(backend)
	mux.Handle(workloadPath, workloadHandler)
	artifactPath, artifactHandler := motherbasev1connect.NewArtifactServiceHandler(backend)
	mux.Handle(artifactPath, artifactHandler)
	secretPath, secretHandler := motherbasev1connect.NewSecretServiceHandler(backend)
	mux.Handle(secretPath, secretHandler)
	authPath, authHandler := motherbasev1connect.NewAuthServiceHandler(backend)
	mux.Handle(authPath, authHandler)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backend.mu.Lock()
		backend.authHeaders = append(backend.authHeaders, r.Header.Get("Authorization"))
		backend.extraHeaders = append(backend.extraHeaders, r.Header.Clone())
		backend.mu.Unlock()
		if r.URL.Path == motherbasev1connect.AuthServiceSetupAdminProcedure {
			mux.ServeHTTP(w, r)
			return
		}
		if r.Header.Get("Authorization") == "Bearer test-token" {
			mux.ServeHTTP(w, r)
			return
		}
		if cookie, err := r.Cookie("mb_session"); err == nil && cookie.Value == "setup-session-token" {
			mux.ServeHTTP(w, r)
			return
		}
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func runCLI(t *testing.T, server *httptest.Server, stdin io.Reader, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	fullArgs := append([]string{"--api-url", server.URL, "--token", "test-token"}, args...)
	var out, errOut bytes.Buffer
	code = runWithOptions(context.Background(), fullArgs, &out, &errOut, options{stdin: stdin})
	return code, out.String(), errOut.String()
}

func runCLIWithOptions(t *testing.T, args []string, opts options) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = runWithOptions(context.Background(), args, &out, &errOut, opts)
	return code, out.String(), errOut.String()
}

func testConfigYAML() string {
	return `project:
  name: demo
  env: dev
workloads:
  api:
    runtime: js-isolate
    artifact: ./api.js
    visibility: public
  calc:
    runtime: wasm-isolate
    artifact: ./calc.wasm
    visibility: internal
`
}

func connectError(code connect.Code, message string) error {
	return connect.NewError(code, errors.New(message))
}
