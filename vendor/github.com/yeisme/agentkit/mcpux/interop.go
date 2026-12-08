package mcpux

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolNamePattern defines the strict cross-host MCP tool name regex:
// lowercase ASCII letters, digits, and underscores, starting with a lowercase letter, max 64 chars.
const ToolNamePattern = `^[a-z][a-z0-9_]{0,63}$`

var (
	toolNameRe       = regexp.MustCompile(ToolNamePattern)
	nonToolCharsRe   = regexp.MustCompile(`[^a-z0-9_]+`)
	multiUnderscore  = regexp.MustCompile(`_+`)
	forbiddenKeywords = []string{"$ref", "$defs", "anyOf", "oneOf"}
)

// ViolationKind categorizes an MCP interoperability violation.
type ViolationKind string

const (
	ViolationInvalidToolName   ViolationKind = "invalid_tool_name"
	ViolationDuplicateToolName ViolationKind = "duplicate_tool_name"
	ViolationInvalidSchema     ViolationKind = "invalid_input_schema"
	ViolationTypeArray         ViolationKind = "type_array_forbidden"
	ViolationForbiddenKeyword  ViolationKind = "forbidden_schema_keyword"
)

// Violation describes a single actionable MCP interoperability violation.
type Violation struct {
	ToolName string        `json:"tool_name"`
	Path     string        `json:"path"`
	Kind     ViolationKind `json:"kind"`
	Keyword  string        `json:"keyword,omitempty"`
	Message  string        `json:"message"`
	FixHint  string        `json:"fix_hint"`
}

// String renders Violation in a concise, actionable single-line format.
func (v Violation) String() string {
	tool := v.ToolName
	if tool == "" {
		tool = "<unnamed>"
	}
	if v.FixHint != "" {
		return fmt.Sprintf("%s (%s) [%s]: %s — fix: %s", tool, v.Path, v.Kind, v.Message, v.FixHint)
	}
	return fmt.Sprintf("%s (%s) [%s]: %s", tool, v.Path, v.Kind, v.Message)
}

// ToolSpec is a minimal tool descriptor for callers that do not construct *mcp.Tool values directly.
type ToolSpec struct {
	Name        string `json:"name"`
	InputSchema any    `json:"inputSchema"`
}

// IsValidToolName reports whether name satisfies ^[a-z][a-z0-9_]{0,63}$.
func IsValidToolName(name string) bool {
	return toolNameRe.MatchString(name)
}

// ValidateToolName validates a single MCP tool name and returns an actionable error if invalid.
func ValidateToolName(name string) error {
	if IsValidToolName(name) {
		return nil
	}
	suggestion := SuggestToolName(name)
	if suggestion != "" && suggestion != name {
		return fmt.Errorf("invalid MCP tool name %q: must match %s (suggested: %q)", name, ToolNamePattern, suggestion)
	}
	return fmt.Errorf("invalid MCP tool name %q: must match %s", name, ToolNamePattern)
}

// SuggestToolName derives a best-effort compliant snake_case tool name suggestion from raw.
func SuggestToolName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = nonToolCharsRe.ReplaceAllString(s, "_")
	s = multiUnderscore.ReplaceAllString(s, "_")
	s = strings.Trim(s, "_")
	if s == "" {
		return ""
	}
	if s[0] < 'a' || s[0] > 'z' {
		s = "tool_" + s
	}
	if len(s) > 64 {
		s = strings.TrimRight(s[:64], "_")
	}
	if !IsValidToolName(s) {
		return ""
	}
	return s
}

// ValidateTools validates a slice of MCP tools against Yeisme cross-host interoperability rules:
//   - tool.Name must match ^[a-z][a-z0-9_]{0,63}$ and be unique in the catalog;
//   - tool.InputSchema must not contain JSON Schema type arrays (e.g. ["null","integer"]),
//     $ref, $defs, anyOf, or oneOf at any nesting depth.
func ValidateTools(tools []*mcp.Tool) []Violation {
	specs := make([]ToolSpec, 0, len(tools))
	var violations []Violation
	for i, t := range tools {
		if t == nil {
			violations = append(violations, Violation{
				ToolName: fmt.Sprintf("<index:%d>", i),
				Path:     fmt.Sprintf("$.tools[%d]", i),
				Kind:     ViolationInvalidToolName,
				Message:  "tool entry is nil",
				FixHint:  "Remove nil tool entries before advertising tools/list",
			})
			continue
		}
		specs = append(specs, ToolSpec{
			Name:        t.Name,
			InputSchema: t.InputSchema,
		})
	}
	violations = append(violations, ValidateToolSpecs(specs)...)
	return violations
}

// ValidateTool validates a single *mcp.Tool.
func ValidateTool(tool *mcp.Tool) []Violation {
	return ValidateTools([]*mcp.Tool{tool})
}

// ValidateToolSpecs validates a slice of ToolSpec descriptors.
func ValidateToolSpecs(specs []ToolSpec) []Violation {
	var violations []Violation
	seen := make(map[string]int, len(specs))

	for i, spec := range specs {
		name := spec.Name
		if !IsValidToolName(name) {
			hint := fmt.Sprintf("Rename tool to pure lowercase snake_case matching %s", ToolNamePattern)
			if sug := SuggestToolName(name); sug != "" && sug != name {
				if strings.Contains(name, ".") {
					hint = fmt.Sprintf("Rename to %q in tools/list and keep %q only as a fail-closed tools/call compatibility alias", sug, name)
				} else {
					hint = fmt.Sprintf("Rename to %q (must match %s)", sug, ToolNamePattern)
				}
			}
			violations = append(violations, Violation{
				ToolName: name,
				Path:     "$.name",
				Kind:     ViolationInvalidToolName,
				Message:  fmt.Sprintf("tool name %q does not match %s", name, ToolNamePattern),
				FixHint:  hint,
			})
		} else {
			if firstIdx, dup := seen[name]; dup {
				violations = append(violations, Violation{
					ToolName: name,
					Path:     "$.name",
					Kind:     ViolationDuplicateToolName,
					Message:  fmt.Sprintf("duplicate tool name %q (already registered at index %d)", name, firstIdx),
					FixHint:  "Ensure every advertised tool in tools/list has a unique canonical snake_case name",
				})
			} else {
				seen[name] = i
			}
		}

		if spec.InputSchema != nil {
			violations = append(violations, ValidateInputSchema(name, spec.InputSchema)...)
		}
	}

	return violations
}

// ValidateInputSchema recursively inspects a tool's inputSchema (map[string]any, *jsonschema.Schema,
// json.RawMessage, []byte, or any JSON-marshalable value) for cross-host incompatibilities.
func ValidateInputSchema(toolName string, schema any) []Violation {
	if schema == nil {
		return nil
	}
	normalized, err := normalizeSchemaValue(schema)
	if err != nil {
		return []Violation{{
			ToolName: toolName,
			Path:     "$.inputSchema",
			Kind:     ViolationInvalidSchema,
			Message:  fmt.Sprintf("failed to decode inputSchema JSON: %v", err),
			FixHint:  "Provide a valid JSON Schema object for inputSchema",
		}}
	}
	if normalized == nil {
		return nil
	}
	obj, ok := normalized.(map[string]any)
	if !ok {
		return []Violation{{
			ToolName: toolName,
			Path:     "$.inputSchema",
			Kind:     ViolationInvalidSchema,
			Message:  fmt.Sprintf("inputSchema must be a JSON object, got %T", normalized),
			FixHint:  "Use a JSON Schema object with top-level {\"type\": \"object\", \"properties\": {...}}",
		}}
	}

	var violations []Violation
	walkSchemaNode(toolName, "$.inputSchema", obj, &violations)
	return violations
}

// ValidateRawToolList parses either a JSON object `{"tools": [...]}` or a JSON array `[...]`
// and validates every tool in it.
func ValidateRawToolList(rawJSON []byte) ([]Violation, error) {
	trimmed := bytes.TrimSpace(rawJSON)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("mcpux: empty tools/list JSON payload")
	}

	var specs []ToolSpec
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &specs); err != nil {
			return nil, fmt.Errorf("mcpux: decode tool list array: %w", err)
		}
		return ValidateToolSpecs(specs), nil
	}

	var envelope struct {
		Tools  []ToolSpec `json:"tools"`
		Result *struct {
			Tools []ToolSpec `json:"tools"`
		} `json:"result,omitempty"`
	}
	if err := json.Unmarshal(trimmed, &envelope); err != nil {
		return nil, fmt.Errorf("mcpux: decode tools/list object: %w", err)
	}
	if envelope.Result != nil && len(envelope.Tools) == 0 {
		specs = envelope.Result.Tools
	} else {
		specs = envelope.Tools
	}
	return ValidateToolSpecs(specs), nil
}

// ValidateToolCatalog connects an in-memory MCP client to srv, invokes tools/list,
// and validates every advertised tool against cross-host interoperability rules.
func ValidateToolCatalog(ctx context.Context, srv *mcp.Server) ([]Violation, error) {
	if srv == nil {
		return nil, fmt.Errorf("mcpux: mcp server is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	ct, st := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		return nil, fmt.Errorf("mcpux: connect server transport: %w", err)
	}
	defer ss.Close()

	cli := mcp.NewClient(&mcp.Implementation{Name: "mcpux-interop-validator", Version: "1.0.0"}, nil)
	cs, err := cli.Connect(ctx, ct, nil)
	if err != nil {
		return nil, fmt.Errorf("mcpux: connect client transport: %w", err)
	}
	defer cs.Close()

	if cs.InitializeResult().Capabilities.Tools == nil {
		return nil, nil
	}

	var allTools []*mcp.Tool
	var cursor string
	for {
		var params *mcp.ListToolsParams
		if cursor != "" {
			params = &mcp.ListToolsParams{Cursor: cursor}
		}
		res, err := cs.ListTools(ctx, params)
		if err != nil {
			return nil, fmt.Errorf("mcpux: list tools: %w", err)
		}
		allTools = append(allTools, res.Tools...)
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	return ValidateTools(allTools), nil
}

// FormatViolations returns nil when violations is empty, or a formatted multi-line error describing all violations.
func FormatViolations(violations []Violation) error {
	if len(violations) == 0 {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "mcpux: found %d MCP interoperability violation(s):", len(violations))
	for _, v := range violations {
		b.WriteString("\n  - ")
		b.WriteString(v.String())
	}
	return fmt.Errorf("%s", b.String())
}

func normalizeSchemaValue(schema any) (any, error) {
	var raw []byte
	switch v := schema.(type) {
	case json.RawMessage:
		raw = v
	case []byte:
		raw = v
	case string:
		raw = []byte(v)
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		raw = b
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var out any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func walkSchemaNode(toolName, nodePath string, node map[string]any, violations *[]Violation) {
	// 1. Check forbidden scalar/type-array constructs on this schema node.
	if rawType, hasType := node["type"]; hasType {
		if arr, isArr := rawType.([]any); isArr {
			types := make([]string, 0, len(arr))
			nonNull := ""
			for _, elem := range arr {
				s := fmt.Sprint(elem)
				types = append(types, s)
				if s != "null" && nonNull == "" {
					nonNull = s
				}
			}
			fixHint := `Replace array "type" with a scalar JSON Schema type and omit the field from "required" to express optionality`
			if nonNull != "" {
				fixHint = fmt.Sprintf(`Replace "type": %v with scalar "type": %q and omit the field from "required" (avoid pointer fields in Go reflection schemas)`, types, nonNull)
			}
			*violations = append(*violations, Violation{
				ToolName: toolName,
				Path:     nodePath + ".type",
				Kind:     ViolationTypeArray,
				Keyword:  "type",
				Message:  fmt.Sprintf(`"type" must be a scalar string, not array %v`, types),
				FixHint:  fixHint,
			})
		}
	}

	for _, kw := range forbiddenKeywords {
		if _, exists := node[kw]; exists {
			*violations = append(*violations, Violation{
				ToolName: toolName,
				Path:     nodePath + "." + kw,
				Kind:     ViolationForbiddenKeyword,
				Keyword:  kw,
				Message:  fmt.Sprintf("forbidden JSON Schema keyword %q breaks OpenAPI 3.0 / multi-host MCP converters", kw),
				FixHint:  forbiddenKeywordHint(kw),
			})
		}
	}

	// 2. Recurse deterministically into nested schema locations without misinterpreting
	// property names under "properties" or literal values under "enum"/"default".
	keys := make([]string, 0, len(node))
	for k := range node {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		val := node[k]
		switch k {
		case "properties", "patternProperties", "dependentSchemas", "definitions", "$defs":
			if m, ok := val.(map[string]any); ok {
				walkSchemaMap(toolName, nodePath+"."+k, m, violations)
			}
		case "dependencies":
			// Draft-07 dependencies values can be either []string or a schema object.
			if m, ok := val.(map[string]any); ok {
				walkSchemaMap(toolName, nodePath+"."+k, m, violations)
			}
		case "items", "additionalProperties", "additionalItems", "contains", "not", "if", "then", "else", "propertyNames", "contentSchema":
			switch sub := val.(type) {
			case map[string]any:
				walkSchemaNode(toolName, nodePath+"."+k, sub, violations)
			case []any:
				walkSchemaSlice(toolName, nodePath+"."+k, sub, violations)
			}
		case "allOf", "anyOf", "oneOf", "prefixItems":
			if arr, ok := val.([]any); ok {
				walkSchemaSlice(toolName, nodePath+"."+k, arr, violations)
			}
		}
	}
}

func walkSchemaMap(toolName, basePath string, m map[string]any, violations *[]Violation) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if sub, ok := m[k].(map[string]any); ok {
			walkSchemaNode(toolName, basePath+"."+k, sub, violations)
		}
	}
}

func walkSchemaSlice(toolName, basePath string, items []any, violations *[]Violation) {
	for i, item := range items {
		if sub, ok := item.(map[string]any); ok {
			walkSchemaNode(toolName, fmt.Sprintf("%s[%d]", basePath, i), sub, violations)
		}
	}
}

func forbiddenKeywordHint(kw string) string {
	switch kw {
	case "$ref", "$defs":
		return "Inline nested object schemas directly instead of using $ref/$defs"
	case "anyOf", "oneOf":
		return "Flatten union schemas into a single scalar/object schema with explicit enum or optional fields instead of anyOf/oneOf"
	default:
		return fmt.Sprintf("Remove unsupported keyword %q from inputSchema", kw)
	}
}
