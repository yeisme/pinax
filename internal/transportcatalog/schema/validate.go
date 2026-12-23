package schema

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

func ValidatePayload(registry *Registry, schemaID string, value any) error {
	doc, ok := registry.Lookup(schemaID)
	if !ok {
		return fmt.Errorf("schema %q is not registered", schemaID)
	}
	return validateValue(registry, doc, value, "$")
}

func ValidateDocument(schemaDoc map[string]any, value any) error {
	return validateValue(nil, schemaDoc, value, "$")
}

func validateValue(registry *Registry, rawSchema, value any, path string) error {
	node, ok := rawSchema.(map[string]any)
	if !ok || len(node) == 0 {
		return nil
	}
	if ref, ok := node["$ref"].(string); ok {
		resolved, found := registry.Lookup(strings.TrimPrefix(ref, "pinax://schema/"))
		if !found {
			return fmt.Errorf("%s: dangling reference %q", path, ref)
		}
		return validateValue(registry, resolved, value, path)
	}
	if branches, present := node["oneOf"]; present {
		choices, ok := branches.([]any)
		if !ok || len(choices) == 0 {
			return fmt.Errorf("%s: invalid oneOf schema", path)
		}
		matches := 0
		for _, c := range choices {
			if _, ok := c.(map[string]any); !ok {
				return fmt.Errorf("%s: invalid oneOf branch", path)
			}
			if validateValue(registry, c, value, path) == nil {
				matches++
			}
		}
		if matches != 1 {
			return fmt.Errorf("%s: oneOf matched %d branches, expected one", path, matches)
		}
	}
	if allowed := stringList(node["enum"]); allowed != nil && !slices.ContainsFunc(allowed, func(c any) bool { return reflect.DeepEqual(value, c) }) {
		return fmt.Errorf("%s: %v is not one of %v", path, value, allowed)
	}
	if expected, ok := node["const"]; ok && !constEqual(expected, value) {
		return fmt.Errorf("%s: %v != const %v", path, value, expected)
	}
	if declared, ok := node["type"]; ok {
		if err := validateType(declared, value, path); err != nil {
			return err
		}
	}
	if pat, ok := node["pattern"].(string); ok && pat != "" {
		if text, isStr := value.(string); isStr {
			if re, err := regexp.Compile(pat); err != nil || !re.MatchString(text) {
				return fmt.Errorf("%s: %q does not match %q", path, text, pat)
			}
		}
	}
	if num, isNum := asFloat(value); isNum {
		for _, chk := range []struct {
			k  string
			ok func(float64, float64) bool
		}{
			{"minimum", func(n, b float64) bool { return n >= b }},
			{"maximum", func(n, b float64) bool { return n <= b }},
			{"exclusiveMinimum", func(n, b float64) bool { return n > b }},
			{"exclusiveMaximum", func(n, b float64) bool { return n < b }},
		} {
			if b, ok := asFloat(node[chk.k]); ok && !chk.ok(num, b) {
				return fmt.Errorf("%s: violates %s %v", path, chk.k, b)
			}
		}
		return nil
	}
	switch t := value.(type) {
	case string:
		n := float64(len([]rune(t)))
		if b, ok := asFloat(node["minLength"]); ok && n < b {
			return fmt.Errorf("%s: shorter than minLength %v", path, b)
		}
		if b, ok := asFloat(node["maxLength"]); ok && n > b {
			return fmt.Errorf("%s: longer than maxLength %v", path, b)
		}
	case []any:
		if b, ok := asFloat(node["maxItems"]); ok && float64(len(t)) > b {
			return fmt.Errorf("%s: more than maxItems %v", path, b)
		}
		if b, ok := asFloat(node["minItems"]); ok && float64(len(t)) < b {
			return fmt.Errorf("%s: fewer than minItems %v", path, b)
		}
		if unique, _ := node["uniqueItems"].(bool); unique {
			seen := make(map[string]struct{}, len(t))
			for _, item := range t {
				k, _ := json.Marshal(item)
				if _, dup := seen[string(k)]; dup {
					return fmt.Errorf("%s: items are not unique", path)
				}
				seen[string(k)] = struct{}{}
			}
		}
		if items, ok := node["items"].(map[string]any); ok {
			for i, item := range t {
				if err := validateValue(registry, items, item, fmt.Sprintf("%s/%d", path, i)); err != nil {
					return err
				}
			}
		}
	case map[string]any:
		props, _ := node["properties"].(map[string]any)
		for _, raw := range stringList(node["required"]) {
			if name, _ := raw.(string); name != "" {
				if _, present := t[name]; !present {
					return fmt.Errorf("%s: missing required property %q", path, name)
				}
			}
		}
		for k, prop := range props {
			if child, present := t[k]; present {
				if err := validateValue(registry, prop, child, path+"/"+k); err != nil {
					return err
				}
			}
		}
		switch add := node["additionalProperties"].(type) {
		case bool:
			if !add {
				for k := range t {
					if _, known := props[k]; !known {
						return fmt.Errorf("%s: unknown property %q", path, k)
					}
				}
			}
		case map[string]any:
			for k, child := range t {
				if _, known := props[k]; !known {
					if err := validateValue(registry, add, child, path+"/"+k); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func validateType(declared, value any, path string) error {
	var allowed []string
	if s, ok := declared.(string); ok && s != "" {
		allowed = []string{s}
	} else if list, ok := declared.([]any); ok {
		for _, raw := range list {
			if name, ok := raw.(string); ok {
				allowed = append(allowed, name)
			}
		}
	}
	actual := jsonTypeOf(value)
	if len(allowed) == 0 || slices.Contains(allowed, actual) || (actual == "integer" && slices.Contains(allowed, "number")) {
		return nil
	}
	return fmt.Errorf("%s: %s is not of type %v", path, actual, declared)
}

func jsonTypeOf(v any) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case int, int64:
		return "integer"
	case float64:
		if !math.IsNaN(t) && t == math.Trunc(t) {
			return "integer"
		}
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return "unknown"
}

func asFloat(v any) (float64, bool) {
	switch t := v.(type) {
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case float64:
		return t, true
	}
	return 0, false
}

func stringList(v any) []any {
	switch t := v.(type) {
	case []string:
		out := make([]any, len(t))
		for i, s := range t {
			out[i] = s
		}
		return out
	case []any:
		return t
	}
	return nil
}

func constEqual(expected, actual any) bool {
	if e, ok := asFloat(expected); ok {
		a, ok := asFloat(actual)
		return ok && e == a
	}
	return reflect.DeepEqual(expected, actual)
}
