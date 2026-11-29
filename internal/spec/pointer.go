package spec

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Keywords through which a property could be declared outside properties.
var indirections = []string{"$ref", "$dynamicRef", "allOf", "anyOf", "oneOf", "not", "if"}

// parsePointer reads an RFC 6901 JSON Pointer into its reference tokens.
func parsePointer(p string) ([]string, error) {
	if p == "" {
		return nil, nil
	}
	if !strings.HasPrefix(p, "/") {
		return nil, errors.New("is not an RFC 6901 JSON Pointer: it must be empty or start with /")
	}
	tokens := strings.Split(p[1:], "/")
	for i, tok := range tokens {
		for j := 0; j < len(tok); j++ {
			if tok[j] == '~' && (j+1 == len(tok) || (tok[j+1] != '0' && tok[j+1] != '1')) {
				return nil, errors.New("is not an RFC 6901 JSON Pointer: ~ must be followed by 0 or 1")
			}
		}
		// ~1 first, as the RFC orders it, so ~01 reads as ~1 and not as /.
		tokens[i] = strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~")
	}
	return tokens, nil
}

// resolveQuantity reports why p does not name a numeric argument that every
// call carries, or nil. It walks properties only, as ADR-0004 states.
func resolveQuantity(p string, inputSchema json.RawMessage) error {
	tokens, err := parsePointer(p)
	if err != nil {
		return err
	}
	var node any
	if err := json.Unmarshal(inputSchema, &node); err != nil {
		return fmt.Errorf("the input schema cannot be read: %w", err)
	}

	for i, tok := range tokens {
		at := "the input schema"
		if i > 0 {
			at = "the schema of " + pointer(tokens[:i])
		}
		schema, ok := node.(map[string]any)
		if !ok {
			return fmt.Errorf("%s is a boolean schema and declares no property", at)
		}
		properties, _ := schema["properties"].(map[string]any)
		next, ok := properties[tok]
		if !ok {
			if through := carried(schema); len(through) > 0 {
				return fmt.Errorf("%q is not under properties of %s, and a pointer is not resolved through %s",
					tok, at, strings.Join(through, ", "))
			}
			return fmt.Errorf("%q is not under properties of %s", tok, at)
		}
		// required binds only a value that is an object.
		if schema["type"] != "object" {
			return fmt.Errorf("%s does not state type object, so %q may be absent from a call", at, tok)
		}
		required, _ := schema["required"].([]any)
		if !slices.Contains(required, any(tok)) {
			return fmt.Errorf("%q is optional in %s, and a quantity must be present in every call", tok, at)
		}
		node = next
	}

	leaf, _ := node.(map[string]any)
	if !numeric(leaf["type"]) {
		if through := carried(leaf); len(through) > 0 {
			return fmt.Errorf("reaches a property whose type is not stated beside %s; it must be integer or number",
				strings.Join(through, ", "))
		}
		return errors.New("reaches a property whose type is not integer or number")
	}
	return nil
}

func carried(schema map[string]any) []string {
	var found []string
	for _, keyword := range indirections {
		if _, ok := schema[keyword]; ok {
			found = append(found, keyword)
		}
	}
	return found
}

func numeric(typ any) bool {
	isNumeric := func(v any) bool { return v == "integer" || v == "number" }
	if list, ok := typ.([]any); ok {
		return len(list) > 0 && !slices.ContainsFunc(list, func(v any) bool { return !isNumeric(v) })
	}
	return isNumeric(typ)
}
