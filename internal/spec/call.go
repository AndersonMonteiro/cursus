package spec

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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

type noLoader struct{}

func (noLoader) Load(url string) (any, error) {
	return nil, errors.New("a tool schema refers to nothing outside itself")
}

func compileToolSchema(name string, schema json.RawMessage) (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema))
	if err != nil {
		return nil, &SchemaError{Schema: name, Err: err}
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
// accepted. A *ValidationError reports an integer that is not written as
// plain digits or is longer than MaxResourceLength, which the input schema
// cannot bound.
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
		value := root
		for _, tok := range tokens {
			object, _ := value.(map[string]any)
			next, ok := object[tok]
			if !ok {
				return nil, fmt.Errorf("resource pointer %q reaches nothing in the arguments", resource.Pointer)
			}
			value = next
		}
		switch v := value.(type) {
		case string:
			refs = append(refs, ResourceReference{Type: resource.Type, Ref: v})
		case json.Number:
			if !plainInteger(v.String()) {
				found = append(found, located{tokens, "a resource is an integer written as digits, at most " +
					strconv.Itoa(MaxResourceLength) + " characters"})
				continue
			}
			refs = append(refs, ResourceReference{Type: resource.Type, Ref: v.String()})
		default:
			return nil, fmt.Errorf("resource pointer %q reaches neither a string nor an integer", resource.Pointer)
		}
	}
	if len(found) > 0 {
		return nil, &ValidationError{Faults: sortedFaults(found)}
	}
	return refs, nil
}

func plainInteger(s string) bool {
	digits := strings.TrimPrefix(s, "-")
	if digits == "" || len(s) > MaxResourceLength {
		return false
	}
	return !strings.ContainsFunc(digits, func(r rune) bool { return r < '0' || r > '9' })
}
