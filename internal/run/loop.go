package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AndersonMonteiro/cursus/internal/audit"
	"github.com/AndersonMonteiro/cursus/internal/guardrail"
	"github.com/AndersonMonteiro/cursus/internal/model"
	"github.com/AndersonMonteiro/cursus/internal/spec"
	"github.com/AndersonMonteiro/cursus/internal/tool"
)

// ErrNoRun is returned for a run that is not stored. Repeating the call
// does not help.
var ErrNoRun = errors.New("run: the run is not stored")

// ErrModelRetryable is returned when the provider failed in a way a later
// attempt may not meet. It carries nothing of what the provider said.
var ErrModelRetryable = errors.New("run: the provider failed and the call may be repeated")

// Loop holds what each action of the decision function does. Every method
// is safe to repeat: one that already left its record returns what the
// record says and acts no second time.
type Loop struct {
	store      *Store
	providers  *model.Registry
	pipeline   guardrail.Pipeline
	dispatcher *tool.Dispatcher
	bindings   tool.Bindings
	policy     Policy
}

func NewLoop(store *Store, providers *model.Registry, pipeline guardrail.Pipeline, dispatcher *tool.Dispatcher, bindings tool.Bindings, policy Policy) *Loop {
	return &Loop{store: store, providers: providers, pipeline: pipeline, dispatcher: dispatcher, bindings: bindings, policy: policy}
}

// Begun is what the loop starts from. Ended is set for a run that reached a
// final state before the loop began, which then does nothing.
type Begun struct {
	Budgets Budgets
	Ended   bool
}

func (l *Loop) load(ctx context.Context, q querier, tenant, id string) (runRow, *spec.Spec, error) {
	r, found, err := loadRun(ctx, q, tenant, id)
	if err != nil {
		return runRow{}, nil, err
	}
	if !found {
		return runRow{}, nil, ErrNoRun
	}
	s, err := loadSpec(ctx, q, tenant, r)
	if err != nil {
		return runRow{}, nil, err
	}
	return r, s, nil
}

// Begin moves the run from accepted to running.
func (l *Loop) Begin(ctx context.Context, tenant, id string) (Begun, error) {
	var out Begun
	err := l.store.inTx(ctx, func(tx pgx.Tx) error {
		r, s, err := l.load(ctx, tx, tenant, id)
		if err != nil {
			return err
		}
		out.Budgets = Budgets{MaxSteps: s.Budgets.MaxSteps, MaxCost: s.Budgets.MaxCost.Amount}
		if _, err := l.store.transition(ctx, tx, tenant, r, StateAccepted, StateRunning, nil, nil); err != nil {
			return err
		}
		r, _, err = loadRun(ctx, tx, tenant, id)
		out.Ended = terminal(r.State)
		return err
	})
	return out, err
}

// CallModel makes model call seq of the run through the guardrail pipeline
// and records it with the content of the response.
func (l *Loop) CallModel(ctx context.Context, tenant, id string, seq int) (ModelOutcome, error) {
	pool := l.store.pool
	r, s, err := l.load(ctx, pool, tenant, id)
	if err != nil {
		return ModelOutcome{}, err
	}
	if out, found, err := loadModelOutcome(ctx, pool, tenant, id, seq); err != nil || found {
		return out, err
	}
	provider, registered := l.providers.Provider(s.Model.Provider)
	if !registered {
		l.store.logger.ErrorContext(ctx, "no provider is registered under the name of the spec", "run", id, "provider", s.Model.Provider)
		return ModelOutcome{Failure: ReasonModelError}, nil
	}
	request, err := conversation(ctx, pool, tenant, id, s, seq)
	if err != nil {
		return ModelOutcome{}, err
	}

	response, err := l.pipeline.Call(ctx, request, provider.Call)
	if err != nil {
		if ctx.Err() != nil {
			return ModelOutcome{}, ctx.Err()
		}
		// The text of the error may quote the request, so only its class is logged.
		l.store.logger.ErrorContext(ctx, "the provider failed", "run", id, "model_call", seq, "retryable", model.IsRetryable(err))
		if model.IsRetryable(err) {
			return ModelOutcome{}, ErrModelRetryable
		}
		return ModelOutcome{Failure: ReasonModelError}, nil
	}
	blocks, usable := usableResponse(response, s.Budgets.MaxCost.Currency)
	if !usable {
		l.store.logger.ErrorContext(ctx, "the provider gave a response the loop cannot use", "run", id, "model_call", seq)
		return ModelOutcome{Failure: ReasonModelError}, nil
	}

	err = l.store.inTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO control.run_model_calls (tenant, run, seq, request_id, stop_reason,
				input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens, cost_micros, currency, occurred_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) ON CONFLICT DO NOTHING`,
			tenant, id, seq, response.RequestID, string(response.StopReason),
			response.Usage.InputTokens, response.Usage.OutputTokens, response.Usage.CacheCreationTokens, response.Usage.CacheReadTokens,
			response.Cost.Micros, response.Cost.Currency, l.store.storedTime())
		if err != nil {
			return fmt.Errorf("store the model call: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return errNoWrite
		}
		_, err = insertContent(ctx, tx, tenant, id, contentModelResponse, int64(seq), blocks)
		return err
	})
	if err != nil {
		return ModelOutcome{}, err
	}
	out, found, err := loadModelOutcome(ctx, pool, tenant, id, seq)
	if err == nil && !found {
		err = fmt.Errorf("model call %d of run %s left no record", seq, r.ID)
	}
	return out, err
}

// usableResponse returns the blocks of a response as they are stored, or
// false for a response that breaks what the interface states (ADR-0010).
func usableResponse(r model.Response, currency string) ([]byte, bool) {
	calls := r.ToolCalls()
	u := r.Usage
	switch {
	case !r.StopReason.Known(),
		(r.StopReason == model.StopToolUse) != (len(calls) > 0),
		r.Cost.Micros < 0 || r.Cost.Currency != currency,
		u.InputTokens < 0 || u.OutputTokens < 0 || u.CacheCreationTokens < 0 || u.CacheReadTokens < 0:
		return nil, false
	}
	for _, call := range calls {
		if call.ID == "" {
			return nil, false
		}
	}
	blocks := r.Blocks
	if blocks == nil {
		blocks = []model.Block{}
	}
	stored, err := json.Marshal(blocks)
	if err != nil {
		return nil, false
	}
	return stored, true
}

func loadModelOutcome(ctx context.Context, q querier, tenant, id string, seq int) (ModelOutcome, bool, error) {
	var out ModelOutcome
	var stop string
	err := q.QueryRow(ctx, `SELECT stop_reason, cost_micros FROM control.run_model_calls
		WHERE tenant = $1 AND run = $2 AND seq = $3`, tenant, id, seq).Scan(&stop, &out.CostMicros)
	if errors.Is(err, pgx.ErrNoRows) {
		return ModelOutcome{}, false, nil
	}
	if err != nil {
		return ModelOutcome{}, false, fmt.Errorf("read the model call: %w", err)
	}
	blocks, err := loadBlocks(ctx, q, tenant, id, seq)
	if err != nil {
		return ModelOutcome{}, false, err
	}
	out.StopReason = model.StopReason(stop)
	out.ToolCalls = len(model.Response{Blocks: blocks}.ToolCalls())
	return out, true, nil
}

func loadBlocks(ctx context.Context, q querier, tenant, id string, seq int) ([]model.Block, error) {
	stored, found, err := loadContent(ctx, q, tenant, id, contentModelResponse, int64(seq))
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("the response of model call %d of run %s is not stored", seq, id)
	}
	var blocks []model.Block
	if err := json.Unmarshal(stored, &blocks); err != nil {
		return nil, fmt.Errorf("the response of model call %d of run %s does not decode", seq, id)
	}
	return blocks, nil
}

// conversation builds the request of model call seq from the stored content:
// the input, then each earlier response followed by the results of its tool
// calls. The claims of the end user are not part of it.
func conversation(ctx context.Context, q querier, tenant, id string, s *spec.Spec, seq int) (model.Request, error) {
	input, found, err := loadContent(ctx, q, tenant, id, contentInput, 0)
	if err != nil {
		return model.Request{}, err
	}
	if !found {
		return model.Request{}, fmt.Errorf("the input of run %s is not stored", id)
	}
	responses, err := loadContents(ctx, q, tenant, id, contentModelResponse)
	if err != nil {
		return model.Request{}, err
	}
	results, err := loadContents(ctx, q, tenant, id, contentToolResult)
	if err != nil {
		return model.Request{}, err
	}

	request := model.Request{
		Model:        s.Model.ID,
		Parameters:   s.Model.Parameters,
		Instructions: s.Instructions,
		Messages:     []model.Message{{Role: model.RoleUser, Blocks: []model.Block{{Kind: model.BlockText, Text: inputText(input)}}}},
	}
	for _, name := range slices.Sorted(maps.Keys(s.Tools)) {
		t := s.Tools[name]
		request.Tools = append(request.Tools, model.Tool{Name: name, Description: t.Description, InputSchema: t.InputSchema})
	}

	step := int64(0)
	for call := 1; call < seq; call++ {
		var blocks []model.Block
		if err := json.Unmarshal(responses[int64(call)], &blocks); err != nil {
			return model.Request{}, fmt.Errorf("the response of model call %d of run %s is not stored", call, id)
		}
		request.Messages = append(request.Messages, model.Message{Role: model.RoleAssistant, Blocks: blocks})
		calls := model.Response{Blocks: blocks}.ToolCalls()
		if len(calls) == 0 {
			continue
		}
		answers := model.Message{Role: model.RoleUser}
		for range calls {
			step++
			var result model.ToolResult
			if err := json.Unmarshal(results[step], &result); err != nil {
				return model.Request{}, fmt.Errorf("the result of step %d of run %s is not stored", step, id)
			}
			answers.Blocks = append(answers.Blocks, model.Block{Kind: model.BlockToolResult, ToolResult: &result})
		}
		request.Messages = append(request.Messages, answers)
	}
	return request, nil
}

// inputText gives the model an input that is a string as its text, and any
// other value as the JSON it was sent as.
func inputText(input []byte) string {
	var text string
	if err := json.Unmarshal(input, &text); err == nil {
		return text
	}
	return string(input)
}

// StepOutcome is what the loop keeps of one tool call.
type StepOutcome struct {
	Outcome tool.Outcome
	Reason  tool.Reason
}

// CallTool carries out one tool call of a model call, or refuses it, and
// records the step with its access record.
func (l *Loop) CallTool(ctx context.Context, tenant, id string, ref CallRef) (StepOutcome, error) {
	pool := l.store.pool
	r, s, err := l.load(ctx, pool, tenant, id)
	if err != nil {
		return StepOutcome{}, err
	}
	if out, found, err := loadStepOutcome(ctx, pool, tenant, id, ref.Step); err != nil || found {
		return out, err
	}
	blocks, err := loadBlocks(ctx, pool, tenant, id, ref.ModelCall)
	if err != nil {
		return StepOutcome{}, err
	}
	calls := model.Response{Blocks: blocks}.ToolCalls()
	if ref.Index < 0 || ref.Index >= len(calls) {
		return StepOutcome{}, fmt.Errorf("model call %d of run %s holds no tool call %d", ref.ModelCall, id, ref.Index)
	}
	call := calls[ref.Index]

	started := l.store.storedTime()
	result, err := l.evaluate(ctx, tenant, r, s, ref.Step, call)
	if err != nil {
		return StepOutcome{}, err
	}
	ended := l.store.storedTime()

	_, declared := s.Tools[call.Name]
	err = l.store.inTx(ctx, func(tx pgx.Tx) error {
		return l.store.recordToolCall(ctx, tx, tenant, r, ref.Step, call, declared, result, started, ended)
	})
	if err != nil {
		return StepOutcome{}, err
	}
	out, found, err := loadStepOutcome(ctx, pool, tenant, id, ref.Step)
	if err == nil && !found {
		err = fmt.Errorf("step %d of run %s left no record", ref.Step, id)
	}
	return out, err
}

// evaluate asks the policy and then dispatches. A call the policy refuses
// never reaches dispatch, so its adapter is not called.
func (l *Loop) evaluate(ctx context.Context, tenant string, r runRow, s *spec.Spec, step int64, call model.ToolCall) (tool.Result, error) {
	request := tool.Request{
		Tenant: tenant, Agent: r.Agent, Version: r.Hash, Run: r.ID, Step: int(step),
		Set: bindingSetTest, Spec: s, Tool: call.Name, Arguments: call.Arguments,
	}
	if t, declared := s.Tools[call.Name]; declared {
		if refused, reason, detail := l.policy.Evaluate(call.Name, t); refused {
			return l.refused(ctx, request, t, reason, detail)
		}
	}
	return l.dispatcher.Dispatch(ctx, request)
}

// refused builds the result of a call the policy refused, with the access
// record a dispatched call would carry. The arguments are checked first: a
// reference is read only from arguments that satisfy the input schema
// (ADR-0008), so a call with other arguments is refused for them.
func (l *Loop) refused(ctx context.Context, r tool.Request, t spec.Tool, reason tool.Reason, detail string) (tool.Result, error) {
	result := tool.Result{
		Outcome: tool.OutcomeRefused, Reason: reason, Detail: detail,
		UntrustedOutput: t.UntrustedOutput, ToolType: t.Type, Effect: t.Effect.Kind, BindingSet: r.Set,
		IdempotencyKey: tool.IdempotencyKey(r.Tenant, r.Run, r.Step),
	}
	invalid := func(err error) (tool.Result, error) {
		var schema *spec.SchemaError
		var violation *spec.ValidationError
		switch {
		case errors.As(err, &schema):
			result.Outcome, result.Reason, result.Detail = tool.OutcomeFailed, tool.ReasonInvalidToolSchema, "the input schema of the tool does not compile"
		case errors.As(err, &violation):
			result.Reason, result.Detail = tool.ReasonInvalidArguments, err.Error()
		default:
			return tool.Result{}, fmt.Errorf("check the arguments of %s: %w", r.Tool, err)
		}
		return result, nil
	}
	if err := t.CheckArguments(r.Arguments); err != nil {
		return invalid(err)
	}
	resources, err := t.ReadResources(r.Arguments)
	if err != nil {
		return invalid(err)
	}
	result.Resources = resources

	binding, found, err := l.bindings.Binding(ctx, r.Tenant, r.Agent, r.Set, r.Tool)
	if err != nil {
		return tool.Result{}, fmt.Errorf("read the binding of %s: %w", r.Tool, err)
	}
	if found {
		if address, err := url.Parse(binding.URL); err == nil {
			result.Host = address.Hostname()
		}
	}
	return result, nil
}

func loadStepOutcome(ctx context.Context, q querier, tenant, id string, step int64) (StepOutcome, bool, error) {
	var outcome string
	var reason *string
	err := q.QueryRow(ctx, `SELECT outcome, reason FROM control.run_steps
		WHERE tenant = $1 AND run = $2 AND step = $3`, tenant, id, step).Scan(&outcome, &reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return StepOutcome{}, false, nil
	}
	if err != nil {
		return StepOutcome{}, false, fmt.Errorf("read the step: %w", err)
	}
	out := StepOutcome{Outcome: tool.Outcome(outcome)}
	if reason != nil {
		out.Reason = tool.Reason(*reason)
	}
	return out, true, nil
}

func optional(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// recordToolCall writes the step, its resource references, its content, and
// its audit entry. When the step is already recorded it writes nothing.
func (s *Store) recordToolCall(ctx context.Context, tx pgx.Tx, tenant string, r runRow, step int64, call model.ToolCall, declared bool, result tool.Result, started, ended time.Time) error {
	// A name the spec does not declare was written by the model.
	var name *string
	if declared || spec.ValidToolName(call.Name) {
		name = &call.Name
	}
	tag, err := tx.Exec(ctx, `INSERT INTO control.run_steps (tenant, run, step, kind, tool, outcome, reason,
			tool_type, effect, binding_set, host, started_at, ended_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) ON CONFLICT DO NOTHING`,
		tenant, r.ID, step, stepToolCall, name, string(result.Outcome), optional(string(result.Reason)),
		optional(result.ToolType), optional(result.Effect), result.BindingSet, optional(result.Host), started, ended)
	if err != nil {
		return fmt.Errorf("store the step: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errNoWrite
	}
	for position, resource := range result.Resources {
		_, err := tx.Exec(ctx, `INSERT INTO control.run_step_resources (tenant, run, step, position, resource_type, resource_ref)
			VALUES ($1, $2, $3, $4, $5, $6)`, tenant, r.ID, step, position, resource.Type, resource.Ref)
		if err != nil {
			return fmt.Errorf("store the resources of the step: %w", err)
		}
	}

	answer := model.ToolResult{CallID: call.ID, Content: result.Detail, IsError: true}
	if result.Outcome == tool.OutcomeExecuted {
		answer.Content, answer.IsError = string(result.Output), false
	}
	stored, err := json.Marshal(answer)
	if err != nil {
		return fmt.Errorf("write the result of the step: %w", err)
	}
	argumentsDigest, err := insertContent(ctx, tx, tenant, r.ID, contentToolArguments, step, call.Arguments)
	if err != nil {
		return err
	}
	resultDigest, err := insertContent(ctx, tx, tenant, r.ID, contentToolResult, step, stored)
	if err != nil {
		return err
	}

	action := actionToolCalled
	if result.Outcome == tool.OutcomeRefused {
		action = actionToolRefused
	}
	refs := map[string]string{
		"agent": r.Agent, "version": r.Hash, "run": r.ID,
		"step": strconv.FormatInt(step, 10), "outcome": string(result.Outcome),
	}
	if result.Reason != "" {
		refs["reason"] = string(result.Reason)
	}
	if declared {
		refs["tool"] = call.Name
	}
	_, err = s.audit.Append(ctx, tx, audit.Entry{
		Tenant: tenant, Actor: controlPlane, Action: action, Refs: refs,
		Digests: map[string]string{"arguments": argumentsDigest, "result": resultDigest},
	})
	if err != nil {
		return fmt.Errorf("record the step: %w", err)
	}
	return nil
}

// Finish records the answer of the model as the last step of the run and
// its result, and moves the run to completed.
func (l *Loop) Finish(ctx context.Context, tenant, id string, modelCall int, step int64) error {
	return l.store.inTx(ctx, func(tx pgx.Tx) error {
		r, found, err := loadRun(ctx, tx, tenant, id)
		if err != nil {
			return err
		}
		if !found {
			return ErrNoRun
		}
		if r.State != StateRunning {
			return errNoWrite
		}
		blocks, err := loadBlocks(ctx, tx, tenant, id, modelCall)
		if err != nil {
			return err
		}
		var answer strings.Builder
		for _, b := range blocks {
			if b.Kind == model.BlockText {
				answer.WriteString(b.Text)
			}
		}
		at := l.store.storedTime()
		tag, err := tx.Exec(ctx, `INSERT INTO control.run_steps (tenant, run, step, kind, outcome, started_at, ended_at)
			VALUES ($1, $2, $3, $4, $5, $6, $6) ON CONFLICT DO NOTHING`, tenant, id, step, stepAnswer, string(tool.OutcomeExecuted), at)
		if err != nil {
			return fmt.Errorf("store the answer step: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return errNoWrite
		}
		digest, err := insertContent(ctx, tx, tenant, id, contentResult, 0, []byte(answer.String()))
		if err != nil {
			return err
		}
		written, err := l.store.transition(ctx, tx, tenant, r, StateRunning, StateCompleted, nil,
			endEntry(tenant, r, StateCompleted, nil, map[string]string{"result": digest}))
		if err == nil && !written {
			return errNoWrite
		}
		return err
	})
}

// End moves a running run to stopped or failed with its reason.
func (l *Loop) End(ctx context.Context, tenant, id, state, reason string) error {
	if state != StateStopped && state != StateFailed {
		return fmt.Errorf("run: a loop ends a run as stopped or failed, not as %q", state)
	}
	return l.store.inTx(ctx, func(tx pgx.Tx) error {
		r, found, err := loadRun(ctx, tx, tenant, id)
		if err != nil {
			return err
		}
		if !found {
			return ErrNoRun
		}
		written, err := l.store.transition(ctx, tx, tenant, r, StateRunning, state, &reason, endEntry(tenant, r, state, &reason, nil))
		if err == nil && !written {
			return errNoWrite
		}
		return err
	})
}
