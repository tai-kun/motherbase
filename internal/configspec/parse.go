package configspec

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"gopkg.in/yaml.v3"
)

// Parse strictly decodes a YAML (or JSON) configuration document, rejects
// unknown fields, duplicate keys, and multiple documents, and returns the
// canonicalized and M1-validated spec.
func Parse(data []byte) (*Spec, error) {
	return parse(data, false)
}

// ParseStored decodes a persisted configuration revision using legacy
// validation that skips M1 feature restrictions so older revisions still load
// on restart.
func ParseStored(data []byte) (*Spec, error) {
	return parse(data, true)
}

func parse(data []byte, stored bool) (*Spec, error) {
	nodeDecoder := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := nodeDecoder.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("configspec: empty configuration")
		}
		return nil, fmt.Errorf("configspec: parse YAML: %w", err)
	}

	var extra yaml.Node
	if err := nodeDecoder.Decode(&extra); err == nil {
		return nil, fmt.Errorf("configspec: multiple YAML documents are not supported")
	} else if !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("configspec: parse trailing YAML document: %w", err)
	}

	if err := checkDuplicateKeys(&doc, make(map[*yaml.Node]bool)); err != nil {
		return nil, fmt.Errorf("configspec: %w", err)
	}
	if err := checkEgressNodes(documentRoot(&doc)); err != nil {
		return nil, fmt.Errorf("configspec: %w", err)
	}

	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var raw Spec
	if err := decoder.Decode(&raw); err != nil {
		return nil, fmt.Errorf("configspec: decode YAML: %w", err)
	}

	markPresence(&raw, &doc)
	canonical := Canonicalize(&raw)
	errs := validateSpec(canonical, stored)
	if len(errs) > 0 {
		return nil, errs
	}
	return canonical, nil
}

// EncodeYAML encodes the canonicalized spec as deterministic, two-space
// indented YAML without aliases or anchors.
func EncodeYAML(s *Spec) ([]byte, error) {
	canonical := Canonicalize(s)
	var buf bytes.Buffer
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(2)
	if err := encoder.Encode(canonical); err != nil {
		return nil, fmt.Errorf("configspec: encode YAML: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return nil, fmt.Errorf("configspec: close YAML encoder: %w", err)
	}
	return buf.Bytes(), nil
}

func resolveAlias(node *yaml.Node) *yaml.Node {
	seen := make(map[*yaml.Node]bool)
	for node != nil && node.Kind == yaml.AliasNode {
		if seen[node] || node.Alias == nil {
			return nil
		}
		seen[node] = true
		node = node.Alias
	}
	return node
}

func documentRoot(doc *yaml.Node) *yaml.Node {
	node := resolveAlias(doc)
	if node == nil {
		return nil
	}
	if node.Kind == yaml.DocumentNode {
		if len(node.Content) == 0 {
			return nil
		}
		return resolveAlias(node.Content[0])
	}
	return node
}

func mappingValue(node *yaml.Node, key string) *yaml.Node {
	node = resolveAlias(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		keyNode := resolveAlias(node.Content[i])
		if keyNode != nil && keyNode.Kind == yaml.ScalarNode && keyNode.Value == key {
			return resolveAlias(node.Content[i+1])
		}
	}
	return nil
}

func checkDuplicateKeys(node *yaml.Node, visited map[*yaml.Node]bool) error {
	node = resolveAlias(node)
	if node == nil || visited[node] {
		return nil
	}
	visited[node] = true

	switch node.Kind {
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, child := range node.Content {
			if err := checkDuplicateKeys(child, visited); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		seen := make(map[string]int, len(node.Content)/2)
		for i := 0; i+1 < len(node.Content); i += 2 {
			keyNode := resolveAlias(node.Content[i])
			valueNode := node.Content[i+1]
			if keyNode != nil && keyNode.Kind == yaml.ScalarNode {
				if prevLine, ok := seen[keyNode.Value]; ok {
					return fmt.Errorf("duplicate mapping key %q at line %d (previously defined at line %d)", keyNode.Value, keyNode.Line, prevLine)
				}
				seen[keyNode.Value] = keyNode.Line
			}
			if err := checkDuplicateKeys(keyNode, visited); err != nil {
				return err
			}
			if err := checkDuplicateKeys(valueNode, visited); err != nil {
				return err
			}
		}
	}
	return nil
}

func markPresence(s *Spec, doc *yaml.Node) {
	root := documentRoot(doc)
	if root == nil {
		return
	}

	if projectNode := mappingValue(root, "project"); projectNode != nil {
		if mappingValue(projectNode, "env") != nil {
			s.Project.envSet = true
		}
	}

	if authNode := mappingValue(root, "auth"); authNode != nil {
		if mappingValue(authNode, "mode") != nil {
			s.Auth.modeSet = true
		}
		if builtinNode := mappingValue(authNode, "builtin"); builtinNode != nil {
			if mappingValue(builtinNode, "password_enabled") != nil {
				s.Auth.Builtin.passwordEnabledSet = true
			}
			if oidcNode := mappingValue(builtinNode, "oidc"); oidcNode != nil {
				if mappingValue(oidcNode, "require_email_verified") != nil {
					s.Auth.Builtin.OIDC.requireEmailVerifiedSet = true
				}
			}
		}
	}

	if gatewayNode := mappingValue(root, "gateway"); gatewayNode != nil {
		if tlsNode := mappingValue(gatewayNode, "tls"); tlsNode != nil {
			if mappingValue(tlsNode, "mode") != nil {
				s.Gateway.TLS.modeSet = true
			}
		}
		if corsNode := mappingValue(gatewayNode, "cors"); corsNode != nil {
			if mappingValue(corsNode, "max_age_seconds") != nil {
				s.Gateway.CORS.maxAgeSecondsSet = true
			}
		}
		if headersNode := mappingValue(gatewayNode, "security_headers"); headersNode != nil {
			if mappingValue(headersNode, "frame_options") != nil {
				s.Gateway.SecurityHeaders.frameOptionsSet = true
			}
			if mappingValue(headersNode, "referrer_policy") != nil {
				s.Gateway.SecurityHeaders.referrerPolicySet = true
			}
			if mappingValue(headersNode, "hsts") != nil {
				s.Gateway.SecurityHeaders.hstsSet = true
			}
		}
		if rateNode := mappingValue(gatewayNode, "rate_limit"); rateNode != nil {
			if mappingValue(rateNode, "enabled") != nil {
				s.Gateway.RateLimit.enabledSet = true
			}
			if mappingValue(rateNode, "requests_per_second") != nil {
				s.Gateway.RateLimit.requestsPerSecondSet = true
			}
			if mappingValue(rateNode, "burst") != nil {
				s.Gateway.RateLimit.burstSet = true
			}
		}
	}

	if databasesNode := mappingValue(root, "databases"); databasesNode != nil && databasesNode.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(databasesNode.Content); i += 2 {
			keyNode := resolveAlias(databasesNode.Content[i])
			if keyNode == nil || keyNode.Kind != yaml.ScalarNode {
				continue
			}
			db, ok := s.Databases[keyNode.Value]
			if !ok {
				continue
			}
			if mappingValue(databasesNode.Content[i+1], "type") != nil {
				db.typeSet = true
				s.Databases[keyNode.Value] = db
			}
		}
	}

	if workloadsNode := mappingValue(root, "workloads"); workloadsNode != nil && workloadsNode.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(workloadsNode.Content); i += 2 {
			keyNode := resolveAlias(workloadsNode.Content[i])
			if keyNode == nil || keyNode.Kind != yaml.ScalarNode {
				continue
			}
			workloadNode := resolveAlias(workloadsNode.Content[i+1])
			if workloadNode == nil || workloadNode.Kind != yaml.MappingNode {
				continue
			}
			workload, ok := s.Workloads[keyNode.Value]
			if !ok {
				continue
			}
			if mappingValue(workloadNode, "visibility") != nil {
				workload.visibilitySet = true
			}
			if mappingValue(workloadNode, "replicas") != nil {
				workload.replicasSet = true
			}
			if mappingValue(workloadNode, "timeout_ms") != nil {
				workload.timeoutMsSet = true
			}
			markVolumePresence(&workload, workloadNode)
			s.Workloads[keyNode.Value] = workload
		}
	}
}

func markVolumePresence(workload *WorkloadSpec, workloadNode *yaml.Node) {
	volumesNode := mappingValue(workloadNode, "volumes")
	if volumesNode == nil || volumesNode.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(volumesNode.Content); i += 2 {
		keyNode := resolveAlias(volumesNode.Content[i])
		if keyNode == nil || keyNode.Kind != yaml.ScalarNode {
			continue
		}
		vol, ok := workload.Volumes[keyNode.Value]
		if !ok {
			continue
		}
		volumeNode := volumesNode.Content[i+1]
		if mappingValue(volumeNode, "type") != nil {
			vol.typeSet = true
		}
		if mappingValue(volumeNode, "tier") != nil {
			vol.tierSet = true
		}
		if mappingValue(volumeNode, "lifecycle") != nil {
			vol.lifecycleSet = true
		}
		if mappingValue(volumeNode, "size") != nil {
			vol.sizeSet = true
		}
		workload.Volumes[keyNode.Value] = vol
	}
}

func checkEgressNodes(root *yaml.Node) error {
	if root == nil || root.Kind != yaml.MappingNode {
		return nil
	}
	workloadsNode := mappingValue(root, "workloads")
	if workloadsNode == nil || workloadsNode.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(workloadsNode.Content); i += 2 {
		workloadNode := resolveAlias(workloadsNode.Content[i+1])
		if workloadNode == nil || workloadNode.Kind != yaml.MappingNode {
			continue
		}
		egressNode := mappingValue(workloadNode, "egress")
		if egressNode != nil && egressNode.Kind == yaml.ScalarNode && egressNode.Tag == "!!null" {
			return fmt.Errorf("egress policy must be \"deny\", \"allow\", or a list of hosts")
		}
	}
	return nil
}
