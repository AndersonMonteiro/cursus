package run

import "github.com/AndersonMonteiro/cursus/internal/model"

// Budgets are the limits of the version: MaxCost is in the minor unit of its
// currency, as the spec writes it.
type Budgets struct {
	MaxSteps int64
	MaxCost  int64
}

// ModelOutcome is what the loop keeps of one model call. Failure is the
// reason the run fails with when the call gave no usable response.
type ModelOutcome struct {
	StopReason model.StopReason
	ToolCalls  int
	CostMicros int64
	Failure    string
}

// State is what the decision reads. It holds counts and identifiers and no
// content of the run, since the workflow keeps it in its history.
type State struct {
	Budgets    Budgets
	Steps      int64
	CostMicros int64
	ModelCalls int
	// Answer is the model call the loop has not acted on yet.
	Answer *ModelOutcome
}

type ActionKind string

const (
	ActionCallModel ActionKind = "call_model"
	ActionDispatch  ActionKind = "dispatch"
	ActionFinish    ActionKind = "finish"
	ActionStop      ActionKind = "stop"
	ActionFail      ActionKind = "fail"
)

// CallRef names one tool call of a model call, with the step it takes.
type CallRef struct {
	ModelCall int
	Index     int
	Step      int64
}

// Action is the next thing the loop does. Calls holds one or more tool
// calls, which the loop dispatches one at a time and in order.
type Action struct {
	Kind      ActionKind
	ModelCall int
	Calls     []CallRef
	Step      int64
	Reason    string
}

// Decide maps the state of a run to its next action. The budgets are checked
// before each model call and nowhere else, so a run passes max_cost by at
// most one call and max_steps by at most the calls of one action.
func Decide(s State) Action {
	if a := s.Answer; a != nil {
		switch {
		case a.Failure != "":
			return Action{Kind: ActionFail, Reason: a.Failure}
		case a.StopReason == model.StopToolUse && a.ToolCalls > 0:
			calls := make([]CallRef, a.ToolCalls)
			for i := range calls {
				calls[i] = CallRef{ModelCall: s.ModelCalls, Index: i, Step: s.Steps + int64(i) + 1}
			}
			return Action{Kind: ActionDispatch, Calls: calls}
		case a.StopReason == model.StopEndTurn:
			return Action{Kind: ActionFinish, ModelCall: s.ModelCalls, Step: s.Steps + 1}
		case a.StopReason == model.StopMaxTokens || a.StopReason == model.StopContextWindowExceeded:
			return Action{Kind: ActionFail, Reason: ReasonOutputTruncated}
		case a.StopReason == model.StopRefusal:
			return Action{Kind: ActionFail, Reason: ReasonModelRefusal}
		default:
			return Action{Kind: ActionFail, Reason: ReasonInternal}
		}
	}
	if s.Steps >= s.Budgets.MaxSteps {
		return Action{Kind: ActionStop, Reason: ReasonMaxSteps}
	}
	if s.CostMicros/model.MicrosPerMinorUnit >= s.Budgets.MaxCost {
		return Action{Kind: ActionStop, Reason: ReasonMaxCost}
	}
	return Action{Kind: ActionCallModel, ModelCall: s.ModelCalls + 1}
}

// AfterModelCall is the state once a model call has answered.
func (s State) AfterModelCall(o ModelOutcome) State {
	s.ModelCalls++
	s.CostMicros += o.CostMicros
	s.Answer = &o
	return s
}

// AfterDispatch is the state once every call of an action took its step.
func (s State) AfterDispatch(calls int) State {
	s.Steps += int64(calls)
	s.Answer = nil
	return s
}
