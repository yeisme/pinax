package schema

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

const (
	Draft202012            = "https://json-schema.org/draft/2020-12/schema"
	RegistrySchemaV1       = "pinax.schema_registry.v1"
	ProjectionV1           = "pinax.projection.v1"
	ErrorV1                = "pinax.error.v1"
	ReadinessV1            = "pinax.readiness.v1"
	ConnectionReadinessV1  = "pinax.connection_readiness.v1"
	TransportManifestV1    = "pinax.transport_manifest.v1"
	OperationV1            = "pinax.operation.v1"
	MCPToolResultV1        = "pinax.mcp.tool_result.v1"
	TransportManifestReq   = "pinax.transport_manifest.request.v1"
	ConnectionReadinessReq = "pinax.connection_readiness.request.v1"
)

var schemaIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

type Definition struct {
	ID     string
	Schema map[string]any
}
type Registry struct{ schemas map[string]map[string]any }
type Snapshot struct {
	SchemaVersion string                    `json:"schema_version"`
	Schemas       map[string]map[string]any `json:"schemas"`
}

func Ref(id string) string { return "pinax://schema/" + id }
func Default() *Registry   { return getDefaultRegistry().clone() }

func New(definitions ...Definition) (*Registry, error) {
	r := &Registry{schemas: make(map[string]map[string]any, len(definitions))}
	for _, d := range definitions {
		id := strings.TrimSpace(d.ID)
		if !schemaIDPattern.MatchString(id) {
			return nil, fmt.Errorf("invalid schema id %q", d.ID)
		}
		if _, dup := r.schemas[id]; dup {
			return nil, fmt.Errorf("duplicate schema %q", id)
		}
		doc, ok := cloneValue(d.Schema).(map[string]any)
		if !ok || doc == nil {
			return nil, fmt.Errorf("schema %q document is required", id)
		}
		if dec, _ := doc["$schema"].(string); dec != "" && dec != Draft202012 {
			return nil, fmt.Errorf("schema %q declares unsupported dialect %q", id, dec)
		}
		if dec, _ := doc["$id"].(string); dec != "" && dec != Ref(id) {
			return nil, fmt.Errorf("schema %q declares mismatched $id %q", id, dec)
		}
		doc["$schema"], doc["$id"] = Draft202012, Ref(id)
		r.schemas[id] = doc
	}
	return r, r.Validate()
}

func (r *Registry) Lookup(id string) (map[string]any, bool) {
	if r != nil {
		if doc, ok := r.schemas[id]; ok {
			return cloneValue(doc).(map[string]any), true
		}
	}
	return nil, false
}
func (r *Registry) Has(id string) bool { _, ok := r.Lookup(id); return ok }
func (r *Registry) With(definitions ...Definition) (*Registry, error) {
	if r == nil {
		return nil, fmt.Errorf("schema registry is nil")
	}
	combined := make([]Definition, 0, len(r.schemas)+len(definitions))
	for _, id := range r.IDs() {
		combined = append(combined, Definition{id, cloneValue(r.schemas[id]).(map[string]any)})
	}
	return New(append(combined, definitions...)...)
}
func (r *Registry) Require(id string) (map[string]any, error) {
	if doc, ok := r.Lookup(id); ok {
		return doc, nil
	}
	return nil, fmt.Errorf("schema %q is not registered", id)
}
func (r *Registry) IDs() []string {
	if r == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(r.schemas))
}
func (r *Registry) Snapshot() Snapshot {
	schemas := make(map[string]map[string]any, len(r.schemas))
	for _, id := range r.IDs() {
		schemas[id] = cloneValue(r.schemas[id]).(map[string]any)
	}
	return Snapshot{RegistrySchemaV1, schemas}
}
func (r *Registry) MarshalJSON() ([]byte, error) { return json.Marshal(r.Snapshot()) }
func (r *Registry) Validate() error {
	if r == nil {
		return fmt.Errorf("schema registry is nil")
	}
	for _, id := range r.IDs() {
		doc := r.schemas[id]
		if doc["$schema"] != Draft202012 || doc["$id"] != Ref(id) {
			return fmt.Errorf("schema %q has invalid $schema or $id", id)
		}
		if err := validateNodePolicy(id, "$", doc, r.schemas); err != nil {
			return err
		}
	}
	return nil
}

func validateNodePolicy(schemaID, path string, value any, known map[string]map[string]any) error {
	switch node := value.(type) {
	case map[string]any:
		if ref, ok := node["$ref"].(string); ok {
			if !strings.HasPrefix(ref, "pinax://schema/") {
				return fmt.Errorf("schema %q has unsupported reference %q at %s", schemaID, ref, path)
			}
			if _, ok := known[strings.TrimPrefix(ref, "pinax://schema/")]; !ok {
				return fmt.Errorf("schema %q has dangling reference %q at %s", schemaID, ref, path)
			}
		}
		if _, hasProps := node["properties"]; node["type"] == "object" || hasProps {
			if _, explicit := node["additionalProperties"]; !explicit {
				return fmt.Errorf("schema %q object at %s must declare additionalProperties", schemaID, path)
			}
		}
		for _, k := range slices.Sorted(maps.Keys(node)) {
			if err := validateNodePolicy(schemaID, path+"/"+k, node[k], known); err != nil {
				return err
			}
		}
	case []any:
		for i, item := range node {
			if err := validateNodePolicy(schemaID, fmt.Sprintf("%s/%d", path, i), item, known); err != nil {
				return err
			}
		}
	case []map[string]any:
		for i, item := range node {
			if err := validateNodePolicy(schemaID, fmt.Sprintf("%s/%d", path, i), item, known); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *Registry) clone() *Registry {
	if r == nil {
		return nil
	}
	cp := &Registry{schemas: make(map[string]map[string]any, len(r.schemas))}
	for id, doc := range r.schemas {
		cp.schemas[id] = cloneValue(doc).(map[string]any)
	}
	return cp
}

func cloneValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		cp := make(map[string]any, len(t))
		for k, item := range t {
			cp[k] = cloneValue(item)
		}
		return cp
	case []any:
		cp := make([]any, len(t))
		for i, item := range t {
			cp[i] = cloneValue(item)
		}
		return cp
	case []string:
		return append([]string(nil), t...)
	case []map[string]any:
		cp := make([]map[string]any, len(t))
		for i, item := range t {
			cp[i] = cloneValue(item).(map[string]any)
		}
		return cp
	}
	return v
}
