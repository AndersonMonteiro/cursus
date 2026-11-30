package spec

import (
	"strings"
	"testing"
)

const quantityPath = "/tools/refund_order/effect/sensitive/quantity"

func TestValidateRefusesAQuantityPointer(t *testing.T) {
	nested := func() object {
		return object{
			"type": "object",
			"properties": object{
				"order_id": object{"type": "string"},
				"payment": object{
					"type":       "object",
					"properties": object{"amount": object{"type": "integer"}, "note": object{"type": "string"}},
					"required":   []any{"amount"},
				},
			},
			"required": []any{"order_id", "payment"},
		}
	}
	cases := []struct {
		name     string
		schema   func() any
		quantity string
		message  string
	}{
		// Not RFC 6901.
		{"no leading slash", nil, "amount", "RFC 6901"},
		{"a URI fragment", nil, "#/amount", "RFC 6901"},
		{"a dotted path", nil, "$.amount", "RFC 6901"},
		{"a tilde without 0 or 1", nil, "/amount~", "RFC 6901"},
		{"a tilde followed by another digit", nil, "/a~2mount", "RFC 6901"},

		// Through $ref or a combinator.
		{"property declared behind $ref", func() any {
			s := nested()
			s["properties"].(object)["payment"] = object{"$ref": "#/$defs/payment"}
			s["$defs"] = object{"payment": nested()["properties"].(object)["payment"]}
			return s
		}, "/payment/amount", "$ref"},
		{"root that is a $ref", func() any {
			return object{"$ref": "#/$defs/args", "$defs": object{"args": nested()}}
		}, "/payment/amount", "$ref"},
		{"property declared under oneOf", func() any {
			return object{
				"type": "object",
				"oneOf": []any{object{
					"properties": object{"amount": object{"type": "integer"}},
					"required":   []any{"amount"},
				}},
			}
		}, "/amount", "oneOf"},
		{"property declared under allOf, one level down", func() any {
			s := nested()
			s["properties"].(object)["payment"] = object{"allOf": []any{nested()["properties"].(object)["payment"]}}
			return s
		}, "/payment/amount", "allOf"},
		{"property declared under anyOf", func() any {
			return object{"anyOf": []any{nested()}}
		}, "/payment/amount", "anyOf"},
		{"type stated behind $ref at the leaf", func() any {
			s := nested()
			s["properties"].(object)["payment"].(object)["properties"].(object)["amount"] = object{"$ref": "#/$defs/money"}
			s["$defs"] = object{"money": object{"type": "integer"}}
			return s
		}, "/payment/amount", "$ref"},
		{"type stated under oneOf at the leaf", func() any {
			s := nested()
			s["properties"].(object)["payment"].(object)["properties"].(object)["amount"] = object{
				"oneOf": []any{object{"type": "integer"}, object{"type": "number"}},
			}
			return s
		}, "/payment/amount", "oneOf"},

		// Optional.
		{"optional property", func() any {
			s := nested()
			s["properties"].(object)["payment"].(object)["required"] = []any{}
			return s
		}, "/payment/amount", "optional"},
		{"required property under an optional one", func() any {
			s := nested()
			s["required"] = []any{"order_id"}
			return s
		}, "/payment/amount", "optional"},
		{"no required keyword", func() any {
			s := nested()
			delete(s, "required")
			return s
		}, "/payment/amount", "optional"},

		{"level that does not state type object", func() any {
			s := nested()
			delete(s["properties"].(object)["payment"].(object), "type")
			return s
		}, "/payment/amount", "type object"},
		{"level that may also be a string", func() any {
			s := nested()
			s["properties"].(object)["payment"].(object)["type"] = []any{"object", "string"}
			return s
		}, "/payment/amount", "type object"},
		{"input schema that does not state type object", func() any {
			s := nested()
			delete(s, "type")
			return s
		}, "/payment/amount", "type object"},

		// Not numeric.
		{"string property", nil, "/order_id", "integer or number"},
		{"object property", func() any { return nested() }, "/payment", "integer or number"},
		{"property without a type", func() any {
			s := nested()
			s["properties"].(object)["payment"].(object)["properties"].(object)["amount"] = object{"minimum": 0}
			return s
		}, "/payment/amount", "integer or number"},
		{"property that may be a string", func() any {
			s := nested()
			s["properties"].(object)["payment"].(object)["properties"].(object)["amount"] = object{"type": []any{"integer", "string"}}
			return s
		}, "/payment/amount", "integer or number"},
		{"property that may be null", func() any {
			s := nested()
			s["properties"].(object)["payment"].(object)["properties"].(object)["amount"] = object{"type": []any{"number", "null"}}
			return s
		}, "/payment/amount", "integer or number"},
		{"boolean schema as the property", func() any {
			s := nested()
			s["properties"].(object)["payment"].(object)["properties"].(object)["amount"] = true
			return s
		}, "/payment/amount", "integer or number"},

		// The arguments as a whole.
		{"the empty pointer", nil, "", "as a whole"},
		{"the empty pointer into a numeric input schema", func() any { return object{"type": "integer"} }, "", "as a whole"},

		// Nowhere.
		{"property the schema does not declare", nil, "/total", "not under properties"},
		{"item of an array", func() any {
			return object{
				"type": "object",
				"properties": object{"amounts": object{
					"type": "array", "items": object{"type": "integer"},
				}},
				"required": []any{"amounts"},
			}
		}, "/amounts/0", "not under properties"},
		{"boolean input schema", func() any { return true }, "/amount", "boolean schema"},
		{"an escaped name that reads as another property", nil, "/am~1ount", "not under properties"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := validDocument(t)
			tool := in(t, doc, "tools", "refund_order")
			if tc.schema != nil {
				tool["input_schema"] = tc.schema()
				tool["effect"].(object)["sensitive"].(object)["unit"] = object{"const": "USD"}
			}
			in(t, doc, "tools", "refund_order", "effect", "sensitive")["quantity"] = tc.quantity

			result, err := NewValidator().Validate(decoded(t, doc))
			f := faultAt(t, validationFaults(t, result, err), quantityPath)
			if !strings.Contains(f.Message, tc.message) {
				t.Errorf("message %q does not hold %q", f.Message, tc.message)
			}
		})
	}
}

func TestValidateAcceptsAQuantityPointer(t *testing.T) {
	cases := []struct {
		name     string
		schema   object
		quantity string
	}{
		{"nested, required at every level", object{
			"type": "object",
			"properties": object{"payment": object{
				"type":       "object",
				"properties": object{"amount": object{"type": "number"}},
				"required":   []any{"amount"},
			}},
			"required": []any{"payment"},
		}, "/payment/amount"},
		{"escaped tokens", object{
			"type":       "object",
			"properties": object{"a/b": object{"type": "object", "properties": object{"c~d": object{"type": "integer"}}, "required": []any{"c~d"}}},
			"required":   []any{"a/b"},
		}, "/a~1b/c~0d"},
		{"a combinator beside properties that declare the argument", object{
			"type":       "object",
			"properties": object{"amount": object{"type": "integer"}, "reason": object{"type": "string"}},
			"required":   []any{"amount"},
			"anyOf":      []any{object{"required": []any{"reason"}}, object{"properties": object{"amount": object{"maximum": 100}}}},
		}, "/amount"},
		{"integer or number", object{
			"type":       "object",
			"properties": object{"amount": object{"type": []any{"integer", "number"}}},
			"required":   []any{"amount"},
		}, "/amount"},
		{"a property named with an empty string", object{
			"type":       "object",
			"properties": object{"": object{"type": "integer"}},
			"required":   []any{""},
		}, "/"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := validDocument(t)
			tool := in(t, doc, "tools", "refund_order")
			tool["input_schema"] = tc.schema
			tool["effect"].(object)["sensitive"] = object{"quantity": tc.quantity, "unit": object{"const": "USD"}}
			if _, err := NewValidator().Validate(decoded(t, doc)); err != nil {
				t.Errorf("Validate: %v", err)
			}
		})
	}
}

func TestValidateRefusesAUnitPointer(t *testing.T) {
	const unitPath = "/tools/refund_order/effect/sensitive/unit/pointer"
	cases := []struct {
		name    string
		change  func(schema object)
		unit    string
		message string
	}{
		{"not RFC 6901", nil, "currency", "RFC 6901"},
		{"the empty pointer", nil, "", "as a whole"},
		{"property the schema does not declare", nil, "/unit", "not under properties"},
		{"numeric property", nil, "/amount", "not string"},
		{"optional property", func(schema object) {
			schema["required"] = []any{"order_id", "amount"}
		}, "/currency", "optional"},
		{"property that may be null", func(schema object) {
			schema["properties"].(object)["currency"] = object{"type": []any{"string", "null"}}
		}, "/currency", "not string"},
		{"property declared behind $ref", func(schema object) {
			schema["properties"].(object)["currency"] = object{"$ref": "#/$defs/currency"}
			schema["$defs"] = object{"currency": object{"type": "string"}}
		}, "/currency", "$ref"},
		{"input schema that does not state type object", func(schema object) {
			delete(schema, "type")
		}, "/currency", "type object"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := validDocument(t)
			if tc.change != nil {
				tc.change(in(t, doc, "tools", "refund_order", "input_schema"))
			}
			in(t, doc, "tools", "refund_order", "effect", "sensitive")["unit"] = object{"pointer": tc.unit}

			result, err := NewValidator().Validate(decoded(t, doc))
			f := faultAt(t, validationFaults(t, result, err), unitPath)
			if !strings.Contains(f.Message, tc.message) {
				t.Errorf("message %q does not hold %q", f.Message, tc.message)
			}
		})
	}
}

func TestValidateAcceptsAUnitPointerOrAConstant(t *testing.T) {
	for name, unit := range map[string]object{
		"pointer to a required string": {"pointer": "/currency"},
		"constant":                     {"const": "points"},
	} {
		t.Run(name, func(t *testing.T) {
			doc := validDocument(t)
			in(t, doc, "tools", "refund_order", "effect", "sensitive")["unit"] = unit
			if _, err := NewValidator().Validate(decoded(t, doc)); err != nil {
				t.Errorf("Validate: %v", err)
			}
		})
	}
}
