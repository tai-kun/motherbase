package mesh

import (
	"encoding/csv"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/casbin/casbin/v2"
	"github.com/casbin/casbin/v2/model"
	stringadapter "github.com/casbin/casbin/v2/persist/string-adapter"

	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
)

const aclModel = `
[request_definition]
r = sub, resource, action

[policy_definition]
p = sub, resource, action

[policy_effect]
e = some(where (p.eft == allow))

[matchers]
m = r.sub == p.sub && (p.resource == "*" || r.resource == p.resource) && (p.action == "*" || r.action == p.action)
`

const (
	subjectRolePrefix     = "role:"
	subjectWorkloadPrefix = "workload:"
)

// Authorizer is a Casbin-backed principal.Authorizer compiled from the
// MotherBase spec. Updates are atomic and safe for concurrent use.
type Authorizer struct {
	snapshot atomic.Pointer[authorizerSnapshot]
	updateMu sync.Mutex
}

type authorizerSnapshot struct {
	acl       *casbin.Enforcer
	invoke    map[invokeTargetKey][]invokeRule
	workloads map[string]struct{}
}

type invokeTargetKey struct {
	caller string
	target string
}

type invokeRule struct {
	method  string
	pattern invokePattern
}

type invokeSegment struct {
	literal string
	param   bool
}

type invokePattern struct {
	prefix   []invokeSegment
	wildcard bool
}

func (p invokePattern) match(segments []string) bool {
	if len(segments) < len(p.prefix) {
		return false
	}
	for i, segment := range p.prefix {
		if segment.param {
			if segments[i] == "" {
				return false
			}
			continue
		}
		if segments[i] != segment.literal {
			return false
		}
	}
	if p.wildcard {
		return len(segments) > len(p.prefix)
	}
	return len(segments) == len(p.prefix)
}

var _ principal.Authorizer = (*Authorizer)(nil)

// NewAuthorizer compiles a spec into an immutable authorization snapshot.
// A nil spec produces a deny-all authorizer.
func NewAuthorizer(spec *configspec.Spec) (*Authorizer, error) {
	snapshot, err := compileSnapshot(spec)
	if err != nil {
		return nil, err
	}
	a := &Authorizer{}
	a.snapshot.Store(snapshot)
	return a, nil
}

// Update replaces the active authorization snapshot. A nil spec clears all
// permissions. On error the previous snapshot remains active.
func (a *Authorizer) Update(spec *configspec.Spec) error {
	if a == nil {
		return errors.New("mesh: nil authorizer")
	}
	snapshot, err := compileSnapshot(spec)
	if err != nil {
		return err
	}
	a.updateMu.Lock()
	a.snapshot.Store(snapshot)
	a.updateMu.Unlock()
	return nil
}

// Can reports whether p may perform action on resource.
func (a *Authorizer) Can(p principal.Principal, resource, action string) bool { //nolint:gocritic // principal.Authorizer contract takes Principal by value
	if a == nil || !p.IsAuthenticated() {
		return false
	}
	snapshot := a.snapshot.Load()
	if snapshot == nil || snapshot.acl == nil {
		return false
	}
	subject, ok := snapshotSubject(&p, snapshot.workloads)
	if !ok {
		return false
	}
	allowed, err := snapshot.acl.Enforce(subject, resource, action)
	return err == nil && allowed
}

// CanInvoke reports whether caller may invoke target with method and path.
func (a *Authorizer) CanInvoke(caller, target, method, path string) bool {
	if a == nil || caller == "" || target == "" || caller == target {
		return false
	}
	method = normalizeMethod(method)
	if !validMethod(method) {
		return false
	}
	canonical, ok := configspec.CanonicalInvokePath(path)
	if !ok {
		return false
	}
	snapshot := a.snapshot.Load()
	if snapshot == nil || snapshot.invoke == nil {
		return false
	}
	if _, ok := snapshot.workloads[caller]; !ok {
		return false
	}
	if _, ok := snapshot.workloads[target]; !ok {
		return false
	}
	rules := snapshot.invoke[invokeTargetKey{caller: caller, target: target}]
	if len(rules) == 0 {
		return false
	}
	segments := splitCanonicalPath(canonical)
	for i := range rules {
		if rules[i].method != "*" && rules[i].method != method {
			continue
		}
		if rules[i].pattern.match(segments) {
			return true
		}
	}
	return false
}

func splitCanonicalPath(path string) []string {
	if path == "/" {
		return nil
	}
	return strings.Split(path[1:], "/")
}

func snapshotSubject(p *principal.Principal, workloads map[string]struct{}) (string, bool) {
	if p.Kind == principal.KindCapability {
		if p.Workload == "" {
			return "", false
		}
		if _, ok := workloads[p.Workload]; !ok {
			return "", false
		}
		return subjectWorkloadPrefix + p.Workload, true
	}
	if !p.IsHuman() {
		return "", false
	}
	switch p.Role {
	case principal.RoleAdmin, principal.RoleOperator, principal.RoleViewer:
		return subjectRolePrefix + string(p.Role), true
	default:
		return "", false
	}
}

func compileSnapshot(spec *configspec.Spec) (*authorizerSnapshot, error) {
	if spec == nil {
		return &authorizerSnapshot{workloads: map[string]struct{}{}}, nil
	}
	workloadNames := sortedWorkloadNames(spec.Workloads)
	workloads := make(map[string]struct{}, len(workloadNames))
	for _, name := range workloadNames {
		workloads[name] = struct{}{}
	}

	aclPolicies := compileACLPolicies(spec, workloadNames, workloads)
	acl, err := newEnforcer(aclModel, aclPolicies)
	if err != nil {
		return nil, fmt.Errorf("mesh: compile acl policies: %w", err)
	}
	invokeRules := compileInvokeRules(spec, workloadNames, workloads)
	return &authorizerSnapshot{acl: acl, invoke: invokeRules, workloads: workloads}, nil
}

func compileACLPolicies(spec *configspec.Spec, workloadNames []string, workloads map[string]struct{}) []string {
	var rules []policyRule
	rules = append(rules,
		policyRule{"p", subjectRolePrefix + string(principal.RoleAdmin), "*", "*"},
		policyRule{"p", subjectRolePrefix + string(principal.RoleOperator), "*", principal.ActionRead},
		policyRule{"p", subjectRolePrefix + string(principal.RoleOperator), "config", principal.ActionWrite},
		policyRule{"p", subjectRolePrefix + string(principal.RoleViewer), "*", principal.ActionRead},
	)
	for _, workloadName := range sortedWorkloadNames(spec.Workloads) {
		if !validWorkloadName(workloadName) {
			continue
		}
		rules = append(rules,
			policyRule{"p", subjectRolePrefix + string(principal.RoleOperator), "workloads:" + workloadName, principal.ActionWrite},
			policyRule{"p", subjectRolePrefix + string(principal.RoleOperator), "artifacts:" + workloadName, principal.ActionWrite},
			policyRule{"p", subjectRolePrefix + string(principal.RoleOperator), principal.ResourceService(workloadName), principal.ActionInvoke},
		)
	}
	for _, name := range sortedMapKeys(spec.Databases) {
		if !validPolicyValue(name) {
			continue
		}
		rules = append(rules, policyRule{"p", subjectRolePrefix + string(principal.RoleOperator), principal.ResourceSQLite(name), principal.ActionWrite})
	}
	for _, name := range sortedMapKeys(spec.KeyValues) {
		if !validPolicyValue(name) {
			continue
		}
		rules = append(rules, policyRule{"p", subjectRolePrefix + string(principal.RoleOperator), principal.ResourceKV(name), principal.ActionWrite})
	}
	for _, name := range sortedMapKeys(spec.Buckets) {
		if !validPolicyValue(name) {
			continue
		}
		rules = append(rules, policyRule{"p", subjectRolePrefix + string(principal.RoleOperator), principal.ResourceS3(name), principal.ActionWrite})
	}
	for _, workloadName := range workloadNames {
		if !validWorkloadName(workloadName) {
			continue
		}
		workload := spec.Workloads[workloadName]
		subject := subjectWorkloadPrefix + workloadName
		for _, key := range sortedBindingKeys(workload.Bindings) {
			binding := workload.Bindings[key]
			if binding.Resource != "" && binding.Service != "" {
				continue
			}
			if binding.Resource != "" {
				kind, name, ok := strings.Cut(binding.Resource, ".")
				if !ok || kind == "" || name == "" || !validPolicyValue(name) {
					continue
				}
				resource := principal.BindingResourceToAuthorization(kind, name)
				if resource == "" {
					continue
				}
				switch binding.Access {
				case "r":
					rules = append(rules, policyRule{"p", subject, resource, principal.ActionRead})
				case "rw":
					rules = append(rules,
						policyRule{"p", subject, resource, principal.ActionRead},
						policyRule{"p", subject, resource, principal.ActionWrite},
					)
				}
				continue
			}
			if binding.Service != "" && binding.Access == principal.ActionInvoke {
				if binding.Service == workloadName || !validWorkloadName(binding.Service) || !validPolicyValue(binding.Service) {
					continue
				}
				if _, ok := workloads[binding.Service]; !ok {
					continue
				}
				rules = append(rules, policyRule{"p", subject, principal.ResourceService(binding.Service), principal.ActionInvoke})
			}
		}
	}
	return encodePolicyRules(rules)
}

func compileInvokeRules(spec *configspec.Spec, workloadNames []string, workloads map[string]struct{}) map[invokeTargetKey][]invokeRule {
	rules := make(map[invokeTargetKey][]invokeRule)
	for _, targetName := range workloadNames {
		if !validWorkloadName(targetName) {
			continue
		}
		target := spec.Workloads[targetName]
		for i := range target.AllowRequestsFrom {
			source := target.AllowRequestsFrom[i]
			caller := source.App
			if caller == "" || caller == targetName || !validWorkloadName(caller) {
				continue
			}
			if _, ok := workloads[caller]; !ok {
				continue
			}
			if !hasInvokeBinding(spec.Workloads[caller].Bindings, targetName) {
				continue
			}
			methods := normalizeMethods(source.Methods)
			if len(methods) == 0 {
				continue
			}
			for _, path := range source.Paths {
				pattern, ok := compileInvokePattern(path)
				if !ok {
					continue
				}
				key := invokeTargetKey{caller: caller, target: targetName}
				for _, method := range methods {
					rules[key] = append(rules[key], invokeRule{method: method, pattern: pattern})
				}
			}
		}
	}
	return rules
}

func compileInvokePattern(pattern string) (invokePattern, bool) {
	if !configspec.ValidInvokePattern(pattern) || !validPolicyValue(pattern) {
		return invokePattern{}, false
	}
	if pattern == "/" {
		return invokePattern{}, true
	}
	rawSegments := strings.Split(pattern[1:], "/")
	compiled := invokePattern{}
	for _, segment := range rawSegments {
		if segment == "*" {
			compiled.wildcard = true
			return compiled, true
		}
		if strings.HasPrefix(segment, ":") {
			compiled.prefix = append(compiled.prefix, invokeSegment{param: true})
			continue
		}
		compiled.prefix = append(compiled.prefix, invokeSegment{literal: segment})
	}
	return compiled, true
}

func hasInvokeBinding(bindings map[string]configspec.BindingSpec, target string) bool {
	for _, key := range sortedBindingKeys(bindings) {
		binding := bindings[key]
		if binding.Resource != "" {
			continue
		}
		if binding.Service == target && binding.Access == principal.ActionInvoke {
			return true
		}
	}
	return false
}

func normalizeMethods(methods []string) []string {
	if len(methods) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(methods))
	out := make([]string, 0, len(methods))
	for _, method := range methods {
		normalized := normalizeMethod(method)
		if !validMethod(normalized) {
			continue
		}
		if _, ok := seen[normalized]; ok {
			continue
		}
		seen[normalized] = struct{}{}
		out = append(out, normalized)
	}
	sort.Strings(out)
	return out
}

func normalizeMethod(method string) string {
	return strings.ToUpper(strings.TrimSpace(method))
}

func validMethod(method string) bool {
	return configspec.ValidInvokeMethod(method)
}

func validWorkloadName(name string) bool {
	if name == "" || len(name) > 63 {
		return false
	}
	if name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' {
			continue
		}
		return false
	}
	return true
}

func validPolicyValue(value string) bool {
	return value != "" && !strings.ContainsAny(value, "\r\n\x00")
}

type policyRule []string

func encodePolicyRules(rules []policyRule) []string {
	if len(rules) == 0 {
		return nil
	}
	lines := make([]string, 0, len(rules))
	seen := make(map[string]struct{}, len(rules))
	for _, rule := range rules {
		var buf strings.Builder
		writer := csv.NewWriter(&buf)
		if err := writer.Write(rule); err != nil {
			continue
		}
		writer.Flush()
		if err := writer.Error(); err != nil {
			continue
		}
		line := strings.TrimSuffix(buf.String(), "\n")
		if _, ok := seen[line]; ok {
			continue
		}
		seen[line] = struct{}{}
		lines = append(lines, line)
	}
	sort.Strings(lines)
	return lines
}

func newEnforcer(modelText string, policyLines []string) (*casbin.Enforcer, error) {
	m, err := model.NewModelFromString(modelText)
	if err != nil {
		return nil, fmt.Errorf("parse model: %w", err)
	}
	var enforcer *casbin.Enforcer
	if len(policyLines) == 0 {
		enforcer, err = casbin.NewEnforcer(m)
	} else {
		enforcer, err = casbin.NewEnforcer(m, stringadapter.NewAdapter(strings.Join(policyLines, "\n")))
	}
	if err != nil {
		return nil, fmt.Errorf("create enforcer: %w", err)
	}
	enforcer.EnableLog(false)
	enforcer.EnableAutoSave(false)
	return enforcer, nil
}

func sortedWorkloadNames(workloads map[string]configspec.WorkloadSpec) []string {
	names := make([]string, 0, len(workloads))
	for name := range workloads {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func sortedMapKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func sortedBindingKeys(bindings map[string]configspec.BindingSpec) []string {
	keys := make([]string, 0, len(bindings))
	for key := range bindings {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
