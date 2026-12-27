package gateway

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
)

type proxyOptions struct {
	internal bool
	caller   string
}

var gatewayResponseHeaders = []string{
	"X-Content-Type-Options",
	"X-Frame-Options",
	"Referrer-Policy",
	"Permissions-Policy",
	"Content-Security-Policy",
	"Strict-Transport-Security",
	"Access-Control-Allow-Origin",
	"Access-Control-Allow-Credentials",
	"Access-Control-Allow-Methods",
	"Access-Control-Allow-Headers",
	"Access-Control-Max-Age",
	"Access-Control-Expose-Headers",
}

func (g *Gateway) proxy(w http.ResponseWriter, r *http.Request, route Route, opts proxyOptions) {
	clearWriteDeadline(w)
	w.Header().Del("Content-Security-Policy")
	target, err := parseTargetURL(route.TargetURL)
	if err != nil {
		g.logger.Debug("invalid route target", "workload", route.Workload, "error", err)
		writeJSONError(w, http.StatusBadGateway, "bad gateway")
		return
	}

	proxyReq := r
	if route.Timeout > 0 {
		ctx, cancel := context.WithTimeout(r.Context(), route.Timeout)
		defer cancel()
		proxyReq = r.WithContext(ctx)
	}

	gatewayHeaders := make(http.Header, len(w.Header()))
	for key, values := range w.Header() {
		gatewayHeaders[key] = append([]string(nil), values...)
	}
	reverseProxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			stripClientProxyHeaders(pr.Out.Header)
			pr.SetURL(target)
			restoreRawQuery(pr, target)
			for key, value := range route.TargetHeaders {
				pr.Out.Header.Set(key, value)
			}
			if opts.internal {
				pr.Out.Header.Set(internalCallerHeader, opts.caller)
			}
			pr.SetXForwarded()
		},
		FlushInterval: -1,
		ModifyResponse: func(res *http.Response) error {
			if err := stripGatewayResponseHeaders(res); err != nil {
				return err
			}
			reapplyGatewayHeaders(w.Header(), gatewayHeaders)
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, proxyErr error) {
			reapplyGatewayHeaders(rw.Header(), gatewayHeaders)
			g.handleProxyError(rw, req, proxyErr)
		},
		ErrorLog: log.New(debugLogWriter{logger: g.logger}, "", 0),
	}
	reverseProxy.ServeHTTP(w, proxyReq)
}

func reapplyGatewayHeaders(dst, saved http.Header) {
	for key, values := range saved {
		dst.Del(key)
		for _, value := range values {
			dst.Add(key, value)
		}
	}
}

func parseTargetURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, errors.New("target URL scheme must be http or https")
	}
	if parsed.Host == "" {
		return nil, errors.New("target URL host is required")
	}
	return parsed, nil
}

func stripClientProxyHeaders(header http.Header) {
	header.Del("Authorization")
	header.Del("Cookie")
	for key := range header {
		if strings.HasPrefix(strings.ToLower(key), "x-motherbase-") {
			delete(header, key)
		}
	}
}

func restoreRawQuery(pr *httputil.ProxyRequest, target *url.URL) {
	inbound := pr.In.URL.RawQuery
	switch {
	case target.RawQuery == "":
		pr.Out.URL.RawQuery = inbound
	case inbound == "":
		pr.Out.URL.RawQuery = target.RawQuery
	default:
		pr.Out.URL.RawQuery = target.RawQuery + "&" + inbound
	}
}

func stripGatewayResponseHeaders(res *http.Response) error {
	for _, key := range gatewayResponseHeaders {
		res.Header.Del(key)
	}
	res.Header.Del("Set-Cookie")
	res.Header.Del("Set-Cookie2")
	return nil
}

func (g *Gateway) handleProxyError(w http.ResponseWriter, r *http.Request, err error) {
	status := http.StatusBadGateway
	message := "bad gateway"
	switch {
	case isBodyTooLargeError(err):
		status = http.StatusRequestEntityTooLarge
		message = "request body too large"
	case isProxyTimeoutError(r, err):
		status = http.StatusGatewayTimeout
		message = "gateway timeout"
	}
	g.logger.Debug("proxy request failed",
		"method", r.Method,
		"path", r.URL.Path,
		"status", status,
		"error", err,
	)
	writeJSONError(w, status, message)
}

func isBodyTooLargeError(err error) bool {
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		return true
	}
	return strings.Contains(err.Error(), "request body too large")
}

func isProxyTimeoutError(r *http.Request, err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if r != nil && errors.Is(r.Context().Err(), context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

type debugLogWriter struct {
	logger *slog.Logger
}

func (w debugLogWriter) Write(p []byte) (int, error) {
	w.logger.Debug(strings.TrimSpace(string(p)))
	return len(p), nil
}
