package temporal

import (
	"context"
	"fmt"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"
)

// RunWorkflow is the name the workflow of a run is registered and started
// under. Runs in flight are bound to it.
const RunWorkflow = "run"

// RunInput is what the workflow of a run starts from. It names the run and
// holds nothing of its content, since it is kept in workflow history.
type RunInput struct {
	Tenant string
	Run    string
}

// Starter starts the workflow of a run under the identifier of the run.
type Starter struct {
	client    client.Client
	taskQueue string
}

func NewStarter(c client.Client, taskQueue string) *Starter {
	return &Starter{client: c, taskQueue: taskQueue}
}

// Start is safe to repeat: the two policies make a second start of one run
// return the workflow of the first, whether it is still running or has ended.
func (s *Starter) Start(ctx context.Context, tenant, run string) error {
	_, err := s.client.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                       run,
		TaskQueue:                s.taskQueue,
		WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
		WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
	}, RunWorkflow, RunInput{Tenant: tenant, Run: run})
	if err != nil {
		return fmt.Errorf("temporal: start the workflow of the run: %w", err)
	}
	return nil
}
