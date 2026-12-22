package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"

	"github.com/AndersonMonteiro/cursus/internal/spec"
)

type Outcome string

const (
	OutcomeExecuted Outcome = "executed"
	OutcomeRefused  Outcome = "refused"
	OutcomeFailed   Outcome = "failed"
)

type Reason string

// A refusal is a condition of the call that did not hold. A failure is a
// call that could not be carried out or whose result could not be accepted.
const (
	ReasonUnknownTool      Reason = "unknown_tool"
	ReasonInvalidArguments Reason = "invalid_arguments"
	ReasonNoBinding        Reason = "no_binding"
	ReasonOutsideAllowlist Reason = "outside_allowlist"

	ReasonInvalidToolSchema Reason = "invalid_tool_schema"
	ReasonNoAdapter         Reason = "no_adapter"
	ReasonAdapterError      Reason = "adapter_error"
	ReasonInvalidResult     Reason = "invalid_result"
	ReasonNoSecret          Reason = "no_secret"
	ReasonKeyTooShort       Reason = "key_too_short"
)

// Request is one tool call of one step of a run. Tool and Arguments come
// from the model. EndUser holds the claims the client passed when it started
// the run, and is empty when it passed none.
type Request struct {
	Tenant    string
	Agent     string
	Version   string
	Run       string
	Step      int
	Set       string
	EndUser   json.RawMessage
	Spec      *spec.Spec
	Tool      string
	Arguments json.RawMessage
}

// Result is how a call ended, with the fields of the access record. ToolType
// and Effect are empty when the tool is not in the spec, and Host when the
// set has no binding. Detail explains a refusal or a failure to the model
// and may quote the arguments or the answer of the tool, so it is content.
type Result struct {
	Outcome         Outcome
	Reason          Reason
	Detail          string
	Output          json.RawMessage
	UntrustedOutput bool
	ToolType        string
	Effect          string
	BindingSet      string
	Host            string
	Resources       []spec.ResourceReference
	IdempotencyKey  string
}

type Dispatcher struct {
	registry    *Registry
	bindings    Bindings
	credentials Credentials
}

func NewDispatcher(registry *Registry, bindings Bindings, credentials Credentials) *Dispatcher {
	return &Dispatcher{registry: registry, bindings: bindings, credentials: credentials}
}

// Dispatch carries out one call, or ends it before the adapter when a
// condition fails, in the order ADR-0008 states. The error is for a source
// that could not be read; a refusal and a failure are results.
func (d *Dispatcher) Dispatch(ctx context.Context, r Request) (Result, error) {
	res := Result{BindingSet: r.Set, IdempotencyKey: IdempotencyKey(r.Tenant, r.Run, r.Step)}
	end := func(outcome Outcome, reason Reason, detail string) (Result, error) {
		res.Outcome, res.Reason, res.Detail = outcome, reason, detail
		return res, nil
	}

	tool, ok := r.Spec.Tools[r.Tool]
	if !ok {
		return end(OutcomeRefused, ReasonUnknownTool, "the spec declares no such tool")
	}
	res.ToolType, res.Effect, res.UntrustedOutput = tool.Type, tool.Effect.Kind, tool.UntrustedOutput

	switch err := tool.CheckArguments(r.Arguments); {
	case err == nil:
	case isSchemaError(err):
		return end(OutcomeFailed, ReasonInvalidToolSchema, err.Error())
	case isViolation(err):
		return end(OutcomeRefused, ReasonInvalidArguments, err.Error())
	default:
		return Result{}, fmt.Errorf("check the arguments of %s: %w", r.Tool, err)
	}
	resources, err := tool.ReadResources(r.Arguments)
	if err != nil {
		if !isViolation(err) {
			return Result{}, fmt.Errorf("read the resources of %s: %w", r.Tool, err)
		}
		return end(OutcomeRefused, ReasonInvalidArguments, err.Error())
	}
	res.Resources = resources

	binding, found, err := d.bindings.Binding(ctx, r.Tenant, r.Agent, r.Set, r.Tool)
	if err != nil {
		return Result{}, fmt.Errorf("read the %s binding of %s: %w", r.Set, r.Tool, err)
	}
	if !found {
		return end(OutcomeRefused, ReasonNoBinding, "the "+r.Set+" set has no binding for the tool")
	}
	address, err := url.Parse(binding.URL)
	if err != nil {
		return Result{}, fmt.Errorf("the %s binding of %s holds no URL: %w", r.Set, r.Tool, err)
	}
	res.Host = address.Hostname()
	if !slices.Contains(r.Spec.Allowlists.Domains, res.Host) {
		return end(OutcomeRefused, ReasonOutsideAllowlist, "the version does not list the host of the binding")
	}

	adapter, ok := d.registry.adapters[tool.Type]
	if !ok {
		return end(OutcomeFailed, ReasonNoAdapter, "no adapter is registered for the type "+tool.Type)
	}
	// Before the call: a tool whose answer could never be accepted is not
	// asked to act.
	if err := tool.CheckSchemas(); err != nil {
		return end(OutcomeFailed, ReasonInvalidToolSchema, err.Error())
	}

	credential, err := d.credentials.Credential(ctx, r, binding)
	var notIssued *CredentialError
	if errors.As(err, &notIssued) {
		// The text of the error may name the secret reference, and Detail goes
		// to the model.
		return end(OutcomeFailed, notIssued.Reason, "the credential of the call could not be issued")
	}
	if err != nil {
		return Result{}, fmt.Errorf("issue the credential of the call: %w", err)
	}
	output, err := adapter.Call(ctx, Call{
		Name:           r.Tool,
		Tool:           tool,
		Arguments:      r.Arguments,
		Binding:        binding,
		Credential:     credential,
		IdempotencyKey: res.IdempotencyKey,
	})
	if err != nil {
		// The error of an adapter may hold an address or a credential, and
		// Detail goes to the model.
		return end(OutcomeFailed, ReasonAdapterError, "the tool could not be called")
	}
	switch err := tool.CheckResult(output); {
	case err == nil:
	case isViolation(err):
		return end(OutcomeFailed, ReasonInvalidResult, err.Error())
	default:
		return Result{}, fmt.Errorf("check the result of %s: %w", r.Tool, err)
	}
	res.Outcome, res.Output = OutcomeExecuted, output
	return res, nil
}

func isSchemaError(err error) bool {
	var serr *spec.SchemaError
	return errors.As(err, &serr)
}

func isViolation(err error) bool {
	var verr *spec.ValidationError
	return errors.As(err, &verr)
}
