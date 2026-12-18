// Package runtime holds the workflow that drives a run and the activities
// it calls, each a thin shell over internal/run (ADR-0009).
package runtime

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	sdk "go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/AndersonMonteiro/cursus/internal/run"
	"github.com/AndersonMonteiro/cursus/internal/temporal"
)

// The names activities are registered and called under. Runs in flight are
// bound to them.
const (
	activityBegin     = "run.begin"
	activityCallModel = "run.call_model"
	activityCallTool  = "run.call_tool"
	activityFinish    = "run.finish"
	activityEnd       = "run.end"
)

// The types of the errors an activity returns. An error carries its type
// and a fixed text, never the text of its cause, since it is kept in
// workflow history.
const (
	errorNoRun    = "no_run"
	errorProvider = "provider"
	errorInternal = "internal"
)

// Options are the timeouts and retries of the activities (ADR-0009).
type Options struct {
	// RecordTimeout bounds one attempt of an activity that only reads and
	// writes records.
	RecordTimeout time.Duration
	// ModelTimeout bounds one attempt of a model call, and ModelAttempts the
	// attempts before the run fails with model_error.
	ModelTimeout  time.Duration
	ModelAttempts int32
	// ToolTimeout bounds one attempt of a tool call.
	ToolTimeout time.Duration
	// RetryInterval is the wait before the second attempt of any activity. It
	// doubles with each attempt up to MaxRetryInterval.
	RetryInterval    time.Duration
	MaxRetryInterval time.Duration
}

func DefaultOptions() Options {
	return Options{
		RecordTimeout:    10 * time.Second,
		ModelTimeout:     2 * time.Minute,
		ModelAttempts:    5,
		ToolTimeout:      time.Minute,
		RetryInterval:    time.Second,
		MaxRetryInterval: time.Minute,
	}
}

type modelCallInput struct {
	Tenant string
	Run    string
	Seq    int
}

type toolCallInput struct {
	Tenant string
	Run    string
	Call   run.CallRef
}

type finishInput struct {
	Tenant    string
	Run       string
	ModelCall int
	Step      int64
}

type endInput struct {
	Tenant string
	Run    string
	State  string
	Reason string
}

type workflows struct {
	options Options
}

// Run drives one run from accepted to its final state. Everything it keeps
// between activities is a count or an identifier.
func (w *workflows) Run(ctx workflow.Context, in temporal.RunInput) error {
	retry := func(attempts int32) *sdk.RetryPolicy {
		return &sdk.RetryPolicy{
			InitialInterval:    w.options.RetryInterval,
			BackoffCoefficient: 2,
			MaximumInterval:    w.options.MaxRetryInterval,
			MaximumAttempts:    attempts,
		}
	}
	// Zero attempts is no limit: an activity that records is retried until
	// the database answers, since a run that cannot be recorded cannot end.
	record := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: w.options.RecordTimeout, RetryPolicy: retry(0)})
	modelCall := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: w.options.ModelTimeout, RetryPolicy: retry(w.options.ModelAttempts)})
	toolCall := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: w.options.ToolTimeout, RetryPolicy: retry(0)})

	var begun run.Begun
	if err := workflow.ExecuteActivity(record, activityBegin, in).Get(ctx, &begun); err != nil {
		return err
	}
	if begun.Ended {
		return nil
	}

	state := run.State{Budgets: begun.Budgets}
	for {
		action := run.Decide(state)
		switch action.Kind {
		case run.ActionCallModel:
			var outcome run.ModelOutcome
			err := workflow.ExecuteActivity(modelCall, activityCallModel,
				modelCallInput{Tenant: in.Tenant, Run: in.Run, Seq: action.ModelCall}).Get(ctx, &outcome)
			if err != nil {
				reason, ends := failureOf(err)
				if !ends {
					return err
				}
				outcome = run.ModelOutcome{Failure: reason}
			}
			state = state.AfterModelCall(outcome)
		case run.ActionDispatch:
			// One at a time and in order. Dispatching the calls of an action
			// together would start here.
			for _, call := range action.Calls {
				var outcome run.StepOutcome
				err := workflow.ExecuteActivity(toolCall, activityCallTool,
					toolCallInput{Tenant: in.Tenant, Run: in.Run, Call: call}).Get(ctx, &outcome)
				if err != nil {
					return err
				}
			}
			state = state.AfterDispatch(len(action.Calls))
		case run.ActionFinish:
			return workflow.ExecuteActivity(record, activityFinish,
				finishInput{Tenant: in.Tenant, Run: in.Run, ModelCall: action.ModelCall, Step: action.Step}).Get(ctx, nil)
		case run.ActionStop:
			return workflow.ExecuteActivity(record, activityEnd,
				endInput{Tenant: in.Tenant, Run: in.Run, State: run.StateStopped, Reason: action.Reason}).Get(ctx, nil)
		default:
			reason := action.Reason
			if action.Kind != run.ActionFail {
				reason = run.ReasonInternal
			}
			return workflow.ExecuteActivity(record, activityEnd,
				endInput{Tenant: in.Tenant, Run: in.Run, State: run.StateFailed, Reason: reason}).Get(ctx, nil)
		}
	}
}

// failureOf gives the reason a run fails with when a model call ended in an
// error, after its retries. It reports false for an error that is not of
// the call, such as a cancelled workflow.
func failureOf(err error) (string, bool) {
	var application *sdk.ApplicationError
	if !errors.As(err, &application) {
		var timeout *sdk.TimeoutError
		if errors.As(err, &timeout) {
			return run.ReasonModelError, true
		}
		return "", false
	}
	switch application.Type() {
	case errorProvider:
		return run.ReasonModelError, true
	case errorNoRun:
		return "", false
	default:
		return run.ReasonInternal, true
	}
}

type activities struct {
	loop   *run.Loop
	logger *slog.Logger
}

// failure turns an error of the loop into the error of the activity. The
// cause is logged here and left out, so nothing a database or a provider
// said reaches workflow history.
func (a *activities) failure(ctx context.Context, err error) error {
	info := activity.GetInfo(ctx)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, run.ErrNoRun):
		return sdk.NewNonRetryableApplicationError("the run is not stored", errorNoRun, nil)
	case errors.Is(err, run.ErrModelRetryable):
		return sdk.NewApplicationError("the provider failed", errorProvider)
	default:
		a.logger.ErrorContext(ctx, "an activity failed", "activity", info.ActivityType.Name,
			"run", info.WorkflowExecution.ID, "attempt", info.Attempt, "error", err.Error())
		return sdk.NewApplicationError("the activity failed", errorInternal)
	}
}

func (a *activities) Begin(ctx context.Context, in temporal.RunInput) (run.Begun, error) {
	out, err := a.loop.Begin(ctx, in.Tenant, in.Run)
	return out, a.failure(ctx, err)
}

func (a *activities) CallModel(ctx context.Context, in modelCallInput) (run.ModelOutcome, error) {
	out, err := a.loop.CallModel(ctx, in.Tenant, in.Run, in.Seq)
	return out, a.failure(ctx, err)
}

func (a *activities) CallTool(ctx context.Context, in toolCallInput) (run.StepOutcome, error) {
	out, err := a.loop.CallTool(ctx, in.Tenant, in.Run, in.Call)
	return out, a.failure(ctx, err)
}

func (a *activities) Finish(ctx context.Context, in finishInput) error {
	return a.failure(ctx, a.loop.Finish(ctx, in.Tenant, in.Run, in.ModelCall, in.Step))
}

func (a *activities) End(ctx context.Context, in endInput) error {
	return a.failure(ctx, a.loop.End(ctx, in.Tenant, in.Run, in.State, in.Reason))
}

// Worker polls one task queue for the workflow of runs and its activities.
type Worker struct {
	worker worker.Worker
}

// NewWorker takes the client an entry point got from temporal.NewClient, so
// that the entry point imports no SDK package (ADR-0009).
func NewWorker(c client.Client, taskQueue string, loop *run.Loop, logger *slog.Logger, options Options) *Worker {
	w := worker.New(c, taskQueue, worker.Options{})
	w.RegisterWorkflowWithOptions((&workflows{options: options}).Run, workflow.RegisterOptions{Name: temporal.RunWorkflow})
	a := &activities{loop: loop, logger: logger}
	w.RegisterActivityWithOptions(a.Begin, activity.RegisterOptions{Name: activityBegin})
	w.RegisterActivityWithOptions(a.CallModel, activity.RegisterOptions{Name: activityCallModel})
	w.RegisterActivityWithOptions(a.CallTool, activity.RegisterOptions{Name: activityCallTool})
	w.RegisterActivityWithOptions(a.Finish, activity.RegisterOptions{Name: activityFinish})
	w.RegisterActivityWithOptions(a.End, activity.RegisterOptions{Name: activityEnd})
	return &Worker{worker: w}
}

// Start begins polling and returns.
func (w *Worker) Start() error {
	return w.worker.Start()
}

func (w *Worker) Stop() {
	w.worker.Stop()
}
