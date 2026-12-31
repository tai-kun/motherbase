package configspec

import (
	"encoding/json"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestEgressPolicyConstructorsAndPredicates(t *testing.T) {
	// Arrange / Act
	zero := EgressPolicy{}
	deny := DenyEgressPolicy()
	allow := AllowAllEgressPolicy()
	list := AllowEgressPolicy("b.com", "a.com")

	// Assert
	if !zero.IsDeny() || zero.IsAllowAll() || zero.IsAllowlist() {
		t.Fatalf("zero predicates failed: %+v", zero)
	}
	if !deny.IsDeny() || deny.Mode != EgressModeDeny || deny.Hosts() != nil {
		t.Fatalf("deny = %+v", deny)
	}
	if !allow.IsAllowAll() || allow.IsDeny() || allow.Hosts() != nil {
		t.Fatalf("allow = %+v", allow)
	}
	if !list.IsAllowlist() || list.IsDeny() || list.IsAllowAll() {
		t.Fatalf("list = %+v", list)
	}
	hosts := list.Hosts()
	if !reflect.DeepEqual(hosts, []string{"b.com", "a.com"}) {
		t.Fatalf("Hosts() = %#v", hosts)
	}
	hosts[0] = "changed"
	if list.Allowed[0] != "b.com" {
		t.Fatal("Hosts() did not return a copy")
	}
	if empty := AllowEgressPolicy(); !empty.IsAllowlist() || !empty.IsDeny() || empty.IsAllowAll() || empty.Hosts() != nil {
		t.Fatalf("empty allowlist = %+v", empty)
	}
}

func TestEgressPolicyYAMLMarshalUnmarshal(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    EgressPolicy
		wantOut string
	}{
		{name: "deny", input: "deny\n", want: EgressPolicy{Mode: EgressModeDeny}, wantOut: "deny\n"},
		{name: "allow", input: "allow\n", want: EgressPolicy{Mode: EgressModeAllow}, wantOut: "allow\n"},
		{
			name:    "allowlist",
			input:   "[api.example.com, 10.0.0.0/8]\n",
			want:    EgressPolicy{Mode: EgressModeAllowlist, Allowed: []string{"api.example.com", "10.0.0.0/8"}},
			wantOut: "- api.example.com\n- 10.0.0.0/8\n",
		},
		{
			name:    "empty allowlist",
			input:   "[]\n",
			want:    EgressPolicy{Mode: EgressModeAllowlist, Allowed: []string{}},
			wantOut: "[]\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var got EgressPolicy

			// Act
			err := yaml.Unmarshal([]byte(tt.input), &got)

			// Assert
			if err != nil {
				t.Fatalf("UnmarshalYAML() error = %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("unmarshal = %+v, want %+v", got, tt.want)
			}
			out, err := yaml.Marshal(got)
			if err != nil {
				t.Fatalf("MarshalYAML() error = %v", err)
			}
			if string(out) != tt.wantOut {
				t.Fatalf("marshal = %q, want %q", string(out), tt.wantOut)
			}
		})
	}
}

func TestEgressPolicyInvalidYAML(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{name: "scalar unknown", input: "bogus\n"},
		{name: "scalar empty", input: "\"\"\n"},
		{name: "mapping", input: "{mode: deny}\n"},
		{name: "non-string sequence item", input: "- {a: b}\n"},
		{name: "null sequence item", input: "- null\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var got EgressPolicy

			// Act
			err := yaml.Unmarshal([]byte(tt.input), &got)

			// Assert
			if err == nil {
				t.Fatalf("UnmarshalYAML() = %+v, want error", got)
			}
		})
	}
}

func TestEgressPolicyJSONMarshalUnmarshal(t *testing.T) {
	tests := []struct {
		name        string
		policy      EgressPolicy
		wantOut     string
		wantDecoded EgressPolicy
	}{
		{name: "zero denies", policy: EgressPolicy{}, wantOut: `"deny"`, wantDecoded: DenyEgressPolicy()},
		{name: "deny", policy: DenyEgressPolicy(), wantOut: `"deny"`, wantDecoded: DenyEgressPolicy()},
		{name: "allow", policy: AllowAllEgressPolicy(), wantOut: `"allow"`, wantDecoded: AllowAllEgressPolicy()},
		{name: "allowlist", policy: AllowEgressPolicy("a.com", "10.0.0.0/8"), wantOut: `["a.com","10.0.0.0/8"]`, wantDecoded: AllowEgressPolicy("a.com", "10.0.0.0/8")},
		{name: "empty allowlist", policy: EgressPolicy{Mode: EgressModeAllowlist}, wantOut: `[]`, wantDecoded: EgressPolicy{Mode: EgressModeAllowlist}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			out, err := json.Marshal(tt.policy)

			// Assert
			if err != nil {
				t.Fatalf("MarshalJSON() error = %v", err)
			}
			if string(out) != tt.wantOut {
				t.Fatalf("marshal = %s, want %s", out, tt.wantOut)
			}
			var decoded EgressPolicy
			if err := json.Unmarshal(out, &decoded); err != nil {
				t.Fatalf("UnmarshalJSON() error = %v", err)
			}
			if !reflect.DeepEqual(decoded, tt.wantDecoded) {
				t.Fatalf("decode = %+v, want %+v", decoded, tt.wantDecoded)
			}
		})
	}
}

func TestEgressPolicyInvalidJSONAndMarshalErrors(t *testing.T) {
	for _, input := range []string{`"bogus"`, `""`, `null`, `123`, `{"mode":"deny"}`, `[1]`, ``} {
		var decoded EgressPolicy
		if err := json.Unmarshal([]byte(input), &decoded); err == nil {
			t.Fatalf("UnmarshalJSON(%q) = %+v, want error", input, decoded)
		}
	}
	bad := EgressPolicy{Mode: EgressMode("other")}
	if _, err := json.Marshal(bad); err == nil {
		t.Fatal("MarshalJSON invalid mode should fail")
	}
	if _, err := yaml.Marshal(bad); err == nil {
		t.Fatal("MarshalYAML invalid mode should fail")
	}
}

func TestParseEgressForms(t *testing.T) {
	base := `
project:
  name: app
workloads:
  api:
    runtime: go-pod
    artifact: ./a.js
`
	tests := []struct {
		name  string
		extra string
		want  EgressPolicy
	}{
		{name: "omitted denies", extra: "", want: EgressPolicy{Mode: EgressModeDeny}},
		{name: "scalar deny", extra: "    egress: deny\n", want: EgressPolicy{Mode: EgressModeDeny}},
		{name: "scalar allow", extra: "    egress: allow\n", want: EgressPolicy{Mode: EgressModeAllow}},
		{
			name:  "allowlist",
			extra: "    egress: [\"b.com\", \"a.com\", \"b.com\"]\n",
			want:  EgressPolicy{Mode: EgressModeAllowlist, Allowed: []string{"a.com", "b.com"}},
		},
		{name: "empty allowlist", extra: "    egress: []\n", want: EgressPolicy{Mode: EgressModeAllowlist}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			spec, err := Parse([]byte(base + tt.extra))

			// Assert
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			got := spec.Workloads["api"].Egress
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("egress = %+v, want %+v", got, tt.want)
			}
		})
	}
	for _, bad := range []string{"    egress: nope\n", "    egress: {mode: deny}\n", "    egress: null\n"} {
		if spec, err := Parse([]byte(base + bad)); err == nil {
			t.Fatalf("Parse(%q) = %+v, want error", bad, spec)
		}
	}

	// Arrange
	jsonDoc := `{"project":{"name":"app"},"workloads":{"api":{"runtime":"go-pod","artifact":"./a.js","egress":["b.com","a.com","b.com"]}}}`

	// Act
	jsonSpec, err := Parse([]byte(jsonDoc))

	// Assert
	if err != nil {
		t.Fatalf("Parse(JSON) error = %v", err)
	}
	jsonEgress := jsonSpec.Workloads["api"].Egress
	if !jsonEgress.IsAllowlist() || !reflect.DeepEqual(jsonEgress.Allowed, []string{"a.com", "b.com"}) {
		t.Fatalf("JSON egress = %+v", jsonEgress)
	}
}

func TestValidEgressEntryRejectsDangerousIPsAndCIDRs(t *testing.T) {
	// Arrange
	rejected := []string{
		"0.0.0.0/0",
		"::/0",
		"0.0.0.0",
		"::",
		"169.254.169.254",
		"169.254.0.0/16",
		"fe80::1",
		"fe80::/10",
		"169.254.0.0/15",
	}
	for _, entry := range rejected {
		t.Run("reject/"+entry, func(t *testing.T) {
			// Act
			got := validEgressEntry(entry)

			// Assert
			if got {
				t.Fatalf("validEgressEntry(%q) = true, want false", entry)
			}
		})
	}

	allowed := []string{
		"::1",
		"10.0.0.0/8",
		"api.example.com",
		"*.example.com",
	}
	for _, entry := range allowed {
		t.Run("allow/"+entry, func(t *testing.T) {
			// Act
			got := validEgressEntry(entry)

			// Assert
			if !got {
				t.Fatalf("validEgressEntry(%q) = false, want true", entry)
			}
		})
	}
}
