package run

import (
	"reflect"
	"testing"

	"github.com/AndersonMonteiro/cursus/internal/model"
	"github.com/AndersonMonteiro/cursus/internal/spec"
)

var budgets = Budgets{MaxSteps: 4, MaxCost: 10}

func TestDecideMapsTheStateOfARunToItsNextAction(t *testing.T) {
	answer := func(o ModelOutcome) *ModelOutcome { return &o }
	cases := map[string]struct {
		state State
		want  Action
	}{
		"a run that has not called the model calls it": {
			State{Budgets: budgets},
			Action{Kind: ActionCallModel, ModelCall: 1},
		},
		"after its tool calls a run calls the model again": {
			State{Budgets: budgets, Steps: 2, CostMicros: 400, ModelCalls: 1},
			Action{Kind: ActionCallModel, ModelCall: 2},
		},
		"one tool call takes the next step": {
			State{Budgets: budgets, Steps: 2, ModelCalls: 2, Answer: answer(ModelOutcome{StopReason: model.StopToolUse, ToolCalls: 1})},
			Action{Kind: ActionDispatch, Calls: []CallRef{{ModelCall: 2, Index: 0, Step: 3}}},
		},
		"three tool calls take three steps in order": {
			State{Budgets: budgets, Steps: 1, ModelCalls: 1, Answer: answer(ModelOutcome{StopReason: model.StopToolUse, ToolCalls: 3})},
			Action{Kind: ActionDispatch, Calls: []CallRef{{1, 0, 2}, {1, 1, 3}, {1, 2, 4}}},
		},
		"an answer finishes the run and takes one step": {
			State{Budgets: budgets, Steps: 3, ModelCalls: 2, Answer: answer(ModelOutcome{StopReason: model.StopEndTurn})},
			Action{Kind: ActionFinish, ModelCall: 2, Step: 4},
		},
		"an answer is taken even when the cost budget is spent": {
			State{Budgets: budgets, Steps: 3, CostMicros: 99 * model.MicrosPerMinorUnit, ModelCalls: 2, Answer: answer(ModelOutcome{StopReason: model.StopEndTurn})},
			Action{Kind: ActionFinish, ModelCall: 2, Step: 4},
		},
		"more tool calls than steps left, the action is cut to the steps left": {
			State{Budgets: budgets, Steps: 2, ModelCalls: 2, Answer: answer(ModelOutcome{StopReason: model.StopToolUse, ToolCalls: 50})},
			Action{Kind: ActionDispatch, Calls: []CallRef{{2, 0, 3}, {2, 1, 4}}},
		},
		"tool calls with no step left, the run stops": {
			State{Budgets: budgets, Steps: 4, ModelCalls: 2, Answer: answer(ModelOutcome{StopReason: model.StopToolUse, ToolCalls: 2})},
			Action{Kind: ActionStop, Reason: ReasonMaxSteps},
		},
		"the steps of the budget taken, the run stops": {
			State{Budgets: budgets, Steps: 4, ModelCalls: 2},
			Action{Kind: ActionStop, Reason: ReasonMaxSteps},
		},
		"more steps than the budget, the run stops": {
			State{Budgets: budgets, Steps: 6, ModelCalls: 2},
			Action{Kind: ActionStop, Reason: ReasonMaxSteps},
		},
		"the cost of the budget reached, the run stops": {
			State{Budgets: budgets, Steps: 1, CostMicros: 10 * model.MicrosPerMinorUnit, ModelCalls: 1},
			Action{Kind: ActionStop, Reason: ReasonMaxCost},
		},
		"one micro under the cost of the budget, the run goes on": {
			State{Budgets: budgets, Steps: 1, CostMicros: 10*model.MicrosPerMinorUnit - 1, ModelCalls: 1},
			Action{Kind: ActionCallModel, ModelCall: 2},
		},
		"both budgets spent, the steps are named": {
			State{Budgets: budgets, Steps: 4, CostMicros: 10 * model.MicrosPerMinorUnit, ModelCalls: 1},
			Action{Kind: ActionStop, Reason: ReasonMaxSteps},
		},
		"a budget of no step stops before the first call": {
			State{Budgets: Budgets{MaxSteps: 0, MaxCost: 10}},
			Action{Kind: ActionStop, Reason: ReasonMaxSteps},
		},
		"the largest cost budget does not overflow": {
			State{Budgets: Budgets{MaxSteps: 4, MaxCost: 1<<63 - 1}, CostMicros: 1<<63 - 1},
			Action{Kind: ActionCallModel, ModelCall: 1},
		},
		"a refusal of the model fails the run": {
			State{Budgets: budgets, ModelCalls: 1, Answer: answer(ModelOutcome{StopReason: model.StopRefusal})},
			Action{Kind: ActionFail, Reason: ReasonModelRefusal},
		},
		"a truncated answer fails the run": {
			State{Budgets: budgets, ModelCalls: 1, Answer: answer(ModelOutcome{StopReason: model.StopMaxTokens})},
			Action{Kind: ActionFail, Reason: ReasonOutputTruncated},
		},
		"an answer cut by the context window fails the run": {
			State{Budgets: budgets, ModelCalls: 1, Answer: answer(ModelOutcome{StopReason: model.StopContextWindowExceeded})},
			Action{Kind: ActionFail, Reason: ReasonOutputTruncated},
		},
		"a model call that failed fails the run with its reason": {
			State{Budgets: budgets, ModelCalls: 1, Answer: answer(ModelOutcome{Failure: ReasonModelError})},
			Action{Kind: ActionFail, Reason: ReasonModelError},
		},
		"a failure is read before the stop reason": {
			State{Budgets: budgets, ModelCalls: 1, Answer: answer(ModelOutcome{StopReason: model.StopEndTurn, Failure: ReasonInternal})},
			Action{Kind: ActionFail, Reason: ReasonInternal},
		},
		"tool_use without a tool call fails the run": {
			State{Budgets: budgets, ModelCalls: 1, Answer: answer(ModelOutcome{StopReason: model.StopToolUse})},
			Action{Kind: ActionFail, Reason: ReasonInternal},
		},
		"a stop reason outside the interface fails the run": {
			State{Budgets: budgets, ModelCalls: 1, Answer: answer(ModelOutcome{StopReason: "pause_turn"})},
			Action{Kind: ActionFail, Reason: ReasonInternal},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := Decide(tc.state); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Decide = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A run driven by Decide alone: two tool calls, then one, then the answer.
func TestTheStateAdvancesThroughARun(t *testing.T) {
	outcomes := []ModelOutcome{
		{StopReason: model.StopToolUse, ToolCalls: 2, CostMicros: 300},
		{StopReason: model.StopToolUse, ToolCalls: 1, CostMicros: 500},
		{StopReason: model.StopEndTurn, CostMicros: 200},
	}
	state := State{Budgets: budgets}
	var steps []int64
	for {
		action := Decide(state)
		switch action.Kind {
		case ActionCallModel:
			state = state.AfterModelCall(outcomes[action.ModelCall-1])
			continue
		case ActionDispatch:
			for _, call := range action.Calls {
				steps = append(steps, call.Step)
			}
			state = state.AfterDispatch(len(action.Calls))
			continue
		case ActionFinish:
			steps = append(steps, action.Step)
		default:
			t.Fatalf("the run ended with %+v", action)
		}
		break
	}
	if !reflect.DeepEqual(steps, []int64{1, 2, 3, 4}) {
		t.Errorf("steps = %v, want 1 to 4", steps)
	}
	if state.CostMicros != 1000 || state.ModelCalls != 3 {
		t.Errorf("state = %+v, want the cost of three calls", state)
	}
}

func TestARunThatOnlyCallsToolsStopsAtItsStepBudget(t *testing.T) {
	state := State{Budgets: budgets}
	for calls := 0; ; calls++ {
		action := Decide(state)
		if action.Kind == ActionStop {
			if action.Reason != ReasonMaxSteps || state.Steps != 4 || calls != 8 {
				t.Errorf("stopped with %q after %d steps", action.Reason, state.Steps)
			}
			return
		}
		if calls > 20 {
			t.Fatal("the run does not stop")
		}
		if action.Kind == ActionCallModel {
			state = state.AfterModelCall(ModelOutcome{StopReason: model.StopToolUse, ToolCalls: 1})
		} else {
			state = state.AfterDispatch(len(action.Calls))
		}
	}
}

func TestThePolicyRefusesOnlyAToolWithASensitiveEffect(t *testing.T) {
	sensitive := spec.Tool{Effect: spec.Effect{Kind: "write", Sensitive: &spec.Sensitive{Quantity: "/amount"}}}
	refused, reason, detail := RefuseSensitive{}.Evaluate("refund_order", sensitive)
	if !refused || reason != ReasonSensitiveEffect || detail == "" {
		t.Errorf("Evaluate = %v, %q, %q; want a refusal as sensitive_effect", refused, reason, detail)
	}
	for _, kind := range []string{"read", "write", "send"} {
		if refused, reason, _ := (RefuseSensitive{}).Evaluate("lookup_order", spec.Tool{Effect: spec.Effect{Kind: kind}}); refused || reason != "" {
			t.Errorf("a tool that only declares %s was refused as %q", kind, reason)
		}
	}
}

func TestTheDigestOfContentCoversItsSalt(t *testing.T) {
	salt := []byte("0123456789abcdef0123456789abcdef")
	// printf '21:cursus.run-content/v1,32:0123456789abcdef0123456789abcdef,8:"A-1001",' | shasum -a 256
	const want = "sha256:56c8ba1c04d60e44f4573a39905734e88ec309e289765c860bf0dd2e4f0a96cd"
	if got := contentDigest(salt, []byte(`"A-1001"`)); got != want {
		t.Errorf("contentDigest = %s, want %s", got, want)
	}
	other := []byte("abcdef0123456789abcdef0123456789")
	if contentDigest(salt, []byte(`"A-1001"`)) == contentDigest(other, []byte(`"A-1001"`)) {
		t.Errorf("two salts gave one digest")
	}
	if contentDigest(salt, []byte("ab")) == contentDigest(append(salt[:31:31], 'a'), []byte("b")) {
		t.Errorf("the salt and the content are not kept apart")
	}
	first, err := newSalt()
	if err != nil || len(first) != saltBytes {
		t.Fatalf("newSalt = %d bytes, %v", len(first), err)
	}
	second, _ := newSalt()
	if string(first) == string(second) {
		t.Errorf("two salts are equal")
	}
}
