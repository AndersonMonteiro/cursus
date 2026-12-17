package spec

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// SchemaError reports a tool schema that does not compile. Schema is
// "input_schema" or "output_schema".
type SchemaError struct {
	Schema string
	Err    error
}

func (e *SchemaError) Error() string {
	return e.Schema + " does not compile: " + e.Err.Error()
}

func (e *SchemaError) Unwrap() error { return e.Err }

// ResourceReference is the identifier a call carried at one declared pointer.
// It is copied from arguments a model produced.
type ResourceReference struct {
	Type string
	Ref  string
}

// CheckArguments reports why arguments do not satisfy the input schema of
// the tool: a *SchemaError when the schema does not compile, a
// *ValidationError with paths into the arguments otherwise.
func (t Tool) CheckArguments(arguments json.RawMessage) error {
	return check("input_schema", t.InputSchema, arguments)
}

// CheckResult is CheckArguments for what the tool returned, against its
// output schema.
func (t Tool) CheckResult(result json.RawMessage) error {
	return check("output_schema", t.OutputSchema, result)
}

// CheckSchemas reports the first of the two schemas of the tool that does
// not compile, as a *SchemaError.
func (t Tool) CheckSchemas() error {
	if _, err := compileToolSchema("input_schema", t.InputSchema); err != nil {
		return err
	}
	_, err := compileToolSchema("output_schema", t.OutputSchema)
	return err
}

// Dialect is the only value a tool schema may give $schema, at any depth.
const Dialect = "https://json-schema.org/draft/2020-12/schema"

// dialectFaults reports every $schema key of a tool schema that names
// another dialect. The library compiles a schema under the dialect it
// names, and an older one ignores the keywords beside $ref, which the
// pointer rules of ADR-0004 read as enforced. Every key is read, since a
// reference can make a schema of any part of the document.
func dialectFaults(schema json.RawMessage) []located {
	var doc any
	if err := json.Unmarshal(schema, &doc); err != nil {
		return nil
	}
	var found []located
	var walk func(node any, location []string)
	walk = func(node any, location []string) {
		switch v := node.(type) {
		case map[string]any:
			for key, value := range v {
				at := append(slices.Clone(location), key)
				if key == "$schema" && value != Dialect {
					found = append(found, located{at, "a tool schema is written in " + Dialect + " and names no other dialect"})
					continue
				}
				walk(value, at)
			}
		case []any:
			for i, value := range v {
				walk(value, append(slices.Clone(location), strconv.Itoa(i)))
			}
		}
	}
	walk(doc, nil)
	return found
}

type noLoader struct{}

func (noLoader) Load(url string) (any, error) {
	return nil, errors.New("a tool schema refers to nothing outside itself")
}

func compileToolSchema(name string, schema json.RawMessage) (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema))
	if err != nil {
		return nil, &SchemaError{Schema: name, Err: err}
	}
	if other := dialectFaults(schema); len(other) > 0 {
		return nil, &SchemaError{Schema: name, Err: errors.New(joinFaults(sortedFaults(other)))}
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	// The default loader of the library opens file URLs, and a tool schema
	// is written by a client.
	c.UseLoader(noLoader{})
	resource := "tool:///" + name
	if err := c.AddResource(resource, doc); err != nil {
		return nil, &SchemaError{Schema: name, Err: err}
	}
	compiled, err := c.Compile(resource)
	if err != nil {
		return nil, &SchemaError{Schema: name, Err: err}
	}
	return compiled, nil
}

func check(name string, schema, value json.RawMessage) error {
	compiled, err := compileToolSchema(name, schema)
	if err != nil {
		return err
	}
	refused := func(faults ...Fault) error {
		return &ValidationError{Faults: faults}
	}

	if !utf8.Valid(value) {
		return refused(Fault{Message: "not a JSON document: invalid UTF-8"})
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(value))
	if err != nil {
		return refused(Fault{Message: "not a JSON document: " + err.Error()})
	}
	// The schema is checked against the last of two equal keys, and the tool
	// that receives these bytes may read the first.
	duplicates, err := duplicateKeys(value)
	if err != nil {
		return fmt.Errorf("scan the value for duplicate keys: %w", err)
	}
	if len(duplicates) > 0 {
		return refused(duplicates...)
	}
	if err := compiled.Validate(doc); err != nil {
		var verr *jsonschema.ValidationError
		if !errors.As(err, &verr) {
			return fmt.Errorf("validate against %s: %w", name, err)
		}
		return refused(faults(verr)...)
	}
	return nil
}

// ReadResources returns the reference at each pointer of effect.resources,
// in the order declared. It is called with arguments that CheckArguments
// accepted. A *ValidationError reports an argument that holds no reference:
// one that is absent, is neither a string nor an integer written as plain
// digits, or is longer than MaxResourceLength bytes, which maxLength does
// not bound since it counts characters.
func (t Tool) ReadResources(arguments json.RawMessage) ([]ResourceReference, error) {
	if len(t.Effect.Resources) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(arguments))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return nil, fmt.Errorf("read the arguments: %w", err)
	}

	refs := make([]ResourceReference, 0, len(t.Effect.Resources))
	var found []located
	for _, resource := range t.Effect.Resources {
		tokens, err := parsePointer(resource.Pointer)
		if err != nil {
			return nil, fmt.Errorf("resource pointer %q: %w", resource.Pointer, err)
		}
		// An argument that is absent reads as nil, like one that is null.
		value := root
		for _, tok := range tokens {
			object, _ := value.(map[string]any)
			value = object[tok]
		}
		const rule = "a resource is a string or an integer written as digits, of at most "
		ref, ok := "", false
		switch v := value.(type) {
		case string:
			ref, ok = v, true
		case json.Number:
			ref, ok = v.String(), plainInteger(v.String())
		}
		if !ok || len(ref) > MaxResourceLength {
			found = append(found, located{tokens, rule + strconv.Itoa(MaxResourceLength) + " bytes"})
			continue
		}
		refs = append(refs, ResourceReference{Type: resource.Type, Ref: ref})
	}
	if len(found) > 0 {
		return nil, &ValidationError{Faults: sortedFaults(found)}
	}
	return refs, nil
}

func plainInteger(s string) bool {
	digits := strings.TrimPrefix(s, "-")
	if digits == "" {
		return false
	}
	return !strings.ContainsFunc(digits, func(r rune) bool { return r < '0' || r > '9' })
}
