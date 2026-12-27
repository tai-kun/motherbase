package control

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/tai-kun/motherbase/internal/auth"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/gateway"
	"github.com/tai-kun/motherbase/internal/mesh"
	"github.com/tai-kun/motherbase/internal/principal"
	"github.com/tai-kun/motherbase/internal/runtime/k8s"
	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

type humanAuthenticator struct {
	svc *auth.Service
}

func (a humanAuthenticator) AuthenticateRequest(ctx context.Context, r *http.Request) (principal.Principal, error) {
	if a.svc == nil {
		return principal.Anonymous(), nil
	}
	p, err := a.svc.AuthenticateRequest(ctx, r)
	if err != nil {
		return principal.Anonymous(), nil //nolint:nilerr // gateway treats authentication failures as anonymous
	}
	if !p.IsAuthenticated() {
		return principal.Anonymous(), nil
	}
	return p, nil
}

type capabilityAdapter struct {
	mgr *mesh.CapabilityManager
}

func (a capabilityAdapter) VerifyCapability(token string, now time.Time) (principal.Principal, error) {
	if a.mgr == nil {
		return principal.Principal{}, errors.New("capability manager is not configured")
	}
	return a.mgr.VerifyPrincipal(token, now)
}

const isolateRouteTimeoutMargin = 5 * time.Second

type routeProvider struct {
	srv *Server
}

type routeCandidate struct {
	workload     string
	triggerIndex int
	rank         int
	prefixLen    int
}

func betterRouteCandidate(candidate, current routeCandidate) bool {
	if candidate.rank != current.rank {
		return candidate.rank > current.rank
	}
	if candidate.prefixLen != current.prefixLen {
		return candidate.prefixLen > current.prefixLen
	}
	if candidate.workload != current.workload {
		return candidate.workload < current.workload
	}
	return candidate.triggerIndex < current.triggerIndex
}

func triggerMethodsMatch(methods []string, method string) bool {
	if len(methods) == 0 {
		return true
	}
	normalized := strings.ToUpper(method)
	for _, candidate := range methods {
		if candidate == normalized {
			return true
		}
	}
	return false
}

func matchHTTPTrigger(trigger *configspec.TriggerSpec, method, path string) (rank, prefixLen int, ok bool) {
	if trigger.Type != "http" || trigger.Route == "" {
		return 0, 0, false
	}
	if !triggerMethodsMatch(trigger.Methods, method) {
		return 0, 0, false
	}
	route := trigger.Route
	switch {
	case strings.HasSuffix(route, "/*"):
		prefix := strings.TrimSuffix(route, "/*")
		if path != prefix && !strings.HasPrefix(path, prefix+"/") {
			return 0, 0, false
		}
		if prefix == "" {
			return 1, 0, true
		}
		return 2, len(prefix), true
	case strings.HasSuffix(route, "*"):
		prefix := strings.TrimSuffix(route, "*")
		if !strings.HasPrefix(path, prefix) {
			return 0, 0, false
		}
		if prefix == "" {
			return 1, 0, true
		}
		return 2, len(prefix), true
	default:
		if path != route {
			return 0, 0, false
		}
		return 3, len(route), true
	}
}

func (p *routeProvider) workloadRoute(snap *snapshot, name string, workload *configspec.WorkloadSpec) (gateway.Route, bool) {
	if p == nil || p.srv == nil || snap == nil {
		return gateway.Route{}, false
	}
	route := gateway.Route{
		Workload:   name,
		Visibility: workload.Visibility,
	}
	if isIsolate(workload.Runtime) {
		active := snap.active[name]
		if active.Digest == "" {
			return gateway.Route{}, false
		}
		route.TargetURL = p.srv.opts.IsolateRunnerURL
		timeoutMs := workload.TimeoutMs
		if timeoutMs <= 0 {
			timeoutMs = configspec.DefaultTimeoutMs
		}
		route.Timeout = time.Duration(timeoutMs)*time.Millisecond + isolateRouteTimeoutMargin
		route.TargetHeaders = map[string]string{
			protocol.WorkloadHeader:       name,
			protocol.ArtifactDigestHeader: active.Digest,
			protocol.InternalSecretHeader: p.srv.opts.InternalSecret,
		}
		return route, true
	}
	if isPodOrOCI(workload.Runtime) {
		route.TargetURL = k8s.ServiceURL(name, p.srv.opts.Namespace)
		return route, true
	}
	return gateway.Route{}, false
}

func (p *routeProvider) MatchRoute(host, method, path string) (gateway.Route, bool) {
	if p == nil || p.srv == nil {
		return gateway.Route{}, false
	}
	if p.srv.isAdminHost(host) {
		return gateway.Route{}, false
	}
	snap := p.srv.currentState()
	if snap == nil {
		return gateway.Route{}, false
	}
	var (
		best    routeCandidate
		hasBest bool
	)
	for _, name := range sortedWorkloadNames(snap.spec.Workloads) {
		workload := snap.spec.Workloads[name]
		for i := range workload.Triggers {
			rank, prefixLen, ok := matchHTTPTrigger(&workload.Triggers[i], method, path)
			if !ok {
				continue
			}
			candidate := routeCandidate{
				workload:     name,
				triggerIndex: i,
				rank:         rank,
				prefixLen:    prefixLen,
			}
			if !hasBest || betterRouteCandidate(candidate, best) {
				best = candidate
				hasBest = true
			}
		}
	}
	if !hasBest {
		return gateway.Route{}, false
	}
	workload := snap.spec.Workloads[best.workload]
	return p.workloadRoute(snap, best.workload, &workload)
}

func (p *routeProvider) ResolveWorkload(workloadName string) (gateway.Route, bool) {
	if p == nil || p.srv == nil {
		return gateway.Route{}, false
	}
	snap := p.srv.currentState()
	if snap == nil {
		return gateway.Route{}, false
	}
	workload, exists := snap.spec.Workloads[workloadName]
	if !exists {
		return gateway.Route{}, false
	}
	return p.workloadRoute(snap, workloadName, &workload)
}
