package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"testing"

	"github.com/AndersonMonteiro/cursus/internal/spec"
)

// recordingAdapter is the adapter the tests register: it keeps every call it
// received and answers what the test set.
type recordingAdapter struct {
	calls  []Call
	answer json.RawMessage
	err    error
}

func (a *recordingAdapter) Call(_ context.Context, c Call) (json.RawMessage, error) {
	a.calls = append(a.calls, c)
	return a.answer, a.err
}

type bindingKey struct{ tenant, agent, set, tool string }

type fakeBindings struct {
	held map[bindingKey]Binding
	err  error
}

func (f fakeBindings) Binding(_ context.Context, tenant, agent, set, tool string) (Binding, bool, error) {
	b, ok := f.held[bindingKey{tenant, agent, set, tool}]
	return b, ok, f.err
}

type fakeCredentials struct {
	requests []Request
	err      error
}

func (f *fakeCredentials) Credential(_ context.Context, r Request, _ Binding) (Credential, error) {
	f.requests = append(f.requests, r)
	return Credential{Token: "synthetic-credential"}, f.err
}

const lookupOrder = `{
  "type": "http",
  "description": "Reads one order by its identifier.",
  "input_schema": {
    "type": "object",
    "properties": {"order_id": {"type": "string", "maxLength": 32}},
    "required": ["order_id"],
    "additionalProperties": false
  },
  "output_schema": {
    "type": "object",
    "properties": {"status": {"type": "string"}},
    "required": ["status"]
  },
  "effect": {"kind": "read", "resources": [{"type": "order", "pointer": "/order_id"}]},
  "private_data": true,
  "untrusted_output": true
}`

type fixture struct {
	dispatcher  *Dispatcher
	adapter     *recordingAdapter
	credentials *fakeCredentials
	bindings    fakeBindings
	request     Request
}

// newFixture returns a dispatcher over a spec with one tool, lookup_order,
// bound in the test set to a listed host, and a request that executes.
// change edits the tool before the spec is built.
func newFixture(t *testing.T, change func(tool *spec.Tool)) *fixture {
	t.Helper()
	var tool spec.Tool
	if err := json.Unmarshal([]byte(lookupOrder), &tool); err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(&tool)
	}
	f := &fixture{
		adapter:     &recordingAdapter{answer: json.RawMessage(`{"status":"shipped"}`)},
		credentials: &fakeCredentials{},
		bindings: fakeBindings{held: map[bindingKey]Binding{
			{"tenant-a", "order-helper", "test", "lookup_order"}: {URL: "https://orders.example.com/tools/lookup_order", SecretRef: "ORDERS_TEST"},
		}},
	}
	registry := NewRegistry()
	if err := registry.Register("http", f.adapter); err != nil {
		t.Fatal(err)
	}
	f.dispatcher = NewDispatcher(registry, f.bindings, f.credentials)
	f.request = Request{
		Tenant:  "tenant-a",
		Agent:   "order-helper",
		Version: "sha256:" + strings.Repeat("0", 64),
		Run:     "run-1",
		Step:    3,
		Set:     "test",
		Spec: &spec.Spec{
			Tools:      map[string]spec.Tool{"lookup_order": tool},
			Allowlists: spec.Allowlists{Domains: []string{"orders.example.com"}},
		},
		Tool:      "lookup_order",
		Arguments: json.RawMessage(`{"order_id":"A-1001"}`),
	}
	return f
}

func (f *fixture) dispatch(t *testing.T) Result {
	t.Helper()
	res, err := f.dispatcher.Dispatch(context.Background(), f.request)
	if err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	return res
}

var orderReference = []spec.ResourceReference{{Type: "order", Ref: "A-1001"}}

func sameReferences(a, b []spec.ResourceReference) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestDispatchCallsTheAdapterAndReturnsItsResult(t *testing.T) {
	f := newFixture(t, nil)
	res := f.dispatch(t)

	if res.Outcome != OutcomeExecuted || res.Reason != "" {
		t.Fatalf("outcome = %s, reason = %q (%s); want executed", res.Outcome, res.Reason, res.Detail)
	}
	if string(res.Output) != `{"status":"shipped"}` {
		t.Errorf("output = %s", res.Output)
	}
	if !res.UntrustedOutput {
		t.Errorf("the result does not carry the untrusted_output declaration of the tool")
	}
	if res.ToolType != "http" || res.Effect != "read" || res.BindingSet != "test" || res.Host != "orders.example.com" {
		t.Errorf("access record = %q, %q, %q, %q", res.ToolType, res.Effect, res.BindingSet, res.Host)
	}
	if !sameReferences(res.Resources, orderReference) {
		t.Errorf("resources = %v, want %v", res.Resources, orderReference)
	}

	if len(f.adapter.calls) != 1 {
		t.Fatalf("the adapter was called %d times, want once", len(f.adapter.calls))
	}
	call := f.adapter.calls[0]
	if call.Name != "lookup_order" || call.Tool.Type != "http" || string(call.Arguments) != `{"order_id":"A-1001"}` {
		t.Errorf("the adapter received the tool %q of type %q with %s", call.Name, call.Tool.Type, call.Arguments)
	}
	if call.Binding != (Binding{URL: "https://orders.example.com/tools/lookup_order", SecretRef: "ORDERS_TEST"}) {
		t.Errorf("the adapter received the binding %+v", call.Binding)
	}
	if call.Credential.Token != "synthetic-credential" {
		t.Errorf("the adapter received the credential %+v", call.Credential)
	}
	if want := IdempotencyKey("tenant-a", "run-1", 3); call.IdempotencyKey != want || res.IdempotencyKey != want {
		t.Errorf("key of the call = %q, of the result = %q, want %q", call.IdempotencyKey, res.IdempotencyKey, want)
	}
	if len(f.credentials.requests) != 1 || f.credentials.requests[0].Run != "run-1" {
		t.Errorf("the credential source saw %+v", f.credentials.requests)
	}
}

func TestDispatchEndsACallBeforeTheAdapter(t *testing.T) {
	cases := []struct {
		name      string
		tool      func(tool *spec.Tool)
		change    func(f *fixture)
		outcome   Outcome
		reason    Reason
		toolType  string
		host      string
		resources []spec.ResourceReference
	}{
		{
			name:    "a tool outside the spec",
			change:  func(f *fixture) { f.request.Tool = "refund_order" },
			outcome: OutcomeRefused, reason: ReasonUnknownTool,
		},
		{
			name:    "arguments that violate the input schema",
			change:  func(f *fixture) { f.request.Arguments = json.RawMessage(`{"order_id":7}`) },
			outcome: OutcomeRefused, reason: ReasonInvalidArguments, toolType: "http",
		},
		{
			name:    "arguments that are not JSON",
			change:  func(f *fixture) { f.request.Arguments = json.RawMessage(`order A-1001`) },
			outcome: OutcomeRefused, reason: ReasonInvalidArguments, toolType: "http",
		},
		{
			name:    "an argument the schema does not declare",
			change:  func(f *fixture) { f.request.Arguments = json.RawMessage(`{"order_id":"A-1001","note":"x"}`) },
			outcome: OutcomeRefused, reason: ReasonInvalidArguments, toolType: "http",
		},
		{
			name:    "an input schema that does not compile",
			tool:    func(tool *spec.Tool) { tool.InputSchema = json.RawMessage(`{"$ref":"#/$defs/missing"}`) },
			outcome: OutcomeFailed, reason: ReasonInvalidToolSchema, toolType: "http",
		},
		{
			name: "an input schema in an older dialect",
			tool: func(tool *spec.Tool) {
				tool.InputSchema = json.RawMessage(`{"$schema":"http://json-schema.org/draft-07/schema#","$ref":"#/definitions/any","definitions":{"any":{}},
					"type":"object","properties":{"order_id":{"type":"string","maxLength":32}},"required":["order_id"]}`)
			},
			change:  func(f *fixture) { f.request.Arguments = json.RawMessage(`{}`) },
			outcome: OutcomeFailed, reason: ReasonInvalidToolSchema, toolType: "http",
		},
		{
			name: "a resource argument the input schema did not require",
			tool: func(tool *spec.Tool) {
				tool.InputSchema = json.RawMessage(`{"type":"object","properties":{"order_id":{"type":"string","maxLength":32}}}`)
			},
			change:  func(f *fixture) { f.request.Arguments = json.RawMessage(`{}`) },
			outcome: OutcomeRefused, reason: ReasonInvalidArguments, toolType: "http",
		},
		{
			name: "a resource argument longer in bytes than a reference may be",
			tool: func(tool *spec.Tool) {
				tool.InputSchema = json.RawMessage(`{"type":"object","properties":{"order_id":{"type":"string","maxLength":256}},"required":["order_id"]}`)
			},
			change: func(f *fixture) {
				f.request.Arguments = json.RawMessage(`{"order_id":"` + strings.Repeat("\u00e9", 129) + `"}`)
			},
			outcome: OutcomeRefused, reason: ReasonInvalidArguments, toolType: "http",
		},
		{
			name:    "a set without a binding for the tool",
			change:  func(f *fixture) { f.request.Set = "production" },
			outcome: OutcomeRefused, reason: ReasonNoBinding, toolType: "http", resources: orderReference,
		},
		{
			name:    "a binding of another tenant",
			change:  func(f *fixture) { f.request.Tenant = "tenant-b" },
			outcome: OutcomeRefused, reason: ReasonNoBinding, toolType: "http", resources: orderReference,
		},
		{
			name:    "a host outside the allowlist of the version",
			change:  func(f *fixture) { f.request.Spec.Allowlists.Domains = []string{"loyalty.example.com"} },
			outcome: OutcomeRefused, reason: ReasonOutsideAllowlist, toolType: "http", host: "orders.example.com", resources: orderReference,
		},
		{
			name:    "a subdomain of a listed host",
			change:  func(f *fixture) { f.request.Spec.Allowlists.Domains = []string{"example.com"} },
			outcome: OutcomeRefused, reason: ReasonOutsideAllowlist, toolType: "http", host: "orders.example.com", resources: orderReference,
		},
		{
			name:    "a type without an adapter",
			tool:    func(tool *spec.Tool) { tool.Type = "mcp" },
			outcome: OutcomeFailed, reason: ReasonNoAdapter, toolType: "mcp", host: "orders.example.com", resources: orderReference,
		},
		{
			name:    "an output schema that does not compile",
			tool:    func(tool *spec.Tool) { tool.OutputSchema = json.RawMessage(`{"type":"string","pattern":"("}`) },
			outcome: OutcomeFailed, reason: ReasonInvalidToolSchema, toolType: "http", host: "orders.example.com", resources: orderReference,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, tc.tool)
			if tc.change != nil {
				tc.change(f)
			}
			res := f.dispatch(t)

			if res.Outcome != tc.outcome || res.Reason != tc.reason {
				t.Errorf("outcome = %s, reason = %s (%s); want %s, %s", res.Outcome, res.Reason, res.Detail, tc.outcome, tc.reason)
			}
			if len(f.adapter.calls) != 0 {
				t.Errorf("the adapter was called %d times, want none", len(f.adapter.calls))
			}
			if len(f.credentials.requests) != 0 {
				t.Errorf("a credential was issued for a call that did not leave")
			}
			if res.Output != nil {
				t.Errorf("output = %s, want none", res.Output)
			}
			if res.ToolType != tc.toolType || res.Host != tc.host {
				t.Errorf("tool type = %q, host = %q; want %q, %q", res.ToolType, res.Host, tc.toolType, tc.host)
			}
			if !sameReferences(res.Resources, tc.resources) {
				t.Errorf("resources = %v, want %v", res.Resources, tc.resources)
			}
			if res.Detail == "" {
				t.Errorf("the result does not say why")
			}
		})
	}
}

func TestDispatchFailsACallWhoseAdapterFails(t *testing.T) {
	f := newFixture(t, nil)
	f.adapter.answer = nil
	f.adapter.err = errors.New(`Post "https://orders.example.com/tools/lookup_order": 401 for the token synthetic-credential`)
	res := f.dispatch(t)

	if res.Outcome != OutcomeFailed || res.Reason != ReasonAdapterError {
		t.Errorf("outcome = %s, reason = %s; want failed, adapter_error", res.Outcome, res.Reason)
	}
	if res.Detail == "" || strings.Contains(res.Detail, "synthetic-credential") || strings.Contains(res.Detail, "orders.example.com") {
		t.Errorf("detail = %q, want a text that holds nothing of the error of the adapter", res.Detail)
	}
	if len(f.adapter.calls) != 1 || res.Output != nil {
		t.Errorf("calls = %d, output = %s", len(f.adapter.calls), res.Output)
	}
	if !sameReferences(res.Resources, orderReference) || res.Host != "orders.example.com" {
		t.Errorf("a failed call keeps its access record: %v, %q", res.Resources, res.Host)
	}
}

func TestDispatchFailsACallWhoseResultViolatesTheOutputSchema(t *testing.T) {
	for name, answer := range map[string]string{
		"a field of another type": `{"status":404}`,
		"a missing field":         `{}`,
		"not JSON":                `<html>Bad Gateway</html>`,
		"empty":                   ``,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, nil)
			f.adapter.answer = json.RawMessage(answer)
			res := f.dispatch(t)

			if res.Outcome != OutcomeFailed || res.Reason != ReasonInvalidResult {
				t.Errorf("outcome = %s, reason = %s; want failed, invalid_result", res.Outcome, res.Reason)
			}
			if res.Output != nil {
				t.Errorf("output = %s, want none: a result outside the schema is not passed on", res.Output)
			}
			if len(f.adapter.calls) != 1 {
				t.Errorf("the adapter was called %d times, want once", len(f.adapter.calls))
			}
		})
	}
}

func TestDispatchReturnsAnErrorWhenASourceCannotBeRead(t *testing.T) {
	t.Run("bindings", func(t *testing.T) {
		f := newFixture(t, nil)
		f.bindings.err = errors.New("the database is unavailable")
		f.dispatcher = NewDispatcher(f.dispatcher.registry, f.bindings, f.credentials)
		if _, err := f.dispatcher.Dispatch(context.Background(), f.request); err == nil {
			t.Errorf("Dispatch returned a result")
		}
		if len(f.adapter.calls) != 0 {
			t.Errorf("the adapter was called")
		}
	})
	t.Run("credentials", func(t *testing.T) {
		f := newFixture(t, nil)
		f.credentials.err = errors.New("the secret store is unavailable")
		if _, err := f.dispatcher.Dispatch(context.Background(), f.request); err == nil {
			t.Errorf("Dispatch returned a result")
		}
		if len(f.adapter.calls) != 0 {
			t.Errorf("the adapter was called")
		}
	})
}

func TestDispatchFailsACallWhoseCredentialIsNotIssued(t *testing.T) {
	for _, reason := range []Reason{ReasonNoSecret, ReasonKeyTooShort} {
		t.Run(string(reason), func(t *testing.T) {
			f := newFixture(t, nil)
			f.credentials.err = fmt.Errorf("the secret ORDERS_TEST of the binding: %w", &CredentialError{Reason: reason})
			res := f.dispatch(t)

			if res.Outcome != OutcomeFailed || res.Reason != reason {
				t.Errorf("outcome = %s, reason = %s; want failed, %s", res.Outcome, res.Reason, reason)
			}
			if res.Detail == "" || strings.Contains(res.Detail, "ORDERS_TEST") {
				t.Errorf("detail = %q, want a text that does not name the secret reference", res.Detail)
			}
			if len(f.adapter.calls) != 0 || res.Output != nil {
				t.Errorf("calls = %d, output = %s; want none", len(f.adapter.calls), res.Output)
			}
			if !sameReferences(res.Resources, orderReference) || res.Host != "orders.example.com" {
				t.Errorf("a failed call keeps its access record: %v, %q", res.Resources, res.Host)
			}
		})
	}
}

func TestACredentialIsNotPrintedOrLogged(t *testing.T) {
	call := Call{Name: "lookup_order", Credential: Credential{Token: "synthetic-credential"}}
	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("call", "credential", call.Credential, "call", fmt.Sprintf("%+v", call))
	for name, text := range map[string]string{
		"%v of the credential": fmt.Sprintf("%v", call.Credential),
		"%+v of the call":      fmt.Sprintf("%+v", call),
		"%#v of the call":      fmt.Sprintf("%#v", call),
		"a log line":           logged.String(),
	} {
		if strings.Contains(text, "synthetic-credential") {
			t.Errorf("%s holds the token: %s", name, text)
		}
	}
}

func TestACallRefusedForItsArgumentsReturnsNoReference(t *testing.T) {
	f := newFixture(t, nil)
	f.request.Arguments = json.RawMessage(`{"order_id":"` + strings.Repeat("A", 33) + `"}`)
	res := f.dispatch(t)
	if res.Reason != ReasonInvalidArguments || res.Resources != nil {
		t.Errorf("reason = %s, resources = %v; want invalid_arguments and none", res.Reason, res.Resources)
	}

	// type: integer accepts this writing, and a reference is stored as written.
	f = newFixture(t, func(tool *spec.Tool) {
		tool.InputSchema = json.RawMessage(`{"type":"object","properties":{"order_id":{"type":"integer"}},"required":["order_id"]}`)
	})
	f.request.Arguments = json.RawMessage(`{"order_id":1e3}`)
	res = f.dispatch(t)
	if res.Outcome != OutcomeRefused || res.Reason != ReasonInvalidArguments || res.Resources != nil || len(f.adapter.calls) != 0 {
		t.Errorf("outcome = %s, reason = %s, resources = %v, calls = %d", res.Outcome, res.Reason, res.Resources, len(f.adapter.calls))
	}
}

func TestOneRunAndStepGiveOneKey(t *testing.T) {
	key := IdempotencyKey("tenant-a", "run-1", 3)
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(key) {
		t.Errorf("key = %q, want 64 hexadecimal digits", key)
	}
	// Computed outside Go: printf '21:cursus.idempotency/v1,8:tenant-a,5:run-1,1:3,' | shasum -a 256
	if want := "83f98d37be919916836fc633cedb1fbd088adac2d9802c6b53ad6cbf32e57052"; key != want {
		t.Errorf("key = %s, want %s: the derivation is fixed by ADR-0008", key, want)
	}
	if again := IdempotencyKey("tenant-a", "run-1", 3); again != key {
		t.Errorf("one run and step gave %s and %s", key, again)
	}
	seen := map[string]string{key: "tenant-a, run-1, step 3"}
	for name, other := range map[string]string{
		"another step":                   IdempotencyKey("tenant-a", "run-1", 4),
		"another run":                    IdempotencyKey("tenant-a", "run-2", 3),
		"the same run of another tenant": IdempotencyKey("tenant-b", "run-1", 3),
		"digits moved to the step":       IdempotencyKey("tenant-a", "run-", 13),
		"text moved to the run":          IdempotencyKey("tenant-", "arun-1", 3),
	} {
		if earlier, taken := seen[other]; taken {
			t.Errorf("%s has the key of %s", name, earlier)
		}
		seen[other] = name
	}

	f := newFixture(t, nil)
	first := f.dispatch(t)
	retried := f.dispatch(t)
	f.request.Step = 4
	next := f.dispatch(t)
	if first.IdempotencyKey != retried.IdempotencyKey || f.adapter.calls[0].IdempotencyKey != f.adapter.calls[1].IdempotencyKey {
		t.Errorf("a dispatch that is retried carries another key")
	}
	if next.IdempotencyKey == first.IdempotencyKey || f.adapter.calls[2].IdempotencyKey == first.IdempotencyKey {
		t.Errorf("another step carries the same key")
	}
}

func TestRegisterRefusesASecondAdapterForOneType(t *testing.T) {
	r := NewRegistry()
	if err := r.Register("http", &recordingAdapter{}); err != nil {
		t.Fatal(err)
	}
	if err := r.Register("http", &recordingAdapter{}); err == nil {
		t.Errorf("a second adapter for http was accepted")
	}
	if err := r.Register("", &recordingAdapter{}); err == nil {
		t.Errorf("an adapter without a type was accepted")
	}
	if err := r.Register("mcp", nil); err == nil {
		t.Errorf("a type without an adapter was accepted")
	}
}
