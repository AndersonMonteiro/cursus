package spec

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func toolWith(t *testing.T, input, output any) Tool {
	t.Helper()
	return Tool{InputSchema: rawJSON(t, input), OutputSchema: rawJSON(t, output)}
}

func rawJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func orderTool(t *testing.T) Tool {
	t.Helper()
	return toolWith(t,
		object{
			"type": "object",
			"properties": object{
				"order_id": object{"type": "string", "maxLength": 16},
				"line":     object{"type": "object", "properties": object{"number": object{"type": "integer"}}, "required": []any{"number"}},
			},
			"required":             []any{"order_id"},
			"additionalProperties": false,
		},
		object{"type": "object", "properties": object{"status": object{"type": "string"}}, "required": []any{"status"}},
	)
}

func callFaults(t *testing.T, err error) []Fault {
	t.Helper()
	var verr *ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("error = %v, want a *ValidationError", err)
	}
	return verr.Faults
}

func TestCheckArgumentsAcceptsWhatTheSchemaAccepts(t *testing.T) {
	tool := orderTool(t)
	if err := tool.CheckArguments(json.RawMessage(`{"order_id":"A-1001"}`)); err != nil {
		t.Errorf("CheckArguments: %v", err)
	}
	if err := tool.CheckResult(json.RawMessage(`{"status":"shipped","extra":1}`)); err != nil {
		t.Errorf("CheckResult: %v", err)
	}
	open := toolWith(t, true, true)
	if err := open.CheckResult(json.RawMessage(`"anything"`)); err != nil {
		t.Errorf("CheckResult against the schema true: %v", err)
	}
}

func TestCheckArgumentsRefusesWithThePathOfEachFault(t *testing.T) {
	cases := []struct {
		name      string
		arguments string
		path      string
	}{
		{"a missing argument", `{}`, "/order_id"},
		{"an argument of another type", `{"order_id":7}`, "/order_id"},
		{"an argument longer than its bound", `{"order_id":"` + strings.Repeat("9", 17) + `"}`, "/order_id"},
		{"an argument the schema does not declare", `{"order_id":"A-1","to":"x@example.com"}`, "/to"},
		{"a nested fault", `{"order_id":"A-1","line":{"number":"two"}}`, "/line/number"},
		{"not an object", `["A-1"]`, ""},
		{"not JSON", `{"order_id":`, ""},
		{"two values", `{"order_id":"A-1"}{"order_id":"A-2"}`, ""},
		{"invalid UTF-8", "{\"order_id\":\"\xff\"}", ""},
		{"a repeated key", `{"order_id":"A-1","order_id":"A-2"}`, "/order_id"},
	}
	tool := orderTool(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requireFaultAt(t, callFaults(t, tool.CheckArguments(json.RawMessage(tc.arguments))), tc.path)
		})
	}
}

func TestCheckResultRefusesWhatViolatesTheOutputSchema(t *testing.T) {
	tool := orderTool(t)
	requireFaultAt(t, callFaults(t, tool.CheckResult(json.RawMessage(`{"status":404}`))), "/status")
	requireFaultAt(t, callFaults(t, tool.CheckResult(json.RawMessage(`{}`))), "/status")
	requireFaultAt(t, callFaults(t, tool.CheckResult(json.RawMessage(`<html>`))), "")
}

// A tool schema passes the metaschema at creation without being compiled
// (ADR-0003), so these reach a call.
func TestASchemaThatDoesNotCompileIsReportedAsSuch(t *testing.T) {
	cases := map[string]any{
		"a reference that does not resolve": object{"$ref": "#/$defs/missing"},
		"a pattern that does not parse":     object{"type": "string", "pattern": "("},
		"a reference to another document":   object{"$ref": "https://schemas.example.com/order.json"},
	}
	for name, schema := range cases {
		t.Run(name, func(t *testing.T) {
			var serr *SchemaError
			err := toolWith(t, schema, true).CheckArguments(json.RawMessage(`"A-1"`))
			if !errors.As(err, &serr) || serr.Schema != "input_schema" {
				t.Errorf("CheckArguments = %v, want a *SchemaError for input_schema", err)
			}
			err = toolWith(t, true, schema).CheckResult(json.RawMessage(`"A-1"`))
			if !errors.As(err, &serr) || serr.Schema != "output_schema" {
				t.Errorf("CheckResult = %v, want a *SchemaError for output_schema", err)
			}
			err = toolWith(t, true, schema).CheckSchemas()
			if !errors.As(err, &serr) || serr.Schema != "output_schema" {
				t.Errorf("CheckSchemas = %v, want a *SchemaError for output_schema", err)
			}
		})
	}
}

// An older dialect ignores the keywords beside $ref, so a schema that names
// one would accept what its properties, required, and maxLength refuse.
func TestAToolSchemaInAnotherDialectDoesNotCompile(t *testing.T) {
	beside := func(dialect any) object {
		return object{
			"$schema":     dialect,
			"$ref":        "#/definitions/any",
			"definitions": object{"any": object{}},
			"type":        "object",
			"properties":  object{"order_id": object{"type": "string", "maxLength": 16}},
			"required":    []any{"order_id"},
		}
	}
	cases := map[string]any{
		"draft-07":                 beside("http://json-schema.org/draft-07/schema#"),
		"draft-04":                 beside("http://json-schema.org/draft-04/schema#"),
		"2019-09":                  beside("https://json-schema.org/draft/2019-09/schema"),
		"the latest, unnamed":      beside("https://json-schema.org/schema"),
		"2020-12 over http":        beside("http://json-schema.org/draft/2020-12/schema"),
		"2020-12 with a fragment":  beside(Dialect + "#"),
		"a dialect of the client":  beside("https://schemas.example.com/dialect"),
		"not a string":             beside(7),
		"in a subschema":           object{"type": "object", "properties": object{"line": beside("http://json-schema.org/draft-07/schema#")}},
		"under an unknown keyword": object{"$ref": "#/shapes/0", "shapes": []any{beside("http://json-schema.org/draft-07/schema#")}},
	}
	for name, schema := range cases {
		t.Run(name, func(t *testing.T) {
			var serr *SchemaError
			if err := toolWith(t, schema, true).CheckArguments(json.RawMessage(`{}`)); !errors.As(err, &serr) || serr.Schema != "input_schema" {
				t.Errorf("CheckArguments = %v, want a *SchemaError for input_schema", err)
			}
			if err := toolWith(t, true, schema).CheckSchemas(); !errors.As(err, &serr) || serr.Schema != "output_schema" {
				t.Errorf("CheckSchemas = %v, want a *SchemaError for output_schema", err)
			}
		})
	}

	named := toolWith(t, beside(Dialect), true)
	if err := named.CheckArguments(json.RawMessage(`{"order_id":"A-1"}`)); err != nil {
		t.Errorf("a schema that names 2020-12: %v", err)
	}
	requireFaultAt(t, callFaults(t, named.CheckArguments(json.RawMessage(`{}`))), "/order_id")
	requireFaultAt(t, callFaults(t, named.CheckArguments(json.RawMessage(`{"order_id":"`+strings.Repeat("9", 17)+`"}`))), "/order_id")
}

func TestAToolSchemaReadsNoFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(path, []byte(`{"type":"string"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := toolWith(t, object{"$ref": "file://" + filepath.ToSlash(path)}, true)

	var serr *SchemaError
	if err := tool.CheckArguments(json.RawMessage(`"A-1"`)); !errors.As(err, &serr) {
		t.Fatalf("CheckArguments = %v, want a *SchemaError: the file was read", err)
	}
}

func TestReadResourcesReturnsEachReferenceInTheOrderDeclared(t *testing.T) {
	tool := orderTool(t)
	tool.Effect.Resources = []Resource{
		{Type: "order_line", Pointer: "/line/number"},
		{Type: "order", Pointer: "/order_id"},
	}
	refs, err := tool.ReadResources(json.RawMessage(`{"order_id":"A-1001","line":{"number":-12}}`))
	if err != nil {
		t.Fatalf("ReadResources: %v", err)
	}
	want := []ResourceReference{{Type: "order_line", Ref: "-12"}, {Type: "order", Ref: "A-1001"}}
	if len(refs) != 2 || refs[0] != want[0] || refs[1] != want[1] {
		t.Errorf("references = %v, want %v", refs, want)
	}

	tool.Effect.Resources = nil
	if refs, err := tool.ReadResources(json.RawMessage(`{"order_id":"A-1001"}`)); err != nil || refs != nil {
		t.Errorf("without the field: %v, %v; want none", refs, err)
	}
}

// type: integer accepts these, and no keyword of the schema bounds how an
// integer is written.
func TestReadResourcesRefusesAnIntegerItCannotStoreAsWritten(t *testing.T) {
	tool := orderTool(t)
	tool.Effect.Resources = []Resource{{Type: "order_line", Pointer: "/line/number"}}
	for name, number := range map[string]string{
		"an exponent":       "1e3",
		"a decimal point":   "12.0",
		"more than 256":     strings.Repeat("7", 257),
		"a signed overflow": "-" + strings.Repeat("7", 256),
	} {
		t.Run(name, func(t *testing.T) {
			arguments := json.RawMessage(`{"order_id":"A-1","line":{"number":` + number + `}}`)
			if err := tool.CheckArguments(arguments); err != nil {
				t.Fatalf("CheckArguments: %v", err)
			}
			refs, err := tool.ReadResources(arguments)
			requireFaultAt(t, callFaults(t, err), "/line/number")
			if refs != nil {
				t.Errorf("references = %v, want none", refs)
			}
		})
	}
	if refs, err := tool.ReadResources(json.RawMessage(`{"order_id":"A-1","line":{"number":` + strings.Repeat("7", 256) + `}}`)); err != nil || len(refs) != 1 {
		t.Errorf("256 digits: %v, %v; want one reference", refs, err)
	}
}

// These pass the input schema only when it does not hold the argument to
// what ADR-0004 asks, as the schema of a version stored before a rule may.
func TestReadResourcesRefusesAnArgumentThatHoldsNoReference(t *testing.T) {
	tool := toolWith(t, true, true)
	tool.Effect.Resources = []Resource{{Type: "order_line", Pointer: "/line/number"}}
	for name, arguments := range map[string]string{
		"an absent argument":        `{"order_id":"A-1"}`,
		"an absent parent":          `{}`,
		"a parent that is a string": `{"line":"two"}`,
		"the arguments as a list":   `["A-1"]`,
		"an object":                 `{"line":{"number":{"value":2}}}`,
		"a list":                    `{"line":{"number":[2]}}`,
		"a boolean":                 `{"line":{"number":true}}`,
		"null":                      `{"line":{"number":null}}`,
		"a string of 257 bytes":     `{"line":{"number":"` + strings.Repeat("7", 257) + `"}}`,
		"129 characters of 2 bytes": `{"line":{"number":"` + strings.Repeat("é", 129) + `"}}`,
		"65 characters of 4 bytes":  `{"line":{"number":"` + strings.Repeat("😀", 65) + `"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			refs, err := tool.ReadResources(json.RawMessage(arguments))
			requireFaultAt(t, callFaults(t, err), "/line/number")
			if refs != nil {
				t.Errorf("references = %v, want none", refs)
			}
		})
	}
	for name, arguments := range map[string]string{
		"256 bytes":                 `{"line":{"number":"` + strings.Repeat("7", 256) + `"}}`,
		"128 characters of 2 bytes": `{"line":{"number":"` + strings.Repeat("é", 128) + `"}}`,
		"an empty string":           `{"line":{"number":""}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if refs, err := tool.ReadResources(json.RawMessage(arguments)); err != nil || len(refs) != 1 {
				t.Errorf("%v, %v; want one reference", refs, err)
			}
		})
	}
}
