package configspec

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/invopop/jsonschema"
	"gopkg.in/yaml.v3"
)

// EgressPolicy describes a workload's outbound network policy. A zero value
// represents deny. The canonical YAML/JSON form is the scalar "deny" or
// "allow", or a sequence of allowed domains and IP/CIDR strings.
type EgressPolicy struct {
	Mode    EgressMode `yaml:"mode,omitempty" json:"mode,omitempty"`
	Allowed []string   `yaml:"allowed,omitempty" json:"allowed,omitempty"`
}

// DenyEgressPolicy returns a policy denying all outbound access.
func DenyEgressPolicy() EgressPolicy {
	return EgressPolicy{Mode: EgressModeDeny}
}

// AllowAllEgressPolicy returns a policy allowing all outbound access.
func AllowAllEgressPolicy() EgressPolicy {
	return EgressPolicy{Mode: EgressModeAllow}
}

// AllowEgressPolicy returns an allowlist policy permitting the given hosts.
func AllowEgressPolicy(hosts ...string) EgressPolicy {
	allowed := make([]string, len(hosts))
	copy(allowed, hosts)
	return EgressPolicy{Mode: EgressModeAllowlist, Allowed: allowed}
}

// IsDeny reports whether the policy denies all outbound access. An empty
// allowlist also denies all outbound access.
func (e EgressPolicy) IsDeny() bool {
	if e.Mode == "" || e.Mode == EgressModeDeny {
		return true
	}
	return e.Mode == EgressModeAllowlist && len(e.Allowed) == 0
}

// IsAllowAll reports whether the policy allows all outbound access.
func (e EgressPolicy) IsAllowAll() bool {
	return e.Mode == EgressModeAllow
}

// IsAllowlist reports whether the policy uses an explicit allowlist.
func (e EgressPolicy) IsAllowlist() bool {
	return e.Mode == EgressModeAllowlist
}

// Hosts returns a copy of the policy's allowlisted hosts.
func (e EgressPolicy) Hosts() []string {
	if e.Mode != EgressModeAllowlist || len(e.Allowed) == 0 {
		return nil
	}
	out := make([]string, len(e.Allowed))
	copy(out, e.Allowed)
	return out
}

// UnmarshalYAML decodes a scalar deny/allow policy or a sequence allowlist.
func (e *EgressPolicy) UnmarshalYAML(node *yaml.Node) error {
	node = resolveAlias(node)
	if node == nil {
		return fmt.Errorf("egress policy is empty")
	}
	switch node.Kind {
	case yaml.ScalarNode:
		if node.Tag == "!!null" {
			return fmt.Errorf("egress policy must be \"deny\", \"allow\", or a list of hosts")
		}
		switch EgressMode(node.Value) {
		case EgressModeDeny:
			*e = EgressPolicy{Mode: EgressModeDeny}
		case EgressModeAllow:
			*e = EgressPolicy{Mode: EgressModeAllow}
		default:
			return fmt.Errorf("egress policy must be \"deny\", \"allow\", or a list of hosts")
		}
	case yaml.SequenceNode:
		allowed := make([]string, 0, len(node.Content))
		for _, item := range node.Content {
			item = resolveAlias(item)
			if item == nil || item.Kind != yaml.ScalarNode || item.Tag == "!!null" {
				return fmt.Errorf("egress allowlist entries must be strings")
			}
			allowed = append(allowed, item.Value)
		}
		*e = EgressPolicy{Mode: EgressModeAllowlist, Allowed: allowed}
	default:
		return fmt.Errorf("egress policy must be \"deny\", \"allow\", or a list of hosts")
	}
	return nil
}

// MarshalYAML encodes the policy in canonical scalar or sequence form.
func (e EgressPolicy) MarshalYAML() (any, error) {
	switch e.Mode {
	case "", EgressModeDeny:
		return string(EgressModeDeny), nil
	case EgressModeAllow:
		return string(EgressModeAllow), nil
	case EgressModeAllowlist:
		if len(e.Allowed) == 0 {
			return []string{}, nil
		}
		out := make([]string, len(e.Allowed))
		copy(out, e.Allowed)
		return out, nil
	default:
		return nil, fmt.Errorf("invalid egress mode %q", e.Mode)
	}
}

// UnmarshalJSON decodes a JSON string policy or an array of allowed hosts.
func (e *EgressPolicy) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return fmt.Errorf("egress policy is empty")
	}
	if trimmed[0] == '"' {
		var mode string
		if err := json.Unmarshal(trimmed, &mode); err != nil {
			return fmt.Errorf("decode egress policy: %w", err)
		}
		switch EgressMode(mode) {
		case EgressModeDeny:
			*e = EgressPolicy{Mode: EgressModeDeny}
		case EgressModeAllow:
			*e = EgressPolicy{Mode: EgressModeAllow}
		default:
			return fmt.Errorf("egress policy must be \"deny\", \"allow\", or a list of hosts")
		}
		return nil
	}
	if trimmed[0] == '[' {
		var allowed []string
		if err := json.Unmarshal(trimmed, &allowed); err != nil {
			return fmt.Errorf("decode egress allowlist: %w", err)
		}
		if len(allowed) == 0 {
			allowed = nil
		}
		*e = EgressPolicy{Mode: EgressModeAllowlist, Allowed: allowed}
		return nil
	}
	return fmt.Errorf("egress policy must be \"deny\", \"allow\", or a list of hosts")
}

// MarshalJSON encodes the policy in canonical JSON scalar or array form.
func (e EgressPolicy) MarshalJSON() ([]byte, error) {
	switch e.Mode {
	case "", EgressModeDeny:
		return json.Marshal(string(EgressModeDeny))
	case EgressModeAllow:
		return json.Marshal(string(EgressModeAllow))
	case EgressModeAllowlist:
		allowed := e.Allowed
		if allowed == nil {
			allowed = []string{}
		}
		return json.Marshal(allowed)
	default:
		return nil, fmt.Errorf("invalid egress mode %q", e.Mode)
	}
}

// JSONSchema returns the JSON Schema for an EgressPolicy.
func (EgressPolicy) JSONSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Description: "Workload egress policy: \"deny\", \"allow\", or an allowlist of domains/CIDRs.",
		OneOf: []*jsonschema.Schema{
			{
				Type: "string",
				Enum: []any{string(EgressModeDeny), string(EgressModeAllow)},
			},
			{
				Type:  "array",
				Items: &jsonschema.Schema{Type: "string"},
			},
		},
	}
}
