package control

import (
	"testing"

	"github.com/tai-kun/motherbase/internal/configspec"
)

func TestWorkloadBootstrapTokenFormatAndDeterminism(t *testing.T) {
	const secret = "internal-secret-value-1234567890"
	first := WorkloadBootstrapToken(secret, "worker")
	second := WorkloadBootstrapToken(secret, "worker")
	other := WorkloadBootstrapToken(secret, "other")
	if first != "z1hEXpnXs5OneonDntyXMMbjBg0bN0U1UHDtFe2v0tM" {
		t.Fatalf("WorkloadBootstrapToken(worker) = %q, want pinned HMAC-SHA256 vector", first)
	}
	if differentSecret := WorkloadBootstrapToken("different-internal-secret-1234567890", "worker"); differentSecret == first {
		t.Fatal("WorkloadBootstrapToken ignored internal secret")
	}
	if first != second {
		t.Fatalf("WorkloadBootstrapToken not deterministic: %q != %q", first, second)
	}
	if first == other || first == "" {
		t.Fatalf("tokens not distinct: %q %q", first, other)
	}
	if len(first) != 43 || first[0] == '=' || first[len(first)-1] == '=' {
		t.Fatalf("token %q is not unpadded base64url", first)
	}
}

func TestMatchHTTPTriggerPatternsAndSpecificity(t *testing.T) {
	cases := []struct {
		name      string
		trigger   configspec.TriggerSpec
		method    string
		path      string
		ok        bool
		rank      int
		prefixLen int
	}{
		{"exact", configspec.TriggerSpec{Type: "http", Route: "/exact", Methods: []string{"GET"}}, "GET", "/exact", true, 3, 6},
		{"exact method mismatch", configspec.TriggerSpec{Type: "http", Route: "/exact", Methods: []string{"GET"}}, "POST", "/exact", false, 0, 0},
		{"exact no suffix", configspec.TriggerSpec{Type: "http", Route: "/exact"}, "POST", "/exact/x", false, 0, 0},
		{"prefix root", configspec.TriggerSpec{Type: "http", Route: "/api/*"}, "GET", "/api", true, 2, 4},
		{"prefix slash", configspec.TriggerSpec{Type: "http", Route: "/api/*"}, "GET", "/api/", true, 2, 4},
		{"prefix child", configspec.TriggerSpec{Type: "http", Route: "/api/*"}, "GET", "/api/x/y", true, 2, 4},
		{"prefix boundary", configspec.TriggerSpec{Type: "http", Route: "/api/*"}, "GET", "/apix", false, 0, 0},
		{"catchall slash", configspec.TriggerSpec{Type: "http", Route: "/*"}, "GET", "/anything", true, 1, 0},
		{"catchall root path", configspec.TriggerSpec{Type: "http", Route: "/*"}, "GET", "/", true, 1, 0},
		{"catchall star", configspec.TriggerSpec{Type: "http", Route: "*"}, "POST", "/x/y", true, 1, 0},
		{"suffix wildcard", configspec.TriggerSpec{Type: "http", Route: "/files*"}, "GET", "/files/a", true, 2, 6},
		{"suffix wildcard mismatch", configspec.TriggerSpec{Type: "http", Route: "/files*"}, "GET", "/file", false, 0, 0},
		{"non http trigger", configspec.TriggerSpec{Type: "cron", Route: "/x"}, "GET", "/x", false, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rank, prefixLen, ok := matchHTTPTrigger(&tc.trigger, tc.method, tc.path)
			if ok != tc.ok || rank != tc.rank || prefixLen != tc.prefixLen {
				t.Fatalf("matchHTTPTrigger(%+v, %s, %s) = (%d,%d,%v), want (%d,%d,%v)",
					tc.trigger, tc.method, tc.path, rank, prefixLen, ok, tc.rank, tc.prefixLen, tc.ok)
			}
		})
	}
	exact := routeCandidate{workload: "a", rank: 3, prefixLen: 3}
	prefixLong := routeCandidate{workload: "b", rank: 2, prefixLen: 5}
	prefixShort := routeCandidate{workload: "c", rank: 2, prefixLen: 4}
	catchall := routeCandidate{workload: "d", rank: 1}
	if !betterRouteCandidate(exact, prefixLong) || !betterRouteCandidate(prefixLong, prefixShort) ||
		!betterRouteCandidate(prefixLong, catchall) {
		t.Fatal("route candidate specificity ordering is incorrect")
	}
	earlier := routeCandidate{workload: "alpha", rank: 2, prefixLen: 4}
	later := routeCandidate{workload: "beta", rank: 2, prefixLen: 4}
	if !betterRouteCandidate(earlier, later) {
		t.Fatal("equal specificity should prefer lower workload name")
	}
}
