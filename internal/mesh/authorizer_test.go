package mesh

import (
	"sync"
	"testing"

	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
)

func authorizerTestSpec() *configspec.Spec {
	return &configspec.Spec{
		Project:   configspec.ProjectSpec{Name: "test", Env: "prod"},
		Databases: map[string]configspec.DatabaseSpec{"main": {Type: "sqlite"}},
		KeyValues: map[string]configspec.KeyValueSpec{"cache": {}},
		Buckets:   map[string]configspec.BucketSpec{"assets": {}},
		CRDTs:     map[string]configspec.CRDTSpec{"notes": {}},
		Topics:    map[string]configspec.TopicSpec{"notes.updated": {}},
		Workloads: map[string]configspec.WorkloadSpec{
			"api": {
				Runtime:  "js-isolate",
				Artifact: "./api.js",
				Bindings: map[string]configspec.BindingSpec{
					"DB":     {Resource: "databases.main", Access: "rw"},
					"CACHE":  {Resource: "kv.cache", Access: "r"},
					"NOTES":  {Resource: "crdts.notes", Access: "r"},
					"FILES":  {Resource: "buckets.assets", Access: "rw"},
					"TOPIC":  {Resource: "topics.notes.updated", Access: "r"},
					"WORKER": {Service: "worker", Access: "invoke"},
				},
			},
			"worker": {
				Runtime:  "go-pod",
				Artifact: "./worker",
				AllowRequestsFrom: []configspec.RequestSourceSpec{
					{App: "api", Methods: []string{"POST"}, Paths: []string{"/encode/*"}},
				},
			},
		},
	}
}

func TestAuthorizerCapabilityBindings(t *testing.T) {
	// Arrange
	authz, err := NewAuthorizer(authorizerTestSpec())
	if err != nil {
		t.Fatalf("NewAuthorizer() error = %v", err)
	}
	api := principal.Principal{Kind: principal.KindCapability, Workload: "api", Role: principal.RoleAdmin}

	tests := []struct {
		name     string
		resource string
		action   string
		want     bool
	}{
		{name: "sqlite read", resource: "sqlite:main", action: principal.ActionRead, want: true},
		{name: "sqlite write", resource: "sqlite:main", action: principal.ActionWrite, want: true},
		{name: "sqlite invoke", resource: "sqlite:main", action: principal.ActionInvoke, want: false},
		{name: "kv read", resource: "kv:cache", action: principal.ActionRead, want: true},
		{name: "kv write denied", resource: "kv:cache", action: principal.ActionWrite, want: false},
		{name: "crdt read", resource: "crdt:notes", action: principal.ActionRead, want: true},
		{name: "crdt write denied", resource: "crdt:notes", action: principal.ActionWrite, want: false},
		{name: "s3 read", resource: "s3:assets", action: principal.ActionRead, want: true},
		{name: "s3 write", resource: "s3:assets", action: principal.ActionWrite, want: true},
		{name: "topic read", resource: "topic:notes.updated", action: principal.ActionRead, want: true},
		{name: "topic write denied", resource: "topic:notes.updated", action: principal.ActionWrite, want: false},
		{name: "service invoke", resource: "service:worker", action: principal.ActionInvoke, want: true},
		{name: "service read denied", resource: "service:worker", action: principal.ActionRead, want: false},
		{name: "unknown resource", resource: "sqlite:other", action: principal.ActionRead, want: false},
		{name: "unknown action", resource: "sqlite:main", action: "delete", want: false},
		{name: "logs all denied", resource: "logs:all", action: principal.ActionRead, want: false},
		{name: "empty resource", resource: "", action: principal.ActionRead, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := authz.Can(api, tt.resource, tt.action); got != tt.want {
				t.Fatalf("Can(%q, %q) = %v, want %v", tt.resource, tt.action, got, tt.want)
			}
		})
	}
}

func TestAuthorizerHumanRoleMatrix(t *testing.T) {
	// Arrange
	authz, err := NewAuthorizer(authorizerTestSpec())
	if err != nil {
		t.Fatalf("NewAuthorizer() error = %v", err)
	}
	actions := []string{principal.ActionRead, principal.ActionWrite, principal.ActionInvoke, "delete"}
	resources := []string{
		"config", "secrets:all", "host:all", "auth:oidc", "gateway:tls",
		"workloads:api", "artifacts:api", "sqlite:main", "kv:cache", "s3:assets",
		"service:api", "crdt:notes", "topic:notes.updated", "logs:all",
		"workloads:missing", "sqlite:missing", "custom:resource",
	}
	operatorWrite := map[string]bool{
		"config": true, "workloads:api": true, "artifacts:api": true,
		"sqlite:main": true, "kv:cache": true, "s3:assets": true,
	}

	for _, kind := range []principal.Kind{principal.KindSession, principal.KindAPIToken, principal.KindPerimeter} {
		for _, role := range []principal.Role{principal.RoleAdmin, principal.RoleOperator, principal.RoleViewer} {
			for _, resource := range resources {
				for _, action := range actions {
					p := principal.Principal{Kind: kind, Role: role}
					want := false
					switch role {
					case principal.RoleAdmin:
						want = true
					case principal.RoleOperator:
						switch action {
						case principal.ActionRead:
							want = true
						case principal.ActionWrite:
							want = operatorWrite[resource]
						case principal.ActionInvoke:
							want = resource == "service:api"
						}
					case principal.RoleViewer:
						want = action == principal.ActionRead
					}
					if got := authz.Can(p, resource, action); got != want {
						t.Errorf("Can(%s/%s, %q, %q) = %v, want %v", kind, role, resource, action, got, want)
					}
				}
			}
		}
	}
}

func TestAuthorizerOperatorResourcesTrackSnapshot(t *testing.T) {
	// Arrange
	authz, err := NewAuthorizer(authorizerTestSpec())
	if err != nil {
		t.Fatalf("NewAuthorizer() error = %v", err)
	}
	operator := principal.Principal{Kind: principal.KindSession, Role: principal.RoleOperator}
	check := func(resource, action string, want bool) {
		t.Helper()
		if got := authz.Can(operator, resource, action); got != want {
			t.Fatalf("operator Can(%q, %q) = %v, want %v", resource, action, got, want)
		}
	}

	// Act: new resources appear in the updated snapshot
	updated := authorizerTestSpec()
	updated.Workloads["new"] = configspec.WorkloadSpec{Runtime: "js-isolate", Artifact: "./new.js"}
	updated.Databases["newdb"] = configspec.DatabaseSpec{Type: "sqlite"}
	updated.KeyValues["newkv"] = configspec.KeyValueSpec{}
	updated.Buckets["newbucket"] = configspec.BucketSpec{}
	if err := authz.Update(updated); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	check("workloads:new", principal.ActionWrite, true)
	check("artifacts:new", principal.ActionWrite, true)
	check("service:new", principal.ActionInvoke, true)
	check("sqlite:newdb", principal.ActionWrite, true)
	check("kv:newkv", principal.ActionWrite, true)
	check("s3:newbucket", principal.ActionWrite, true)

	// Act: removed resources lose operator write access
	removed := authorizerTestSpec()
	delete(removed.Workloads, "api")
	delete(removed.Databases, "main")
	delete(removed.KeyValues, "cache")
	delete(removed.Buckets, "assets")
	if err := authz.Update(removed); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	check("workloads:api", principal.ActionWrite, false)
	check("artifacts:api", principal.ActionWrite, false)
	check("service:api", principal.ActionInvoke, false)
	check("sqlite:main", principal.ActionWrite, false)
	check("kv:cache", principal.ActionWrite, false)
	check("s3:assets", principal.ActionWrite, false)
	check("secrets:all", principal.ActionWrite, false)
}

func TestAuthorizerAnonymousAndUnknownDenied(t *testing.T) {
	// Arrange
	authz, err := NewAuthorizer(authorizerTestSpec())
	if err != nil {
		t.Fatalf("NewAuthorizer() error = %v", err)
	}
	principals := []principal.Principal{
		principal.Anonymous(),
		{},
		{Kind: principal.KindAnonymous, Role: principal.RoleAdmin},
		{Kind: principal.KindCapability, Workload: "missing"},
		{Kind: principal.KindCapability, Workload: "missing", Role: principal.RoleAdmin},
		{Kind: principal.KindCapability, Workload: ""},
		{Kind: principal.Kind("unknown"), Role: principal.RoleAdmin},
		{Kind: principal.KindSession, Role: ""},
		{Kind: principal.KindSession, Role: "unknown"},
	}

	// Act + Assert
	for _, p := range principals {
		if authz.Can(p, "sqlite:main", principal.ActionRead) {
			t.Errorf("Can(%+v, sqlite:main) = true, want false", p)
		}
		if authz.Can(p, "logs:all", principal.ActionRead) {
			t.Errorf("Can(%+v, logs:all) = true, want false", p)
		}
	}
}

func TestAuthorizerNilAndUpdate(t *testing.T) {
	// Arrange
	empty, err := NewAuthorizer(nil)
	if err != nil {
		t.Fatalf("NewAuthorizer(nil) error = %v", err)
	}
	api := principal.Principal{Kind: principal.KindCapability, Workload: "api"}
	viewer := principal.Principal{Kind: principal.KindSession, Role: principal.RoleViewer}

	// Assert empty denies
	if empty.Can(api, "sqlite:main", principal.ActionRead) {
		t.Fatal("nil authorizer allowed capability access")
	}
	if empty.Can(viewer, "logs:all", principal.ActionRead) {
		t.Fatal("nil authorizer allowed human access")
	}
	if empty.CanInvoke("api", "worker", "POST", "/encode/a") {
		t.Fatal("nil authorizer allowed invocation")
	}

	// Act load spec
	if err := empty.Update(authorizerTestSpec()); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	if !empty.Can(api, "sqlite:main", principal.ActionRead) || !empty.CanInvoke("api", "worker", "POST", "/encode/a") {
		t.Fatal("Update() did not activate compiled policies")
	}

	// Act clear spec
	if err := empty.Update(nil); err != nil {
		t.Fatalf("Update(nil) error = %v", err)
	}
	if empty.Can(api, "sqlite:main", principal.ActionRead) {
		t.Fatal("Update(nil) did not clear capability policies")
	}
	if empty.Can(viewer, "sqlite:main", principal.ActionRead) {
		t.Fatal("Update(nil) did not clear human policies")
	}
	if empty.CanInvoke("api", "worker", "POST", "/encode/a") {
		t.Fatal("Update(nil) did not clear invoke policies")
	}
}

func TestAuthorizerUpdateRevokesCapability(t *testing.T) {
	// Arrange
	authz, err := NewAuthorizer(authorizerTestSpec())
	if err != nil {
		t.Fatalf("NewAuthorizer() error = %v", err)
	}
	api := principal.Principal{Kind: principal.KindCapability, Workload: "api"}
	if !authz.Can(api, "sqlite:main", principal.ActionRead) {
		t.Fatal("expected initial sqlite access")
	}
	if !authz.CanInvoke("api", "worker", "POST", "/encode/a") {
		t.Fatal("expected initial invoke access")
	}

	// Act remove api workload
	updated := authorizerTestSpec()
	delete(updated.Workloads, "api")
	if err := authz.Update(updated); err != nil {
		t.Fatalf("Update() error = %v", err)
	}

	// Assert
	if authz.Can(api, "sqlite:main", principal.ActionRead) {
		t.Fatal("removed workload retained capability access")
	}
	if authz.Can(api, "service:worker", principal.ActionInvoke) {
		t.Fatal("removed workload retained service access")
	}
	if authz.CanInvoke("api", "worker", "POST", "/encode/a") {
		t.Fatal("removed workload retained invoke access")
	}

	// Act: remove allow entry while keeping bindings
	allowRemoved := authorizerTestSpec()
	worker := allowRemoved.Workloads["worker"]
	worker.AllowRequestsFrom = nil
	allowRemoved.Workloads["worker"] = worker
	if err := authz.Update(allowRemoved); err != nil {
		t.Fatalf("Update(allow removed) error = %v", err)
	}

	// Assert
	if authz.CanInvoke("api", "worker", "POST", "/encode/a") {
		t.Fatal("removed allow_requests_from retained invoke access")
	}
	if !authz.Can(api, "sqlite:main", principal.ActionRead) {
		t.Fatal("removed allow_requests_from revoked sqlite access")
	}

	// Act: remove service binding while keeping allow entry
	serviceBindingRemoved := authorizerTestSpec()
	apiSpec := serviceBindingRemoved.Workloads["api"]
	delete(apiSpec.Bindings, "WORKER")
	serviceBindingRemoved.Workloads["api"] = apiSpec
	if err := authz.Update(serviceBindingRemoved); err != nil {
		t.Fatalf("Update(service binding removed) error = %v", err)
	}

	// Assert
	if authz.CanInvoke("api", "worker", "POST", "/encode/a") {
		t.Fatal("missing service binding still allowed invoke")
	}

	// Act: remove all bindings while keeping workload
	bindingsRemoved := authorizerTestSpec()
	apiSpec = bindingsRemoved.Workloads["api"]
	apiSpec.Bindings = nil
	bindingsRemoved.Workloads["api"] = apiSpec
	if err := authz.Update(bindingsRemoved); err != nil {
		t.Fatalf("Update(bindings removed) error = %v", err)
	}

	// Assert
	if authz.Can(api, "sqlite:main", principal.ActionRead) {
		t.Fatal("removed DB binding retained sqlite access")
	}
	if authz.CanInvoke("api", "worker", "POST", "/encode/a") {
		t.Fatal("removed bindings retained invoke access")
	}
}

func TestAuthorizerCanInvokePolicies(t *testing.T) {
	// Arrange
	spec := authorizerTestSpec()
	worker := spec.Workloads["worker"]
	worker.AllowRequestsFrom = []configspec.RequestSourceSpec{
		{App: "api", Methods: []string{"POST"}, Paths: []string{"/encode/*"}},
		{App: "api", Methods: []string{"post"}, Paths: []string{"/lower/*"}},
		{App: "api", Methods: []string{"*"}, Paths: []string{"/api/:id/*"}},
		{App: "api", Methods: []string{"GET"}, Paths: []string{"/health"}},
		{App: "api", Methods: []string{"GET"}, Paths: []string{"/api/v1_0"}},
		{App: "api", Methods: []string{}, Paths: []string{"/invalid-empty-methods"}},
		{App: "api", Methods: []string{"GET"}, Paths: []string{"missing-slash"}},
		{App: "api", Methods: []string{"GET"}, Paths: []string{"/bad\npath", "/bad,comma", "/regex/(.+)"}},
		{App: "nobind", Methods: []string{"GET"}, Paths: []string{"/no-binding"}},
		{App: "wrongaccess", Methods: []string{"GET"}, Paths: []string{"/wrong-access"}},
		{App: "api", Methods: []string{"*"}, Paths: []string{"/self"}},
	}
	spec.Workloads["worker"] = worker
	spec.Workloads["nobind"] = configspec.WorkloadSpec{Runtime: "js-isolate", Artifact: "./nobind.js"}
	spec.Workloads["wrongaccess"] = configspec.WorkloadSpec{
		Runtime:  "js-isolate",
		Artifact: "./wrong.js",
		Bindings: map[string]configspec.BindingSpec{
			"WORKER": {Service: "worker", Access: "r"},
		},
	}
	spec.Workloads["bound"] = configspec.WorkloadSpec{
		Runtime:  "js-isolate",
		Artifact: "./bound.js",
		Bindings: map[string]configspec.BindingSpec{
			"WORKER": {Service: "worker", Access: "invoke"},
		},
	}
	authz, err := NewAuthorizer(spec)
	if err != nil {
		t.Fatalf("NewAuthorizer() error = %v", err)
	}

	tests := []struct {
		name   string
		caller string
		target string
		method string
		path   string
		want   bool
	}{
		{name: "exact path and method", caller: "api", target: "worker", method: "POST", path: "/encode/image", want: true},
		{name: "nested wildcard path", caller: "api", target: "worker", method: "POST", path: "/encode/a/b", want: true},
		{name: "wrong method", caller: "api", target: "worker", method: "GET", path: "/encode/image", want: false},
		{name: "wrong path", caller: "api", target: "worker", method: "POST", path: "/other/image", want: false},
		{name: "wildcard method GET", caller: "api", target: "worker", method: "GET", path: "/api/123/items", want: true},
		{name: "wildcard method DELETE", caller: "api", target: "worker", method: "DELETE", path: "/api/abc/items/1", want: true},
		{name: "wildcard path param missing segment", caller: "api", target: "worker", method: "GET", path: "/api/123", want: false},
		{name: "exact health GET", caller: "api", target: "worker", method: "GET", path: "/health", want: true},
		{name: "exact health wrong method", caller: "api", target: "worker", method: "POST", path: "/health", want: false},
		{name: "exact health prefix denied", caller: "api", target: "worker", method: "GET", path: "/healthz", want: false},
		{name: "missing binding", caller: "nobind", target: "worker", method: "GET", path: "/no-binding", want: false},
		{name: "wrong binding access", caller: "wrongaccess", target: "worker", method: "GET", path: "/wrong-access", want: false},
		{name: "missing allow entry", caller: "bound", target: "worker", method: "GET", path: "/anything", want: false},
		{name: "unknown caller", caller: "ghost", target: "worker", method: "POST", path: "/encode/image", want: false},
		{name: "unknown target", caller: "api", target: "ghost", method: "POST", path: "/encode/image", want: false},
		{name: "self call denied", caller: "api", target: "api", method: "GET", path: "/health", want: false},
		{name: "empty method denied", caller: "api", target: "worker", method: "", path: "/health", want: false},
		{name: "relative path denied", caller: "api", target: "worker", method: "GET", path: "health", want: false},
		{name: "empty methods entry ignored", caller: "api", target: "worker", method: "GET", path: "/invalid-empty-methods", want: false},
		{name: "relative allow path ignored", caller: "api", target: "worker", method: "GET", path: "missing-slash", want: false},
		{name: "newline injection ignored", caller: "api", target: "worker", method: "GET", path: "/encoded", want: false},
		{name: "regex rejected dot pattern does not match exact", caller: "api", target: "worker", method: "GET", path: "/api/v1.0", want: false},
		{name: "regex rejected dot pattern does not regex match", caller: "api", target: "worker", method: "GET", path: "/api/v1X0", want: false},
		{name: "literal pattern matches exact", caller: "api", target: "worker", method: "GET", path: "/api/v1_0", want: true},
		{name: "literal pattern does not regex match", caller: "api", target: "worker", method: "GET", path: "/api/v1X0", want: false},
		{name: "regex metachar pattern ignored", caller: "api", target: "worker", method: "GET", path: "/regex/abc", want: false},
		{name: "dot segments denied", caller: "api", target: "worker", method: "POST", path: "/encode/../admin", want: false},
		{name: "encoded dot segments denied", caller: "api", target: "worker", method: "POST", path: "/encode/%2e%2e%2fadmin", want: false},
		{name: "encoded slash denied", caller: "api", target: "worker", method: "POST", path: "/encode/a%2fb", want: false},
		{name: "encoded slash under wildcard denied", caller: "api", target: "worker", method: "POST", path: "/encode/%2f", want: false},
		{name: "invalid method metachar denied", caller: "api", target: "worker", method: "G*T", path: "/health", want: false},
		{name: "lowercase method still normalized", caller: "api", target: "worker", method: "get", path: "/health", want: true},
		{name: "spec-side lowercase method normalized", caller: "api", target: "worker", method: "POST", path: "/lower/x", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := authz.CanInvoke(tt.caller, tt.target, tt.method, tt.path); got != tt.want {
				t.Fatalf("CanInvoke(%q, %q, %q, %q) = %v, want %v", tt.caller, tt.target, tt.method, tt.path, got, tt.want)
			}
		})
	}
}

func TestAuthorizerConcurrentReadsAndUpdates(t *testing.T) {
	// Arrange
	specA := authorizerTestSpec()
	specB := authorizerTestSpec()
	apiB := specB.Workloads["api"]
	delete(apiB.Bindings, "DB")
	specB.Workloads["api"] = apiB
	authz, err := NewAuthorizer(specA)
	if err != nil {
		t.Fatalf("NewAuthorizer() error = %v", err)
	}
	api := principal.Principal{Kind: principal.KindCapability, Workload: "api"}
	viewer := principal.Principal{Kind: principal.KindSession, Role: principal.RoleViewer}

	var wg sync.WaitGroup
	const goroutines = 8
	const iterations = 100
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				switch id % 3 {
				case 0:
					if err := authz.Update(specA); err != nil {
						t.Errorf("Update(A) error = %v", err)
					}
				case 1:
					if err := authz.Update(specB); err != nil {
						t.Errorf("Update(B) error = %v", err)
					}
				default:
					_ = authz.Can(api, "sqlite:main", principal.ActionRead)
					_ = authz.Can(api, "logs:all", principal.ActionRead)
					_ = authz.Can(viewer, "logs:all", principal.ActionRead)
					_ = authz.CanInvoke("api", "worker", "POST", "/encode/x")
					_ = authz.CanInvoke("api", "worker", "GET", "/health")
				}
			}
		}(g)
	}
	wg.Wait()

	// Assert final update is visible
	if err := authz.Update(specB); err != nil {
		t.Fatalf("final Update() error = %v", err)
	}
	if authz.Can(api, "sqlite:main", principal.ActionRead) {
		t.Fatal("expected revoked sqlite binding after final update")
	}
	if !authz.CanInvoke("api", "worker", "POST", "/encode/x") {
		t.Fatal("expected invoke policy to remain after unrelated binding removal")
	}
}

func TestAuthorizerNilReceiver(t *testing.T) {
	var authz *Authorizer
	if authz.Can(principal.Principal{Kind: principal.KindSession, Role: principal.RoleAdmin}, "sqlite:main", principal.ActionRead) {
		t.Fatal("nil authorizer allowed Can")
	}
	if authz.CanInvoke("api", "worker", "POST", "/encode/x") {
		t.Fatal("nil authorizer allowed CanInvoke")
	}
	if err := authz.Update(nil); err == nil {
		t.Fatal("nil authorizer Update() error = nil, want error")
	}
}
