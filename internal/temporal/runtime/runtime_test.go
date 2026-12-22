package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"net"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/AndersonMonteiro/cursus/internal/apierror"
	"github.com/AndersonMonteiro/cursus/internal/model"
	"github.com/AndersonMonteiro/cursus/internal/model/fake"
	"github.com/AndersonMonteiro/cursus/internal/run"
	"github.com/AndersonMonteiro/cursus/internal/temporal"
	"github.com/AndersonMonteiro/cursus/internal/tool"
)

var update = flag.Bool("update", false, "write the history of a run to testdata/, to be replayed by later versions of the workflow")

const historyFixture = "testdata/run-history.json"

// The strings below are placed in the content of a run and looked for where
// content must not be: workflow history and the audit log.
const (
	canaryInput    = "CANARY-INPUT"
	canaryOrder    = "A-1001-CANARY-ORDER"
	canaryAnswer   = "CANARY-ANSWER"
	canaryResult   = "CANARY-RESULT"
	canaryEndUser  = "CANARY-CLAIM"
	lookupArgument = `{"order_id":"` + canaryOrder + `"}`
)

var canaries = []string{canaryInput, canaryOrder, canaryAnswer, canaryResult, canaryEndUser, secretRef, credentialToken}

func lookupScript() []fake.Turn {
	return []fake.Turn{
		callsTurn(toolCall("call-1", "lookup_order", lookupArgument)),
		answerTurn("The order has shipped. " + canaryAnswer),
	}
}

func (h *harness) wantNoContent(where string, data []byte) {
	h.t.Helper()
	for _, canary := range canaries {
		if bytes.Contains(data, []byte(canary)) {
			h.t.Errorf("%s holds %s, which is content of the run", where, canary)
		}
	}
}

func (h *harness) wantNoContentInAudit() {
	h.t.Helper()
	for _, e := range h.auditEntries() {
		written, _ := json.Marshal(e)
		h.wantNoContent("the audit entry "+e.Action, written)
	}
}

func TestARunExecutesToAResultWithEveryCallRecorded(t *testing.T) {
	h := newHarness(t, setup{turns: lookupScript()})
	id := h.start("Where is my order? " + canaryInput)
	shown := h.wait(id)
	h.wantEnd(shown, run.StateCompleted, "")
	h.waitClosed(id)

	if text(shown.Result) != "The order has shipped. "+canaryAnswer {
		t.Errorf("result = %s", text(shown.Result))
	}
	if shown.Usage.ModelCalls != 2 || shown.Usage.InputTokens != 200 || shown.Usage.OutputTokens != 40 ||
		shown.Cost.Micros != 500 || text(shown.Cost.Currency) != "USD" {
		t.Errorf("usage = %+v, cost = %+v; want the sums of two calls", shown.Usage, shown.Cost)
	}
	if len(shown.Steps) != 2 {
		t.Fatalf("steps = %+v, want the tool call and the answer", shown.Steps)
	}
	call, answer := shown.Steps[0], shown.Steps[1]
	if call.Step != 1 || call.Kind != "tool_call" || call.Outcome != "executed" || call.Reason != nil ||
		text(call.Tool) != "lookup_order" || text(call.ToolType) != "http" || text(call.Effect) != "read" ||
		text(call.BindingSet) != "test" || text(call.Host) != "orders.example.com" ||
		!reflect.DeepEqual(call.Resources, []shownResource{{Type: "order", Ref: canaryOrder}}) {
		t.Errorf("step 1 = %+v", call)
	}
	if call.StartedAt.IsZero() || call.EndedAt.Before(call.StartedAt) {
		t.Errorf("step 1 ran from %v to %v", call.StartedAt, call.EndedAt)
	}
	if answer.Step != 2 || answer.Kind != "answer" || answer.Outcome != "executed" || answer.Tool != nil ||
		answer.ToolType != nil || answer.Host != nil || answer.BindingSet != nil || len(answer.Resources) != 0 {
		t.Errorf("step 2 = %+v", answer)
	}

	received := h.adapter.received()
	if len(received) != 1 || received[0].Name != "lookup_order" || string(received[0].Arguments) != lookupArgument ||
		received[0].IdempotencyKey != tool.IdempotencyKey(h.tenant, id, 1) || received[0].Credential.Token != credentialToken ||
		received[0].Binding.URL != "https://orders.example.com/tools/lookup_order" {
		t.Errorf("the adapter received %+v", received)
	}
	asked := h.asked.received()
	if len(asked) != 1 || asked[0].Tenant != h.tenant || asked[0].Agent != h.agent || asked[0].Version != h.hash ||
		asked[0].Run != id || asked[0].Step != 1 || asked[0].Tool != "lookup_order" || string(asked[0].EndUser) != endUserClaims {
		t.Errorf("the source of credentials was asked %+v, want the call of step 1 with the claims of the end user as they were sent", asked)
	}

	requests := h.provider.Requests()
	if len(requests) != 2 {
		t.Fatalf("the provider received %d requests, want 2", len(requests))
	}
	first, second := requests[0], requests[1]
	var parameters map[string]int
	if err := json.Unmarshal(first.Parameters, &parameters); err != nil || !reflect.DeepEqual(parameters, map[string]int{"max_tokens": 512}) {
		t.Errorf("the parameters of the first request = %s, want the ones of the spec", first.Parameters)
	}
	if first.Model != "example-model-2026-01-01" ||
		first.Instructions != "Look the order up before answering." || len(first.Tools) != 2 ||
		first.Tools[0].Name != "lookup_order" || first.Tools[1].Name != "refund_order" ||
		len(first.Messages) != 1 || first.Messages[0].Blocks[0].Text != "Where is my order? "+canaryInput {
		t.Errorf("the first request = %+v", first)
	}
	if len(second.Messages) != 3 || second.Messages[1].Role != model.RoleAssistant || second.Messages[2].Role != model.RoleUser {
		t.Fatalf("the second request holds %+v", second.Messages)
	}
	result := second.Messages[2].Blocks[0].ToolResult
	if result == nil || result.CallID != "call-1" || result.IsError || result.Content != h.adapter.answers["lookup_order"] {
		t.Errorf("the result sent to the model = %+v", result)
	}
	for _, request := range requests {
		written, _ := json.Marshal(request)
		if bytes.Contains(written, []byte(canaryEndUser)) {
			t.Errorf("a request to the model holds the claims of the end user")
		}
	}

	if got := h.actions(); !reflect.DeepEqual(got, []string{"run.started", "run.running", "run.tool_called", "run.completed"}) {
		t.Errorf("audit actions = %v", got)
	}
	entries := h.auditEntries()
	called, completed := entries[2], entries[3]
	wantRefs := map[string]string{"agent": h.agent, "version": h.hash, "run": id, "step": "1", "outcome": "executed", "tool": "lookup_order"}
	if called.Actor != "control-plane" || !reflect.DeepEqual(called.Refs, wantRefs) ||
		len(called.Digests) != 2 || called.Digests["arguments"] == "" || called.Digests["result"] == "" {
		t.Errorf("run.tool_called = %+v", called)
	}
	if !reflect.DeepEqual(completed.Refs, map[string]string{"agent": h.agent, "version": h.hash, "run": id}) || completed.Digests["result"] == "" {
		t.Errorf("run.completed = %+v", completed)
	}
	h.wantNoContentInAudit()

	history := h.history(id)
	binary, err := proto.Marshal(history)
	if err != nil {
		t.Fatal(err)
	}
	h.wantNoContent("the history of the workflow", binary)
	if !bytes.Contains(binary, []byte(h.tenant)) || !bytes.Contains(binary, []byte("tool_use")) {
		t.Errorf("the history does not hold what the search would find: the tenant and a stop reason")
	}
	h.verifyAudit()

	if *update {
		written, err := protojson.MarshalOptions{Multiline: true, Indent: "  "}.Marshal(history)
		if err != nil {
			t.Fatal(err)
		}
		// The name of a sticky task queue starts with the name of the host.
		if host, err := os.Hostname(); err == nil && host != "" {
			written = bytes.ReplaceAll(written, []byte(host), []byte("worker-host"))
		}
		if err := os.WriteFile(historyFixture, append(written, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAHistoryKeptAsAFixtureReplays(t *testing.T) {
	replayer := worker.NewWorkflowReplayer()
	replayer.RegisterWorkflowWithOptions((&workflows{options: DefaultOptions()}).Run, workflow.RegisterOptions{Name: temporal.RunWorkflow})
	if err := replayer.ReplayWorkflowHistoryFromJSONFile(nil, historyFixture); err != nil {
		t.Errorf("the workflow no longer replays the stored history: %v", err)
	}

	// A workflow that takes another path through the same run must be
	// refused, or the replay above would prove nothing.
	changed := worker.NewWorkflowReplayer()
	changed.RegisterWorkflowWithOptions(func(ctx workflow.Context, in temporal.RunInput) error {
		ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Second})
		return workflow.ExecuteActivity(ctx, activityEnd, endInput{Tenant: in.Tenant, Run: in.Run}).Get(ctx, nil)
	}, workflow.RegisterOptions{Name: temporal.RunWorkflow})
	if err := changed.ReplayWorkflowHistoryFromJSONFile(nil, historyFixture); err == nil {
		t.Errorf("a workflow that does not begin the run replayed the stored history")
	}

	stored, err := os.ReadFile(historyFixture)
	if err != nil {
		t.Fatal(err)
	}
	for _, canary := range canaries {
		if bytes.Contains(stored, []byte(canary)) {
			t.Errorf("the fixture holds %s", canary)
		}
	}
}

func TestARunThatReachesItsStepBudgetIsStopped(t *testing.T) {
	turns := make([]fake.Turn, 5)
	for i := range turns {
		turns[i] = callsTurn(toolCall("call-1", "lookup_order", lookupArgument))
	}
	h := newHarness(t, setup{maxSteps: 2, turns: turns})
	id := h.start("Where is my order?")
	shown := h.wait(id)
	h.wantEnd(shown, run.StateStopped, run.ReasonMaxSteps)
	if len(shown.Steps) != 2 || shown.Usage.ModelCalls != 2 || shown.Result != nil {
		t.Errorf("steps = %d, model calls = %d, result = %s; want two steps, two calls, no result", len(shown.Steps), shown.Usage.ModelCalls, text(shown.Result))
	}
	if got := h.actions(); !reflect.DeepEqual(got, []string{"run.started", "run.running", "run.tool_called", "run.tool_called", "run.stopped"}) {
		t.Errorf("audit actions = %v", got)
	}
	entries := h.auditEntries()
	if entries[4].Refs["reason"] != "max_steps" {
		t.Errorf("run.stopped = %+v", entries[4])
	}
	h.verifyAudit()
}

func TestAnActionWithMoreCallsThanStepsLeftIsCutToTheBudget(t *testing.T) {
	h := newHarness(t, setup{maxSteps: 2, turns: []fake.Turn{callsTurn(
		toolCall("call-1", "lookup_order", lookupArgument),
		toolCall("call-2", "lookup_order", lookupArgument),
		toolCall("call-3", "lookup_order", lookupArgument),
	)}})
	id := h.start("Where is my order?")
	shown := h.wait(id)
	h.wantEnd(shown, run.StateStopped, run.ReasonMaxSteps)
	if len(shown.Steps) != 2 || shown.Usage.ModelCalls != 1 || len(h.adapter.received()) != 2 {
		t.Errorf("steps = %d, model calls = %d, calls of the adapter = %d; want two steps, one model call, two calls",
			len(shown.Steps), shown.Usage.ModelCalls, len(h.adapter.received()))
	}
	h.verifyAudit()
}

func TestAnOpaqueBlockAndTheArgumentsOfACallKeepTheCharactersTheModelWrote(t *testing.T) {
	const opaque = `{"type":"thinking","signature":"a<b>&c"}`
	const arguments = `{"order_id":"A<1>&2"}`
	first := callsTurn(toolCall("call-1", "lookup_order", arguments))
	first.Blocks = append([]model.Block{{Kind: model.BlockOpaque, Opaque: json.RawMessage(opaque)}}, first.Blocks...)
	h := newHarness(t, setup{turns: []fake.Turn{first, answerTurn("The order has shipped.")}})
	id := h.start("Where is my order?")
	h.wantEnd(h.wait(id), run.StateCompleted, "")

	requests := h.provider.Requests()
	if len(requests) != 2 || len(requests[1].Messages) != 3 {
		t.Fatalf("the provider received %+v", requests)
	}
	sent := requests[1].Messages[1].Blocks
	if len(sent) != 2 || string(sent[0].Opaque) != opaque || string(sent[1].ToolCall.Arguments) != arguments {
		t.Errorf("the response went back to the model as %+v", sent)
	}
	if received := h.adapter.received(); len(received) != 1 || string(received[0].Arguments) != arguments {
		t.Errorf("the adapter received %+v", received)
	}
}

func TestARunThatReachesItsCostBudgetIsStopped(t *testing.T) {
	turns := make([]fake.Turn, 5)
	for i := range turns {
		turns[i] = callsTurn(toolCall("call-1", "lookup_order", lookupArgument))
		turns[i].Cost = model.Cost{Micros: 600_000, Currency: "USD"}
	}
	h := newHarness(t, setup{maxCost: 1, turns: turns})
	id := h.start("Where is my order?")
	shown := h.wait(id)
	h.wantEnd(shown, run.StateStopped, run.ReasonMaxCost)
	// 0.6 of a minor unit is under the budget of 1 and 1.2 is over it, so
	// the run passes the budget by the one call that crossed it.
	if shown.Usage.ModelCalls != 2 || shown.Cost.Micros != 1_200_000 || len(shown.Steps) != 2 {
		t.Errorf("model calls = %d, cost = %d, steps = %d", shown.Usage.ModelCalls, shown.Cost.Micros, len(shown.Steps))
	}
	h.verifyAudit()
}

func TestACallOfAToolOutsideTheSpecIsRefusedAndTheRunContinues(t *testing.T) {
	h := newHarness(t, setup{turns: []fake.Turn{
		callsTurn(
			toolCall("call-1", "drop_tables", `{"schema":"control"}`),
			toolCall("call-2", "Drop Tables; --", `{}`),
			toolCall("call-3", "run_input", `{}`),
		),
		answerTurn("I cannot do that."),
	}})
	id := h.start("Remove everything.")
	shown := h.wait(id)
	h.wantEnd(shown, run.StateCompleted, "")
	if len(shown.Steps) != 4 {
		t.Fatalf("steps = %+v, want three refusals and the answer", shown.Steps)
	}
	for i, wantTool := range []string{"drop_tables", "<absent>", "<absent>"} {
		step := shown.Steps[i]
		if step.Outcome != "refused" || text(step.Reason) != "unknown_tool" || text(step.Tool) != wantTool ||
			step.ToolType != nil || step.Effect != nil || step.Host != nil || text(step.BindingSet) != "test" || len(step.Resources) != 0 {
			t.Errorf("step %d = %+v, want a refusal with the tool %s", i+1, step, wantTool)
		}
	}
	var stored int
	if err := h.app.QueryRow(context.Background(), `SELECT count(*) FROM control.run_steps WHERE tenant = $1 AND tool LIKE 'Drop%'`, h.tenant).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("a name outside the naming rule is stored in %d steps (%v)", stored, err)
	}
	if len(h.adapter.received()) != 0 {
		t.Errorf("the adapter was called")
	}
	if got := h.actions(); !reflect.DeepEqual(got, []string{"run.started", "run.running", "run.tool_refused", "run.tool_refused", "run.tool_refused", "run.completed"}) {
		t.Errorf("audit actions = %v", got)
	}
	for _, e := range h.auditEntries() {
		if _, named := e.Refs["tool"]; named {
			t.Errorf("an audit entry names a tool the spec does not declare: %+v", e)
		}
	}
	answers := h.provider.Requests()[1].Messages[2].Blocks
	if len(answers) != 3 || !answers[0].ToolResult.IsError || answers[1].ToolResult.CallID != "call-2" || !answers[2].ToolResult.IsError {
		t.Errorf("the model was sent %+v, want three errors in the order of the calls", answers)
	}
	h.verifyAudit()
}

func TestARunStartedWithoutClaimsAsksForACredentialWithoutThem(t *testing.T) {
	for name, body := range map[string]map[string]any{
		"no claims":       {"input": "Where is my order?"},
		"an empty object": {"input": "Where is my order?", "end_user": map[string]any{}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, setup{turns: lookupScript()})
			h.wantEnd(h.wait(h.startWith(body)), run.StateCompleted, "")
			asked := h.asked.received()
			if len(asked) != 1 || asked[0].EndUser != nil {
				t.Errorf("the source of credentials was asked %+v, want one call without claims of an end user", asked)
			}
		})
	}
}

func TestACallWhoseCredentialIsNotIssuedFailsAndTheRunContinues(t *testing.T) {
	for _, reason := range []tool.Reason{tool.ReasonNoSecret, tool.ReasonKeyTooShort} {
		t.Run(string(reason), func(t *testing.T) {
			h := newHarness(t, setup{turns: lookupScript(), credentialReason: reason})
			id := h.start("Where is my order? " + canaryInput)
			shown := h.wait(id)
			h.wantEnd(shown, run.StateCompleted, "")
			h.waitClosed(id)

			if len(shown.Steps) != 2 {
				t.Fatalf("steps = %+v, want the failed call and the answer", shown.Steps)
			}
			step := shown.Steps[0]
			if step.Outcome != "failed" || text(step.Reason) != string(reason) || text(step.Tool) != "lookup_order" ||
				text(step.ToolType) != "http" || text(step.BindingSet) != "test" || text(step.Host) != "orders.example.com" {
				t.Errorf("step 1 = %+v, want a call that failed with %s", step, reason)
			}
			if len(h.asked.received()) != 1 || len(h.adapter.received()) != 0 {
				t.Errorf("the source was asked %d times and the adapter called %d times, want 1 and 0",
					len(h.asked.received()), len(h.adapter.received()))
			}

			if got := h.actions(); !reflect.DeepEqual(got, []string{"run.started", "run.running", "run.tool_called", "run.completed"}) {
				t.Errorf("audit actions = %v", got)
			}
			wantRefs := map[string]string{"agent": h.agent, "version": h.hash, "run": id, "step": "1",
				"outcome": "failed", "reason": string(reason), "tool": "lookup_order"}
			if called := h.auditEntries()[2]; !reflect.DeepEqual(called.Refs, wantRefs) {
				t.Errorf("run.tool_called = %+v", called)
			}
			result := h.provider.Requests()[1].Messages[2].Blocks[0].ToolResult
			if result == nil || !result.IsError || result.Content != "the credential of the call could not be issued" {
				t.Errorf("the result sent to the model = %+v, want an error that names no reference", result)
			}
			h.wantNoContentInAudit()
			binary, err := proto.Marshal(h.history(id))
			if err != nil {
				t.Fatal(err)
			}
			h.wantNoContent("the history of the workflow", binary)
			h.verifyAudit()
		})
	}
}

func TestWithTheIssuerComposedTheAdapterReceivesARunTokenOfTheRun(t *testing.T) {
	h := newHarness(t, setup{turns: lookupScript(), issuer: true})
	id := h.start("Where is my order? " + canaryInput)
	h.wantEnd(h.wait(id), run.StateCompleted, "")
	h.waitClosed(id)

	received := h.adapter.received()
	if len(received) != 1 {
		t.Fatalf("the adapter received %d calls, want 1", len(received))
	}
	token := received[0].Credential.Token
	var claims struct {
		jwt.RegisteredClaims
		Tenant  string          `json:"tenant"`
		Agent   string          `json:"agent"`
		Version string          `json:"version"`
		Run     string          `json:"run"`
		Step    int             `json:"step"`
		Tool    string          `json:"tool"`
		EndUser json.RawMessage `json:"end_user"`
	}
	_, err := jwt.ParseWithClaims(token, &claims, func(*jwt.Token) (any, error) { return []byte(bindingKey), nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired())
	if err != nil {
		t.Fatalf("the token of the call does not verify with the key of the binding: %v", err)
	}
	if claims.Tenant != h.tenant || claims.Agent != h.agent || claims.Version != h.hash || claims.Run != id ||
		claims.Step != 1 || claims.Tool != "lookup_order" || string(claims.EndUser) != endUserClaims {
		t.Errorf("claims = %+v (end_user %s), want the call of step 1 of the run and the claims of its end user", claims, claims.EndUser)
	}

	if got := h.actions(); !reflect.DeepEqual(got, []string{"run.started", "run.running", "credential.issued", "run.tool_called", "run.completed"}) {
		t.Errorf("audit actions = %v", got)
	}
	var issued int
	err = h.app.QueryRow(context.Background(), `SELECT count(*) FROM control.credentials
		WHERE tenant = $1 AND id = $2 AND run = $3 AND step = 1 AND tool = 'lookup_order' AND binding_set = 'test'`,
		h.tenant, claims.ID, id).Scan(&issued)
	if err != nil || issued != 1 {
		t.Errorf("%d credentials are recorded under the identifier of the token (%v), want 1", issued, err)
	}

	signature := token[strings.LastIndex(token, ".")+1:]
	wantAbsent := func(where string, data []byte) {
		t.Helper()
		for name, secret := range map[string]string{"the token": token, "its signature": signature, "the key": bindingKey} {
			if bytes.Contains(data, []byte(secret)) {
				t.Errorf("%s holds %s", where, name)
			}
		}
	}
	for _, e := range h.auditEntries() {
		written, _ := json.Marshal(e)
		wantAbsent("the audit entry "+e.Action, written)
	}
	h.wantNoContentInAudit()
	for _, request := range h.provider.Requests() {
		written, _ := json.Marshal(request)
		wantAbsent("a request to the model", written)
	}
	binary, err := proto.Marshal(h.history(id))
	if err != nil {
		t.Fatal(err)
	}
	wantAbsent("the history of the workflow", binary)
	h.wantNoContent("the history of the workflow", binary)
	h.verifyAudit()
}

func TestACallWithASensitiveEffectIsRefusedAndTheRunContinues(t *testing.T) {
	h := newHarness(t, setup{turns: []fake.Turn{
		callsTurn(
			toolCall("call-1", "refund_order", `{"order_id":"`+canaryOrder+`","amount":500,"currency":"USD"}`),
			toolCall("call-2", "lookup_order", `{"order_id":7}`),
			toolCall("call-3", "refund_order", `{"order_id":"A-1002"}`),
		),
		answerTurn("The refund needs an approval."),
	}})
	id := h.start("Refund my order.")
	shown := h.wait(id)
	h.wantEnd(shown, run.StateCompleted, "")
	if len(shown.Steps) != 4 {
		t.Fatalf("steps = %+v", shown.Steps)
	}

	sensitive := shown.Steps[0]
	if sensitive.Outcome != "refused" || text(sensitive.Reason) != "sensitive_effect" || text(sensitive.Tool) != "refund_order" ||
		text(sensitive.ToolType) != "http" || text(sensitive.Effect) != "write" || text(sensitive.BindingSet) != "test" ||
		text(sensitive.Host) != "orders.example.com" ||
		!reflect.DeepEqual(sensitive.Resources, []shownResource{{Type: "order", Ref: canaryOrder}}) {
		t.Errorf("the sensitive call = %+v, want a refusal with its access record and its reference", sensitive)
	}
	for i, name := range map[int]string{1: "lookup_order", 2: "refund_order"} {
		step := shown.Steps[i]
		if step.Outcome != "refused" || text(step.Reason) != "invalid_arguments" || text(step.Tool) != name || len(step.Resources) != 0 {
			t.Errorf("step %d = %+v, want a refusal for its arguments without a reference", i+1, step)
		}
	}
	var references int
	if err := h.app.QueryRow(context.Background(), `SELECT count(*) FROM control.run_step_resources WHERE tenant = $1`, h.tenant).Scan(&references); err != nil || references != 1 {
		t.Errorf("%d resource references stored (%v), want the one of the sensitive call", references, err)
	}
	if received := h.adapter.received(); len(received) != 0 {
		t.Errorf("the adapter was called: %+v", received)
	}
	if got := h.actions(); !reflect.DeepEqual(got, []string{"run.started", "run.running", "run.tool_refused", "run.tool_refused", "run.tool_refused", "run.completed"}) {
		t.Errorf("audit actions = %v", got)
	}
	if refused := h.auditEntries()[2]; refused.Refs["reason"] != "sensitive_effect" || refused.Refs["tool"] != "refund_order" {
		t.Errorf("run.tool_refused = %+v", refused)
	}
	h.wantNoContentInAudit()
	binary, err := proto.Marshal(h.history(id))
	if err != nil {
		t.Fatal(err)
	}
	h.wantNoContent("the history of the workflow", binary)
	h.verifyAudit()
}

func TestAnAnswerTheLoopCannotUseFailsTheRun(t *testing.T) {
	cases := map[string]struct {
		stop   model.StopReason
		reason string
	}{
		"a refusal of the model":            {model.StopRefusal, run.ReasonModelRefusal},
		"an answer cut at max_tokens":       {model.StopMaxTokens, run.ReasonOutputTruncated},
		"an answer cut by the context size": {model.StopContextWindowExceeded, run.ReasonOutputTruncated},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			turn := answerTurn("I can")
			turn.StopReason = tc.stop
			h := newHarness(t, setup{turns: []fake.Turn{turn}})
			id := h.start("Where is my order?")
			shown := h.wait(id)
			h.wantEnd(shown, run.StateFailed, tc.reason)
			if shown.Result != nil || len(shown.Steps) != 0 || shown.Usage.ModelCalls != 1 {
				t.Errorf("result = %s, steps = %d, model calls = %d", text(shown.Result), len(shown.Steps), shown.Usage.ModelCalls)
			}
			if got := h.actions(); !reflect.DeepEqual(got, []string{"run.started", "run.running", "run.failed"}) {
				t.Errorf("audit actions = %v", got)
			}
			h.verifyAudit()
		})
	}
}

func TestARetryableErrorOfTheProviderIsRetried(t *testing.T) {
	turn := answerTurn("The order has shipped.")
	turn.Error = &fake.TurnError{Retryable: true, Times: 2}
	h := newHarness(t, setup{turns: []fake.Turn{turn}})
	id := h.start("Where is my order?")
	shown := h.wait(id)
	h.wantEnd(shown, run.StateCompleted, "")
	if requests := len(h.provider.Requests()); requests != 3 || shown.Usage.ModelCalls != 1 {
		t.Errorf("the provider received %d requests and %d calls are recorded, want 3 and 1", requests, shown.Usage.ModelCalls)
	}
	h.verifyAudit()
}

func TestAnErrorOfTheProviderEndsTheRun(t *testing.T) {
	cases := map[string]struct {
		setup    func() setup
		requests int
	}{
		"an error that is not retryable ends it at once": {
			func() setup { return setup{turns: []fake.Turn{{Error: &fake.TurnError{Retryable: false}}}} }, 1,
		},
		"a retryable error ends it after the attempts of the call": {
			func() setup { return setup{turns: []fake.Turn{{Error: &fake.TurnError{Retryable: true}}}} }, 3,
		},
		"a provider name without a registration ends it before any call": {
			func() setup { return setup{turns: lookupScript(), noProvider: true} }, 0,
		},
		"a cost in another currency ends it": {
			func() setup {
				turn := answerTurn("The order has shipped.")
				turn.Cost.Currency = "EUR"
				return setup{turns: []fake.Turn{turn}}
			}, 1,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, tc.setup())
			id := h.start("Where is my order?")
			shown := h.wait(id)
			h.wantEnd(shown, run.StateFailed, run.ReasonModelError)
			if requests := len(h.provider.Requests()); requests != tc.requests {
				t.Errorf("the provider received %d requests, want %d", requests, tc.requests)
			}
			if shown.Usage.ModelCalls != 0 || len(shown.Steps) != 0 {
				t.Errorf("model calls = %d, steps = %d; want none recorded", shown.Usage.ModelCalls, len(shown.Steps))
			}
			h.waitClosed(id)
			binary, err := proto.Marshal(h.history(id))
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(binary, []byte("scripted to fail")) {
				t.Errorf("the history holds the text of the error of the provider")
			}
			h.verifyAudit()
		})
	}
}

// Each action of the loop is executed again after the run ended, as an
// activity whose completion was lost would be.
func TestAnActivityExecutedTwiceLeavesOneRecord(t *testing.T) {
	h := newHarness(t, setup{turns: lookupScript()})
	id := h.start("Where is my order?")
	h.wantEnd(h.wait(id), run.StateCompleted, "")
	h.waitClosed(id)
	before := h.count()
	ctx := context.Background()

	if begun, err := h.loop.Begin(ctx, h.tenant, id); err != nil || !begun.Ended {
		t.Errorf("Begin again = %+v, %v; want a run that ended", begun, err)
	}
	if out, err := h.loop.CallModel(ctx, h.tenant, id, 1); err != nil || out.StopReason != model.StopToolUse || out.ToolCalls != 1 || out.CostMicros != 250 {
		t.Errorf("CallModel again = %+v, %v; want the recorded call", out, err)
	}
	if out, err := h.loop.CallTool(ctx, h.tenant, id, run.CallRef{ModelCall: 1, Index: 0, Step: 1}); err != nil || out.Outcome != tool.OutcomeExecuted {
		t.Errorf("CallTool again = %+v, %v; want the recorded step", out, err)
	}
	if err := h.loop.Finish(ctx, h.tenant, id, 2, 2); err != nil {
		t.Errorf("Finish again: %v", err)
	}
	if err := h.loop.End(ctx, h.tenant, id, run.StateFailed, run.ReasonInternal); err != nil {
		t.Errorf("End after the run completed: %v", err)
	}

	if after := h.count(); !reflect.DeepEqual(after, before) {
		t.Errorf("rows: before %v, after %v", before, after)
	}
	if len(h.adapter.received()) != 1 || len(h.provider.Requests()) != 2 {
		t.Errorf("the adapter was called %d times and the provider %d, want 1 and 2", len(h.adapter.received()), len(h.provider.Requests()))
	}
	h.wantEnd(h.get(id), run.StateCompleted, "")
	h.verifyAudit()
}

// Two executions of one tool call that both reach the tool and both record:
// the record keeps one row for the step, one for each reference, and one
// audit entry.
func TestTwoExecutionsOfOneToolCallLeaveOneStepAndOneAuditEntry(t *testing.T) {
	h := newHarness(t, setup{turns: lookupScript(), noWorker: true})
	id := h.start("Where is my order?")
	ctx := context.Background()
	if _, err := h.loop.Begin(ctx, h.tenant, id); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, err := h.loop.CallModel(ctx, h.tenant, id, 1); err != nil {
		t.Fatalf("CallModel: %v", err)
	}
	before := h.count()

	h.adapter.mu.Lock()
	h.adapter.held = true
	h.adapter.mu.Unlock()
	ref := run.CallRef{ModelCall: 1, Index: 0, Step: 1}
	var wg sync.WaitGroup
	outcomes := make([]run.StepOutcome, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Go(func() { outcomes[i], errs[i] = h.loop.CallTool(ctx, h.tenant, id, ref) })
	}
	// Both executions reached the tool, so neither found a record to return.
	for range 2 {
		select {
		case <-h.adapter.entered:
		case <-time.After(10 * time.Second):
			t.Fatal("the adapter was not called twice")
		}
	}
	h.adapter.release <- struct{}{}
	wg.Wait()

	for i := range 2 {
		if errs[i] != nil || outcomes[i].Outcome != tool.OutcomeExecuted {
			t.Errorf("execution %d = %+v, %v", i, outcomes[i], errs[i])
		}
	}
	received := h.adapter.received()
	if len(received) != 2 || received[0].IdempotencyKey != received[1].IdempotencyKey {
		t.Errorf("the adapter received %d calls; want two under one key", len(received))
	}
	after := h.count()
	for table, added := range map[string]int{"control.run_steps": 1, "control.run_step_resources": 1, "control.run_content": 2, "audit.entries": 1} {
		if after[table]-before[table] != added {
			t.Errorf("%s: %d rows added, want %d", table, after[table]-before[table], added)
		}
	}
	h.verifyAudit()
}

func TestARunCompletesAfterItsWorkerStoppedInTheMiddle(t *testing.T) {
	h := newHarness(t, setup{turns: []fake.Turn{
		callsTurn(toolCall("call-1", "lookup_order", lookupArgument), toolCall("call-2", "lookup_order", `{"order_id":"A-1002"}`)),
		answerTurn("Both orders have shipped."),
	}})
	h.adapter.mu.Lock()
	h.adapter.held = true
	h.adapter.mu.Unlock()

	id := h.start("Where are my orders?")
	select {
	case <-h.adapter.entered:
	case <-time.After(30 * time.Second):
		t.Fatalf("the first tool call did not reach the adapter; worker log:\n%s", h.logs.String())
	}
	// The first worker stops while the call of step 1 is inside the tool, and
	// its attempt never reports. A second worker takes the run over.
	h.worker.Stop()
	if state := h.get(id).State; state != run.StateRunning {
		t.Fatalf("state = %s after the worker stopped, want running", state)
	}
	h.startWorker()

	shown := h.wait(id)
	h.wantEnd(shown, run.StateCompleted, "")
	if len(shown.Steps) != 3 || shown.Steps[0].Outcome != "executed" || shown.Steps[1].Outcome != "executed" {
		t.Fatalf("steps = %+v", shown.Steps)
	}

	keys := map[string]map[string]int{}
	for _, call := range h.adapter.received() {
		order := string(call.Arguments)
		if keys[order] == nil {
			keys[order] = map[string]int{}
		}
		keys[order][call.IdempotencyKey]++
	}
	first, second := keys[lookupArgument], keys[`{"order_id":"A-1002"}`]
	if len(first) != 1 || first[tool.IdempotencyKey(h.tenant, id, 1)] < 2 {
		t.Errorf("step 1 was dispatched as %v, want more than once under its one key", first)
	}
	if len(second) != 1 || second[tool.IdempotencyKey(h.tenant, id, 2)] != 1 {
		t.Errorf("step 2 was dispatched as %v, want once under its key", second)
	}
	if got := h.actions(); !reflect.DeepEqual(got, []string{"run.started", "run.running", "run.tool_called", "run.tool_called", "run.completed"}) {
		t.Errorf("audit actions = %v", got)
	}
	h.verifyAudit()
}

func TestStartingTheWorkflowOfOneRunTwiceStartsOneWorkflow(t *testing.T) {
	h := newHarness(t, setup{turns: lookupScript()})
	id := h.start("Where is my order?")
	ctx := context.Background()
	describe := func() string {
		t.Helper()
		described, err := h.sdk.DescribeWorkflow(ctx, id, "")
		if err != nil {
			t.Fatalf("describe the workflow: %v", err)
		}
		return described.WorkflowExecution.RunID
	}
	first := describe()

	if err := h.starter.Start(ctx, h.tenant, id); err != nil {
		t.Fatalf("a second start: %v", err)
	}
	if again := describe(); again != first {
		t.Errorf("a second start gave the execution %s, the first %s", again, first)
	}

	h.wantEnd(h.wait(id), run.StateCompleted, "")
	h.waitClosed(id)
	before := h.count()
	if err := h.starter.Start(ctx, h.tenant, id); err != nil {
		t.Fatalf("a start after the run ended: %v", err)
	}
	time.Sleep(500 * time.Millisecond)
	if again := describe(); again != first {
		t.Errorf("a start after the run ended gave the execution %s, the first %s", again, first)
	}
	if after := h.count(); !reflect.DeepEqual(after, before) {
		t.Errorf("rows: before %v, after %v", before, after)
	}
	if len(h.provider.Requests()) != 2 {
		t.Errorf("the provider received %d requests, want the two of the one run", len(h.provider.Requests()))
	}
}

func TestWithTheEngineUnreachableARunIsRecordedAsFailed(t *testing.T) {
	// A port that was open and is closed again: nothing listens on it.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()

	h := newHarness(t, setup{turns: lookupScript(), noWorker: true, address: address})
	rec := h.do(http.MethodPost, "/v1/agents/"+h.agent+"/versions/"+h.hash+"/runs", map[string]any{"input": "Where is my order?"})
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), apierror.CodeRunNotStarted) {
		t.Fatalf("status = %d, want 503 run_not_started; body %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), address) {
		t.Errorf("the answer holds the address of the engine: %s", rec.Body.String())
	}
	var id string
	if err := h.app.QueryRow(context.Background(), `SELECT id FROM control.runs WHERE tenant = $1`, h.tenant).Scan(&id); err != nil {
		t.Fatalf("the run is not recorded: %v", err)
	}
	h.wantEnd(h.get(id), run.StateFailed, run.ReasonNotStarted)
	if got := h.actions(); !reflect.DeepEqual(got, []string{"run.started", "run.failed"}) {
		t.Errorf("audit actions = %v", got)
	}
	h.verifyAudit()
}
