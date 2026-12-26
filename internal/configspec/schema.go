package configspec

import (
	"encoding/json"
	"fmt"

	"github.com/invopop/jsonschema"
)

// GenerateSchema returns the deterministic JSON Schema (draft 2020-12) for the
// canonical configuration model, including the custom egress policy schema.
func GenerateSchema() ([]byte, error) {
	reflector := &jsonschema.Reflector{
		ExpandedStruct: true,
		DoNotReference: true,
		Anonymous:      true,
	}
	schema := reflector.Reflect(&Spec{})
	schema.Version = jsonschema.Version
	schema.Title = "MotherBase Canonical Configuration"
	data, err := json.MarshalIndent(schema, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("configspec: encode JSON schema: %w", err)
	}
	return append(data, '\n'), nil
}
