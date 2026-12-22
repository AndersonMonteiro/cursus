package spec

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

func decoded(t *testing.T, doc object) *Spec {
	t.Helper()
	s, err := Decode(encode(t, doc))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	return s
}

func fixture(t *testing.T, name string) object {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var doc object
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func validationFaults(t *testing.T, result *Result, err error) []Fault {
	t.Helper()
	if err == nil {
		t.Fatal("the spec was accepted")
	}
	if result != nil {
		t.Error("a result came together with an error")
	}
	var verr *ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("error is %T, want *ValidationError: %v", err, err)
	}
	if len(verr.Faults) == 0 {
		t.Fatal("ValidationError holds no fault")
	}
	return verr.Faults
}

func faultAt(t *testing.T, faults []Fault, path string) Fault {
	t.Helper()
	for _, f := range faults {
		if f.Path == path {
			t.Logf("refused at %q: %s", f.Path, f.Message)
			return f
		}
	}
	t.Fatalf("no fault at %q, got %+v", path, faults)
	return Fault{}
}

func TestValidateAcceptsAValidSpecAndReportsItsLegs(t *testing.T) {
	result, err := NewValidator().Validate(decoded(t, validDocument(t)))
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	legs := result.Legs
	if !slices.Equal(legs.PrivateData.Tools, []string{"lookup_order"}) || len(legs.PrivateData.Inputs) != 0 {
		t.Errorf("private data leg = %+v", legs.PrivateData)
	}
	if !slices.Equal(legs.UntrustedInput.Inputs, []string{"run_input"}) || len(legs.UntrustedInput.Tools) != 0 {
		t.Errorf("untrusted input leg = %+v", legs.UntrustedInput)
	}
	if legs.Outbound.Present() {
		t.Errorf("outbound leg = %+v, want absent", legs.Outbound)
	}
	if legs.All() {
		t.Error("All() = true with two legs")
	}
}

func TestValidateAcceptsThreeLegsAtHigh(t *testing.T) {
	result, err := NewValidator().Validate(decoded(t, fixture(t, "three_legs.json")))
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	legs := result.Legs
	if !legs.All() {
		t.Fatalf("legs = %+v, want all three", legs)
	}
	if !slices.Equal(legs.UntrustedInput.Tools, []string{"fetch_page"}) ||
		!slices.Equal(legs.Outbound.Tools, []string{"send_email"}) {
		t.Errorf("legs = %+v", legs)
	}
}

func TestLegsAreReadFromEachDeclaration(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(t *testing.T, doc object)
		want   [3]bool
	}{
		{"nothing declared", func(t *testing.T, doc object) {
			doc["untrusted_inputs"] = []any{}
			in(t, doc, "tools", "lookup_order")["private_data"] = false
		}, [3]bool{false, false, false}},
		{"untrusted input from a tool alone", func(t *testing.T, doc object) {
			doc["untrusted_inputs"] = []any{}
			in(t, doc, "tools", "lookup_order")["untrusted_output"] = true
		}, [3]bool{true, true, false}},
		{"outbound from a send effect", func(t *testing.T, doc object) {
			in(t, doc, "tools", "grant_points", "effect")["kind"] = "send"
			doc["risk_tier"] = "high"
		}, [3]bool{true, true, true}},
		{"a write is not outbound", func(t *testing.T, doc object) {
			in(t, doc, "tools", "lookup_order", "effect")["kind"] = "write"
		}, [3]bool{true, true, false}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := validDocument(t)
			tc.mutate(t, doc)
			result, err := NewValidator().Validate(decoded(t, doc))
			if err != nil {
				t.Fatalf("Validate: %v", err)
			}
			l := result.Legs
			got := [3]bool{l.PrivateData.Present(), l.UntrustedInput.Present(), l.Outbound.Present()}
			if got != tc.want {
				t.Errorf("private data, untrusted input, outbound = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestValidateRefusesThreeLegsBelowHigh(t *testing.T) {
	for _, tier := range []string{"medium", "low"} {
		t.Run(tier, func(t *testing.T) {
			doc := fixture(t, "three_legs.json")
			doc["risk_tier"] = tier
			result, err := NewValidator().Validate(decoded(t, doc))
			f := faultAt(t, validationFaults(t, result, err), "/risk_tier")
			for _, want := range []string{
				"declares " + tier,
				"private data (tools lookup_order)",
				"untrusted input (inputs run_input; tools fetch_page)",
				"outbound channel (tools send_email)",
				"requires high",
			} {
				if !strings.Contains(f.Message, want) {
					t.Errorf("message %q does not hold %q", f.Message, want)
				}
			}
		})
	}
}

func TestValidateRefusesThreeLegsFormedByOneTool(t *testing.T) {
	doc := validDocument(t)
	doc["untrusted_inputs"] = []any{}
	tool := in(t, doc, "tools", "lookup_order")
	tool["untrusted_output"] = true
	in(t, doc, "tools", "lookup_order", "effect")["kind"] = "send"

	result, err := NewValidator().Validate(decoded(t, doc))
	f := faultAt(t, validationFaults(t, result, err), "/risk_tier")
	if strings.Count(f.Message, "tools lookup_order") != 3 {
		t.Errorf("message %q does not name the tool under each leg", f.Message)
	}
}

func TestValidateRefuses(t *testing.T) {
	longName := strings.Repeat("a", 64)
	cases := []struct {
		name   string
		mutate func(t *testing.T, doc object)
		path   string
	}{
		// Tool types outside the registry.
		{"tool type agent", func(t *testing.T, doc object) {
			in(t, doc, "tools", "lookup_order")["type"] = "agent"
		}, "/tools/lookup_order/type"},
		{"tool type mcp", func(t *testing.T, doc object) {
			in(t, doc, "tools", "lookup_order")["type"] = "mcp"
		}, "/tools/lookup_order/type"},
		{"tool type in another case", func(t *testing.T, doc object) {
			in(t, doc, "tools", "lookup_order")["type"] = "HTTP"
		}, "/tools/lookup_order/type"},
		{"empty tool type", func(t *testing.T, doc object) {
			in(t, doc, "tools", "lookup_order")["type"] = ""
		}, "/tools/lookup_order/type"},

		// Budgets.
		{"max_steps of zero", func(t *testing.T, doc object) {
			in(t, doc, "budgets")["max_steps"] = 0
		}, "/budgets/max_steps"},
		{"negative max_steps", func(t *testing.T, doc object) {
			in(t, doc, "budgets")["max_steps"] = -1
		}, "/budgets/max_steps"},
		{"amount of zero", func(t *testing.T, doc object) {
			in(t, doc, "budgets", "max_cost")["amount"] = 0
		}, "/budgets/max_cost/amount"},
		{"negative amount", func(t *testing.T, doc object) {
			in(t, doc, "budgets", "max_cost")["amount"] = -150
		}, "/budgets/max_cost/amount"},

		// Agent names.
		{"empty agent name", func(t *testing.T, doc object) { doc["name"] = "" }, "/name"},
		{"agent name with an uppercase letter", func(t *testing.T, doc object) { doc["name"] = "Order-helper" }, "/name"},
		{"agent name with an underscore", func(t *testing.T, doc object) { doc["name"] = "order_helper" }, "/name"},
		{"agent name starting with a digit", func(t *testing.T, doc object) { doc["name"] = "1-helper" }, "/name"},
		{"agent name starting with a hyphen", func(t *testing.T, doc object) { doc["name"] = "-helper" }, "/name"},
		{"agent name of 64 characters", func(t *testing.T, doc object) { doc["name"] = longName }, "/name"},
		{"agent name with a path separator", func(t *testing.T, doc object) { doc["name"] = "order/helper" }, "/name"},
		{"agent name with a trailing newline", func(t *testing.T, doc object) { doc["name"] = "order-helper\n" }, "/name"},
		{"agent name with a letter outside ASCII", func(t *testing.T, doc object) { doc["name"] = "órder" }, "/name"},

		// Tool names.
		{"tool name with a hyphen", func(t *testing.T, doc object) {
			rename(t, doc, "lookup_order", "lookup-order")
		}, "/tools/lookup-order"},
		{"tool name with an uppercase letter", func(t *testing.T, doc object) {
			rename(t, doc, "lookup_order", "lookupOrder")
		}, "/tools/lookupOrder"},
		{"tool name starting with an underscore", func(t *testing.T, doc object) {
			rename(t, doc, "lookup_order", "_lookup")
		}, "/tools/_lookup"},
		{"tool name of 64 characters", func(t *testing.T, doc object) {
			rename(t, doc, "lookup_order", longName)
		}, "/tools/" + longName},
		{"empty tool name", func(t *testing.T, doc object) {
			rename(t, doc, "lookup_order", "")
		}, "/tools/"},
		{"tool name with a slash", func(t *testing.T, doc object) {
			rename(t, doc, "lookup_order", "lookup/order")
		}, "/tools/lookup~1order"},
		{"tool named as the private data leg", func(t *testing.T, doc object) {
			rename(t, doc, "lookup_order", "private_data")
		}, "/tools/private_data"},
		{"tool named as the untrusted input leg", func(t *testing.T, doc object) {
			rename(t, doc, "lookup_order", "untrusted_input")
		}, "/tools/untrusted_input"},
		{"tool named as the outbound leg", func(t *testing.T, doc object) {
			rename(t, doc, "lookup_order", "outbound")
		}, "/tools/outbound"},
		{"tool named as an untrusted input", func(t *testing.T, doc object) {
			rename(t, doc, "lookup_order", "run_input")
		}, "/tools/run_input"},

		// Domains.
		{"wildcard domain", func(t *testing.T, doc object) { domains(t, doc, "*.example.com") }, "/allowlists/domains/0"},
		{"domain with an uppercase letter", func(t *testing.T, doc object) { domains(t, doc, "Orders.example.com") }, "/allowlists/domains/0"},
		{"domain with a trailing dot", func(t *testing.T, doc object) { domains(t, doc, "orders.example.com.") }, "/allowlists/domains/0"},
		{"domain in Unicode form", func(t *testing.T, doc object) { domains(t, doc, "bücher.example") }, "/allowlists/domains/0"},
		{"domain with a label that is not valid punycode", func(t *testing.T, doc object) { domains(t, doc, "xn--zz.example") }, "/allowlists/domains/0"},
		{"domain with a port", func(t *testing.T, doc object) { domains(t, doc, "orders.example.com:443") }, "/allowlists/domains/0"},
		{"domain with a scheme", func(t *testing.T, doc object) { domains(t, doc, "https://orders.example.com") }, "/allowlists/domains/0"},
		{"domain with a path", func(t *testing.T, doc object) { domains(t, doc, "orders.example.com/v1") }, "/allowlists/domains/0"},
		{"domain with an underscore", func(t *testing.T, doc object) { domains(t, doc, "orders_api.example.com") }, "/allowlists/domains/0"},
		{"domain with an empty label", func(t *testing.T, doc object) { domains(t, doc, "orders..example.com") }, "/allowlists/domains/0"},
		{"domain with a leading space", func(t *testing.T, doc object) { domains(t, doc, " orders.example.com") }, "/allowlists/domains/0"},
		{"empty domain", func(t *testing.T, doc object) { domains(t, doc, "") }, "/allowlists/domains/0"},
		{"IPv4 address", func(t *testing.T, doc object) { domains(t, doc, "192.0.2.10") }, "/allowlists/domains/0"},
		{"IPv6 address", func(t *testing.T, doc object) { domains(t, doc, "2001:db8::1") }, "/allowlists/domains/0"},
		{"short form of an IPv4 address", func(t *testing.T, doc object) { domains(t, doc, "192.0.522") }, "/allowlists/domains/0"},
		{"hexadecimal form of an IPv4 address", func(t *testing.T, doc object) { domains(t, doc, "0xc0000201") }, "/allowlists/domains/0"},
		{"label of 64 characters", func(t *testing.T, doc object) { domains(t, doc, longName+".example.com") }, "/allowlists/domains/0"},
		{"the second domain of two", func(t *testing.T, doc object) {
			domains(t, doc, "orders.example.com", "*.example.com")
		}, "/allowlists/domains/1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := validDocument(t)
			tc.mutate(t, doc)
			result, err := NewValidator().Validate(decoded(t, doc))
			faults := validationFaults(t, result, err)
			faultAt(t, faults, tc.path)
			if len(faults) != 1 {
				t.Errorf("faults = %+v, want the one at %q", faults, tc.path)
			}
		})
	}
}

func rename(t *testing.T, doc object, from, to string) {
	t.Helper()
	tools := in(t, doc, "tools")
	tools[to] = tools[from]
	delete(tools, from)
}

func domains(t *testing.T, doc object, entries ...string) {
	t.Helper()
	list := make([]any, len(entries))
	for i, e := range entries {
		list[i] = e
	}
	in(t, doc, "allowlists")["domains"] = list
}

func TestValidateAcceptsNamesAndHostsAtTheEdgeOfTheRules(t *testing.T) {
	doc := validDocument(t)
	doc["name"] = "a" + strings.Repeat("9", 61) + "-"
	rename(t, doc, "lookup_order", "l"+strings.Repeat("_", 62))
	domains(t, doc, "localhost", "xn--bcher-kva.example", "a1.b2.example", strings.Repeat("a", 63)+".example.com")
	if _, err := NewValidator().Validate(decoded(t, doc)); err != nil {
		t.Errorf("Validate: %v", err)
	}
}

// The schema refuses a non-empty guardrail list in this phase, so these specs
// are built below Decode.
func TestValidateRefusesAnyCheckerWhileTheRegistryIsEmpty(t *testing.T) {
	cases := []struct {
		name  string
		apply func(s *Spec)
		path  string
	}{
		{"input checker", func(s *Spec) {
			s.Guardrails.Input = []json.RawMessage{json.RawMessage(`"pii"`)}
		}, "/guardrails/input/0"},
		{"output checker", func(s *Spec) {
			s.Guardrails.Output = []json.RawMessage{json.RawMessage(`"toxicity"`)}
		}, "/guardrails/output/0"},
		{"empty name", func(s *Spec) {
			s.Guardrails.Input = []json.RawMessage{json.RawMessage(`""`)}
		}, "/guardrails/input/0"},
		{"entry that is not a name", func(s *Spec) {
			s.Guardrails.Output = []json.RawMessage{json.RawMessage(`{"checker":"pii"}`)}
		}, "/guardrails/output/0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := decoded(t, validDocument(t))
			tc.apply(s)
			result, err := NewValidator().Validate(s)
			faultAt(t, validationFaults(t, result, err), tc.path)
		})
	}
}

type fakeRegistry map[string]bool

func (r fakeRegistry) Known(name string) bool { return r[name] }

func TestValidateReadsTheRegistriesItIsGiven(t *testing.T) {
	doc := validDocument(t)
	in(t, doc, "tools", "lookup_order")["type"] = "agent"
	s := decoded(t, doc)
	s.Guardrails.Input = []json.RawMessage{json.RawMessage(`"pii"`)}

	v := Validator{ToolTypes: fakeRegistry{"http": true, "agent": true}, Checkers: fakeRegistry{"pii": true}}
	if _, err := v.Validate(s); err != nil {
		t.Errorf("Validate with registries that hold agent and pii: %v", err)
	}

	result, err := Validator{}.Validate(s)
	faults := validationFaults(t, result, err)
	for _, path := range []string{
		"/guardrails/input/0",
		"/tools/grant_points/type",
		"/tools/lookup_order/type",
		"/tools/refund_order/type",
	} {
		faultAt(t, faults, path)
	}
}

func TestValidateReportsEveryFault(t *testing.T) {
	doc := fixture(t, "three_legs.json")
	doc["name"] = "Support"
	doc["risk_tier"] = "medium"
	in(t, doc, "budgets")["max_steps"] = 0
	in(t, doc, "tools", "send_email")["type"] = "agent"
	in(t, doc, "tools", "refund_order", "effect", "sensitive")["quantity"] = "/order_id"
	domains(t, doc, "*.example.com")

	result, err := NewValidator().Validate(decoded(t, doc))
	faults := validationFaults(t, result, err)
	for _, path := range []string{
		"/allowlists/domains/0",
		"/budgets/max_steps",
		"/name",
		"/risk_tier",
		"/tools/refund_order/effect/sensitive/quantity",
		"/tools/send_email/type",
	} {
		faultAt(t, faults, path)
	}
	if len(faults) != 6 {
		t.Errorf("faults = %+v, want 6", faults)
	}
	if !slices.IsSortedFunc(faults, func(a, b Fault) int { return strings.Compare(a.Path, b.Path) }) {
		t.Errorf("faults are not sorted by path: %+v", faults)
	}
}

func TestValidToolNameHoldsANameToTheNamingRule(t *testing.T) {
	for _, name := range []string{"lookup_order", "a", "tool_2", "x" + strings.Repeat("y", 62)} {
		if !ValidToolName(name) {
			t.Errorf("%q is refused", name)
		}
	}
	for _, name := range []string{"", "Lookup_order", "lookup-order", "2tool", "_tool", "lookup order", "lookup_order\n",
		"x" + strings.Repeat("y", 63), "private_data", "untrusted_input", "outbound", "run_input", "tool;drop"} {
		if ValidToolName(name) {
			t.Errorf("%q is accepted", name)
		}
	}
}
