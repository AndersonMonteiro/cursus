package spec

import (
	"strings"
	"testing"
)

const resourcesPath = "/tools/lookup_order/effect/resources"

// withResource declares one resource on lookup_order, whose order_id is
// given the bound the rule asks for.
func withResource(t *testing.T, resourceType, pointer string) object {
	t.Helper()
	doc := validDocument(t)
	in(t, doc, "tools", "lookup_order", "input_schema", "properties", "order_id")["maxLength"] = 64
	in(t, doc, "tools", "lookup_order", "effect")["resources"] = []any{
		object{"type": resourceType, "pointer": pointer},
	}
	return doc
}

func TestValidateAcceptsAResource(t *testing.T) {
	cases := map[string]func(schema object){
		"a string with a maxLength":   func(object) {},
		"a string at the upper bound": func(s object) { in(t, s, "properties", "order_id")["maxLength"] = 256 },
		"an integer":                  func(s object) { in(t, s, "properties")["order_id"] = object{"type": "integer"} },
		"an integer or a bounded string": func(s object) {
			in(t, s, "properties")["order_id"] = object{"type": []any{"integer", "string"}, "maxLength": 32}
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			doc := withResource(t, "order", "/order_id")
			change(in(t, doc, "tools", "lookup_order", "input_schema"))
			if _, err := NewValidator().Validate(decoded(t, doc)); err != nil {
				t.Errorf("Validate: %v", err)
			}
		})
	}
}

func TestValidateRefusesAResourcePointer(t *testing.T) {
	cases := []struct {
		name    string
		pointer string
		change  func(t *testing.T, schema object)
		message string
	}{
		{"does not resolve", "/customer_id", nil, "not under properties"},
		{"not RFC 6901", "order_id", nil, "RFC 6901"},
		{"the arguments as a whole", "", nil, "as a whole"},
		{"an optional argument", "/order_id", func(t *testing.T, s object) {
			s["required"] = []any{}
		}, "optional"},
		{"a string without a maxLength", "/order_id", func(t *testing.T, s object) {
			delete(in(t, s, "properties", "order_id"), "maxLength")
		}, "maxLength of at most 256"},
		{"a string with a maxLength above the bound", "/order_id", func(t *testing.T, s object) {
			in(t, s, "properties", "order_id")["maxLength"] = 257
		}, "maxLength of at most 256"},
		{"an integer or a string without a maxLength", "/order_id", func(t *testing.T, s object) {
			in(t, s, "properties")["order_id"] = object{"type": []any{"integer", "string"}}
		}, "maxLength of at most 256"},
		{"a number", "/order_id", func(t *testing.T, s object) {
			in(t, s, "properties")["order_id"] = object{"type": "number"}
		}, "integer or string"},
		{"a property behind $ref", "/order_id", func(t *testing.T, s object) {
			s["$defs"] = object{"id": object{"type": "string", "maxLength": 64}}
			in(t, s, "properties")["order_id"] = object{"$ref": "#/$defs/id"}
		}, "$ref"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := withResource(t, "order", tc.pointer)
			if tc.change != nil {
				tc.change(t, in(t, doc, "tools", "lookup_order", "input_schema"))
			}
			result, err := NewValidator().Validate(decoded(t, doc))
			f := faultAt(t, validationFaults(t, result, err), resourcesPath+"/0/pointer")
			if !strings.Contains(f.Message, tc.message) {
				t.Errorf("message %q does not hold %q", f.Message, tc.message)
			}
		})
	}
}

func TestValidateRefusesAResourceType(t *testing.T) {
	for _, resourceType := range []string{"", "Order", "order-line", "1order", strings.Repeat("a", 64)} {
		t.Run(resourceType, func(t *testing.T) {
			result, err := NewValidator().Validate(decoded(t, withResource(t, resourceType, "/order_id")))
			faultAt(t, validationFaults(t, result, err), resourcesPath+"/0/type")
		})
	}
}

func TestValidateReportsTheIndexOfAFaultyResource(t *testing.T) {
	doc := withResource(t, "order", "/order_id")
	in(t, doc, "tools", "lookup_order", "effect")["resources"] = []any{
		object{"type": "order", "pointer": "/order_id"},
		object{"type": "Customer", "pointer": "/customer_id"},
	}
	result, err := NewValidator().Validate(decoded(t, doc))
	faults := validationFaults(t, result, err)
	if len(faults) != 2 {
		t.Fatalf("faults = %v, want two", faults)
	}
	faultAt(t, faults, resourcesPath+"/1/pointer")
	faultAt(t, faults, resourcesPath+"/1/type")
}

func TestDecodeRefusesAMalformedResourceList(t *testing.T) {
	cases := []struct {
		name      string
		resources any
		path      string
	}{
		{"an empty list", []any{}, resourcesPath},
		{"not a list", object{"type": "order", "pointer": "/order_id"}, resourcesPath},
		{"an entry without a pointer", []any{object{"type": "order"}}, resourcesPath + "/0/pointer"},
		{"an entry without a type", []any{object{"pointer": "/order_id"}}, resourcesPath + "/0/type"},
		{"an entry with an unknown field", []any{object{"type": "order", "pointer": "/order_id", "from": "result"}}, resourcesPath + "/0/from"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := validDocument(t)
			in(t, doc, "tools", "lookup_order", "effect")["resources"] = tc.resources
			requireFaultAt(t, faultsOf(t, encode(t, doc)), tc.path)
		})
	}
}

func TestHashIsUnchangedByTheResourcesField(t *testing.T) {
	without := validDocument(t)
	if got := hashOf(t, encode(t, without)); got != validHash {
		t.Fatalf("hash of a spec without the field = %s, want %s", got, validHash)
	}

	with := validDocument(t)
	in(t, with, "tools", "lookup_order", "effect")["resources"] = []any{object{"type": "order", "pointer": "/order_id"}}
	declared := hashOf(t, encode(t, with))
	if declared == validHash {
		t.Errorf("a spec that declares a resource has the hash of one that does not")
	}

	// The list is ordered, so the same entries in another order are another version.
	in(t, with, "tools", "lookup_order", "effect")["resources"] = []any{
		object{"type": "order", "pointer": "/order_id"}, object{"type": "customer", "pointer": "/order_id"},
	}
	first := hashOf(t, encode(t, with))
	in(t, with, "tools", "lookup_order", "effect")["resources"] = []any{
		object{"type": "customer", "pointer": "/order_id"}, object{"type": "order", "pointer": "/order_id"},
	}
	if second := hashOf(t, encode(t, with)); second == first || second == declared {
		t.Errorf("the order of the list did not change the hash")
	}
}

func TestValidateRefusesAToolSchemaThatNamesAnotherDialect(t *testing.T) {
	cases := []struct {
		name   string
		schema string
		change func(t *testing.T, schema object)
		path   string
	}{
		{"draft-07 at the root of the input schema", "input_schema", func(t *testing.T, s object) {
			s["$schema"] = "http://json-schema.org/draft-07/schema#"
		}, "/tools/lookup_order/input_schema/$schema"},
		{"draft-07 at the root of the output schema", "output_schema", func(t *testing.T, s object) {
			s["$schema"] = "http://json-schema.org/draft-07/schema#"
		}, "/tools/lookup_order/output_schema/$schema"},
		{"2019-09 in a property", "input_schema", func(t *testing.T, s object) {
			in(t, s, "properties", "order_id")["$schema"] = "https://json-schema.org/draft/2019-09/schema"
		}, "/tools/lookup_order/input_schema/properties/order_id/$schema"},
		{"2020-12 written with a fragment", "input_schema", func(t *testing.T, s object) {
			s["$schema"] = Dialect + "#"
		}, "/tools/lookup_order/input_schema/$schema"},
		{"under a keyword the dialect does not define", "input_schema", func(t *testing.T, s object) {
			s["definitions"] = object{"id": object{"$schema": "http://json-schema.org/draft-04/schema#"}}
		}, "/tools/lookup_order/input_schema/definitions/id/$schema"},
		{"in an item of a list", "output_schema", func(t *testing.T, s object) {
			s["allOf"] = []any{object{}, object{"$schema": "http://json-schema.org/draft-07/schema#"}}
		}, "/tools/lookup_order/output_schema/allOf/1/$schema"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := validDocument(t)
			tc.change(t, in(t, doc, "tools", "lookup_order", tc.schema))
			result, err := NewValidator().Validate(decoded(t, doc))
			faults := validationFaults(t, result, err)
			if len(faults) != 1 {
				t.Errorf("faults = %v, want one", faults)
			}
			faultAt(t, faults, tc.path)
		})
	}

	doc := validDocument(t)
	in(t, doc, "tools", "lookup_order", "input_schema")["$schema"] = Dialect
	in(t, doc, "tools", "lookup_order", "output_schema")["$schema"] = Dialect
	if _, err := NewValidator().Validate(decoded(t, doc)); err != nil {
		t.Errorf("a tool schema that names 2020-12: %v", err)
	}
}

// The case the rule exists for: under draft-07 the pointer rule would read
// properties, required, and maxLength that the compiled schema ignores.
func TestValidateRefusesAResourceDeclaredUnderAnOlderDialect(t *testing.T) {
	doc := withResource(t, "order", "/order_id")
	schema := in(t, doc, "tools", "lookup_order", "input_schema")
	schema["$schema"] = "http://json-schema.org/draft-07/schema#"
	schema["$ref"] = "#/definitions/any"
	schema["definitions"] = object{"any": object{}}
	result, err := NewValidator().Validate(decoded(t, doc))
	faultAt(t, validationFaults(t, result, err), "/tools/lookup_order/input_schema/$schema")
}
