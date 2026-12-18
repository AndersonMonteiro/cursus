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

// argument is what a pointer of a sensitive effect has to reach.
type argument struct {
	noun  string
	types []string
	// When above zero, a string must state a maxLength of at most this.
	maxLength int
}

// MaxResourceLength bounds a resource reference: the maxLength a string
// argument must state, and the bytes of the reference a call carries.
const MaxResourceLength = 256

var (
	quantityArgument = argument{noun: "a quantity", types: []string{"integer", "number"}}
	unitArgument     = argument{noun: "a unit", types: []string{"string"}}
	resourceArgument = argument{noun: "a resource", types: []string{"integer", "string"}, maxLength: MaxResourceLength}
)

// resolveArgument reports why p does not name an argument of the wanted type
// that every call carries, or nil. It walks properties only, as ADR-0004
// states.
func resolveArgument(p string, inputSchema json.RawMessage, want argument) error {
	tokens, err := parsePointer(p)
	if err != nil {
		return err
	}
	if len(tokens) == 0 {
		return errors.New("names the arguments as a whole; it must name one argument")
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
			return fmt.Errorf("%q is optional in %s, and %s must be present in every call", tok, at, want.noun)
		}
		node = next
	}

	leaf, _ := node.(map[string]any)
	if !statesOnly(leaf["type"], want.types) {
		types := strings.Join(want.types, " or ")
		if through := carried(leaf); len(through) > 0 {
			return fmt.Errorf("reaches a property whose type is not stated beside %s; it must be %s",
				strings.Join(through, ", "), types)
		}
		return fmt.Errorf("reaches a property whose type is not %s", types)
	}
	if want.maxLength > 0 && !statesOnly(leaf["type"], []string{"integer"}) {
		if limit, ok := leaf["maxLength"].(float64); !ok || limit < 0 || limit > float64(want.maxLength) {
			return fmt.Errorf("reaches a string that states no maxLength of at most %d", want.maxLength)
		}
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

func statesOnly(typ any, allowed []string) bool {
	isAllowed := func(v any) bool {
		name, ok := v.(string)
		return ok && slices.Contains(allowed, name)
	}
	if list, ok := typ.([]any); ok {
		return len(list) > 0 && !slices.ContainsFunc(list, func(v any) bool { return !isAllowed(v) })
	}
	return isAllowed(typ)
}
