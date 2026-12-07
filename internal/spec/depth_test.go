package spec

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
)

// depthOf counts the arrays and objects open around the deepest value of
// data, from a full parse, apart from the scan under test.
func depthOf(t *testing.T, data []byte) int {
	t.Helper()
	var doc any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	var walk func(v any) int
	walk = func(v any) int {
		deepest := 0
		switch v := v.(type) {
		case map[string]any:
			for _, child := range v {
				deepest = max(deepest, walk(child))
			}
		case []any:
			for _, child := range v {
				deepest = max(deepest, walk(child))
			}
		default:
			return 0
		}
		return deepest + 1
	}
	return walk(doc)
}

func objects(key string, n int) json.RawMessage {
	return json.RawMessage(strings.Repeat(`{"`+key+`":`, n-1) + "{}" + strings.Repeat("}", n-1))
}

func arrays(n int) string {
	return strings.Repeat("[", n) + strings.Repeat("]", n)
}

func requireDepthFaultAlone(t *testing.T, faults []Fault) {
	t.Helper()
	if len(faults) != 1 || faults[0].Path != "" || !strings.Contains(faults[0].Message, "deeper than "+strconv.Itoa(MaxDepth)+" levels") {
		t.Errorf("faults = %+v, want the depth fault alone at the root", faults)
	}
}

func TestDecodeBoundsTheDepthOfADocument(t *testing.T) {
	// Each case returns the valid fixture with one value nested so that the
	// document is depth levels deep.
	cases := map[string]func(t *testing.T, depth int) []byte{
		"by objects": func(t *testing.T, depth int) []byte {
			doc := validDocument(t)
			in(t, doc, "model")["parameters"] = objects("a", depth-2)
			return encode(t, doc)
		},
		"by arrays": func(t *testing.T, depth int) []byte {
			doc := validDocument(t)
			in(t, doc, "model")["parameters"] = json.RawMessage(`{"a":` + arrays(depth-3) + `}`)
			return encode(t, doc)
		},
		"inside a tool schema": func(t *testing.T, depth int) []byte {
			doc := validDocument(t)
			in(t, doc, "tools", "lookup_order")["input_schema"] = objects("not", depth-3)
			return encode(t, doc)
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			at := build(t, MaxDepth)
			if got := depthOf(t, at); got != MaxDepth {
				t.Fatalf("the document at the limit is %d deep, want %d", got, MaxDepth)
			}
			if _, err := Decode(at); err != nil {
				t.Errorf("Decode refused a document at the limit: %v", err)
			}

			beyond := build(t, MaxDepth+1)
			if got := depthOf(t, beyond); got != MaxDepth+1 {
				t.Fatalf("the document beyond the limit is %d deep, want %d", got, MaxDepth+1)
			}
			requireDepthFaultAlone(t, faultsOf(t, beyond))
		})
	}
}

func TestTheDepthFaultComesBeforeEveryOtherRefusal(t *testing.T) {
	// A duplicate key, a U+0000, and a document outside the schema, each of
	// which would be reported if its check ran.
	data := []byte(`{"a":1,"a":"\u0000","b":` + arrays(MaxDepth) + `}`)
	requireDepthFaultAlone(t, faultsOf(t, data))
}

func TestDocumentsBoundTheirDepth(t *testing.T) {
	_, err := DecodeThreatModel([]byte(`{"format":"cursus.threat-model/v1","threats":` + arrays(MaxDepth) + `}`))
	requireDepthFaultAlone(t, documentFaults(t, err, ThreatModelFormat))

	_, err = DecodeDesignRecord([]byte(`{"format":"cursus.design-record/v1","autonomy":` + arrays(MaxDepth) +
		`,"run_shape":"r","budgets":"b","allowlists":"l","flow":"f"}`))
	requireDepthFaultAlone(t, documentFaults(t, err, DesignRecordFormat))
}

func TestDecodeRefusesALargeDocumentOfDeepToolSchemasWithOneFault(t *testing.T) {
	const tools, depth, size = 14, 9000, 1 << 20
	doc := validDocument(t)
	lookup := in(t, doc, "tools", "lookup_order")
	set := object{}
	for i := range tools {
		tool := object{}
		for k, v := range lookup {
			tool[k] = v
		}
		tool["input_schema"] = objects("not", depth)
		set[fmt.Sprintf("tool_%02d", i)] = tool
	}
	doc["tools"] = set
	doc["instructions"] = ""
	doc["instructions"] = strings.Repeat("x", size-len(encode(t, doc)))
	data := encode(t, doc)
	if len(data) != size {
		t.Fatalf("the document is %d bytes, want %d", len(data), size)
	}

	requireDepthFaultAlone(t, faultsOf(t, data))
}
