package cli

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"connectrpc.com/connect"

	"github.com/tai-kun/motherbase/gen/go/motherbase/v1/motherbasev1connect"
)

type apiClients struct {
	config   motherbasev1connect.ConfigServiceClient
	workload motherbasev1connect.WorkloadServiceClient
	artifact motherbasev1connect.ArtifactServiceClient
	secret   motherbasev1connect.SecretServiceClient
	auth     motherbasev1connect.AuthServiceClient
}

func newAuthClient(baseURL string, httpClient *http.Client, options ...connect.ClientOption) (motherbasev1connect.AuthServiceClient, string, error) {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		return nil, "", errEmptyAPIURL
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 2 * time.Minute}
	}
	baseURL = strings.TrimRight(baseURL, "/")
	return motherbasev1connect.NewAuthServiceClient(httpClient, baseURL, options...), baseURL, nil
}

func cookieHeaderInterceptor(cookieHeader, origin string) connect.UnaryInterceptorFunc {
	return func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, request connect.AnyRequest) (connect.AnyResponse, error) {
			if cookieHeader != "" && request.Header().Get("Cookie") == "" {
				request.Header().Set("Cookie", cookieHeader)
			}
			if origin != "" && request.Header().Get("Origin") == "" {
				request.Header().Set("Origin", origin)
			}
			return next(ctx, request)
		}
	}
}

func originForURL(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host
}

func newAPIClients(baseURL, token string, httpClient *http.Client) (*apiClients, error) {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		return nil, errEmptyAPIURL
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, errEmptyToken
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 2 * time.Minute}
	}
	baseURL = strings.TrimRight(baseURL, "/")
	options := []connect.ClientOption{
		connect.WithInterceptors(bearerInterceptor(token)),
	}
	return &apiClients{
		config:   motherbasev1connect.NewConfigServiceClient(httpClient, baseURL, options...),
		workload: motherbasev1connect.NewWorkloadServiceClient(httpClient, baseURL, options...),
		artifact: motherbasev1connect.NewArtifactServiceClient(httpClient, baseURL, options...),
		secret:   motherbasev1connect.NewSecretServiceClient(httpClient, baseURL, options...),
		auth:     motherbasev1connect.NewAuthServiceClient(httpClient, baseURL, options...),
	}, nil
}

func bearerInterceptor(token string) connect.UnaryInterceptorFunc {
	return func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, request connect.AnyRequest) (connect.AnyResponse, error) {
			if token != "" {
				request.Header().Set("Authorization", "Bearer "+token)
			}
			return next(ctx, request)
		}
	}
}
