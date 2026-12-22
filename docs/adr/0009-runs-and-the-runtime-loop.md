# ADR-0009: Runs and the runtime loop

Status: accepted
Date: 2026-12-18

## Context

ADR-0001 commits the runtime to one Temporal workflow per run, with model calls, tool executions, and policy evaluations as activities, a decision function in pure Go, and an audit entry in the transaction of every change of state. ADR-0008 gives the dispatch of one tool call, and ADR-0010 the interface a model is called through. What was missing is the record of a run, how a run is started, what the loop does between a model call and the next, and how the workflow code is bounded and changed.

The points of variation involved: `kind`, `source`, `parent_run`, and `delegation_depth` are fields now with one value each. The start of a workflow is an interface for tests only. An action carries one or more tool calls, dispatched one at a time, with parallel dispatch as the noted seam. The policy and the guardrail pipeline are seats that 3b and 3c fill. The three kinds of wait are named and none is built. Temporal is a deliberate commitment.

## Decision

### The records

Six tables in the `control` schema hold a run. Each is keyed by tenant first and is insert-only for the application role (ADR-0006).

| Table | Holds |
|---|---|
| `control.runs` | The run: agent, version hash, `shape`, `kind`, `source`, `parent_run`, `delegation_depth`, the subject that started it, and the digests of its input and of the claims of the end user |
| `control.run_transitions` | The states of the run; the current one is the transition with the highest `seq` |
| `control.run_model_calls` | One row per model call: the request identifier of the provider, the stop reason, the four token counts, and the cost |
| `control.run_steps` | One row per step, with its outcome, its reason, its times, and, for a tool call, the access record of ADR-0008 |
| `control.run_step_resources` | The resource references of a step |
| `control.run_content` | The content: the input, the claims of the end user, each response of the model, the arguments and the result of each tool call, and the result of the run |

A run is `accepted`, `running`, `completed`, `stopped` with `max_steps` or `max_cost`, or `failed` with `model_refusal`, `model_error`, `output_truncated`, `not_started`, or `internal`. `waiting` and `cancelled` are named for 3b.

A step is one tool call or the final answer. An action with three tool calls takes three steps, and a call that is refused or fails takes one. The steps of a run are numbered from 1 in the order the model wrote its calls, so the number of a step follows from the content of the run and the idempotency key of ADR-0008 is the same wherever it is computed.

The identifier of a run is a random UUID, which is also the identifier of its workflow.

### Content and its digests

The content of a run is stored only in `control.run_content`. The input and the claims of the end user are stored as the bytes that were received. A response of the model is written again from its blocks: an opaque block and the arguments of a tool call keep every character of their values, `<`, `>`, and `&` included, and the space between their tokens is not kept. The column is `bytea`: a JSON column would refuse text a model may write and would rewrite an opaque block that has to go back unchanged.

An audit entry is never erased, and a plain digest of a short value, such as an order number, can be reversed by trying values. A digest of content therefore covers a salt: 32 random bytes drawn for each piece of content and stored in the same row. The digest is the SHA-256 of three fields written as netstrings in the encoding of ADR-0005: the text `cursus.run-content/v1`, the salt, and the content. Deleting the row deletes the salt, after which the digest in the audit log shows that an entry referred to some content and can no longer be matched against a guess. While the row exists the digest verifies the content.

### Starting a run

`POST /v1/agents/{agent}/versions/{hash}/runs`, by a `client_service`, takes `input`, any JSON value, and optionally `end_user`, an object of claims. A version of another tenant answers 404. A version that is not in `draft` or `active` answers 409 `version_not_runnable`, and one whose spec states another shape than `task` answers 422 `unsupported_shape`. Otherwise the run, its content, the transition to `accepted`, and the audit entry `run.started` are written in one transaction. The run is an evaluation run from the API under the test bindings, with no parent and depth 0.

The API then starts the workflow under the identifier of the run and answers 202 with the run. The start asks the engine to use a workflow that is running under that identifier and to reject a second one after it has ended, so starting one run twice starts one workflow.

When the workflow cannot be started within five seconds, the API moves the run from `accepted` to `failed` with `not_started`, appends `run.failed`, and answers 503 `run_not_started`. A start can reach the engine and still answer with an error. The move to `failed` is written only if the run is still `accepted`, and the workflow begins by moving it to `running` under the same condition, so one of the two takes the run and the other finds it taken: the API then answers 202, or the workflow ends without doing anything. A run whose API process stopped between the two transactions stays `accepted`; starting such runs is a later slice of this part.

`GET /v1/runs/{run}` answers the state, the reason, the result, the usage and the cost summed over the model calls, and the steps with their access records and resource references, to any subject of the tenant. `GET /v1/agents/{agent}/versions/{hash}/runs` lists the runs of a version.

### The loop

`run.Decide` maps the state of a run to its next action: call the model, dispatch the tool calls of the last response, finish with the answer, stop, or fail. It is a pure function of counts and of the outcome of the last model call. Both budgets are checked before each model call. `max_cost` is checked nowhere else, so a run passes it by at most the one call that crossed it. `max_steps` also bounds an action: when a response holds more tool calls than the steps the budget has left, the first of them are dispatched, as many as the steps left, the others are never dispatched, and the run stops with `max_steps` before another model call. A run therefore never takes more steps than its budget, whatever a model writes. `end_turn` finishes the run, `tool_use` dispatches, `max_tokens` and `context_window_exceeded` fail it with `output_truncated`, and `refusal` with `model_refusal`. A model call that ends in an error of the provider that is not retryable, or in a retryable one after its attempts, fails the run with `model_error`, as does a provider name without a registration.

The model is called through `guardrail.Pipeline`, which holds no checker in this part. Before a call of a tool the spec declares, the loop asks the policy, which has one rule: a tool with a sensitive effect is refused with `sensitive_effect`. A call the policy refuses never reaches dispatch, so no credential is issued and no adapter is called. Its arguments are still checked against the input schema, and a call whose arguments fail is refused with `invalid_arguments` instead, because a resource reference is read only from arguments that passed (ADR-0008). A refused call therefore carries the same access record as a dispatched one. Every other call goes to dispatch unchanged, with the claims of the end user read from the content of the run, and without them when the run was started with none or with an empty object, so that its run tokens carry no `end_user` (ADR-0011). A refused or failed call goes back to the model as an error result and the run continues.

The name of a tool that is not in the spec was written by the model. It is stored with the step only when it satisfies the naming rule of ADR-0004, and it enters no audit entry.

### What is recorded, and once

| Record | Written with | Audit entry |
|---|---|---|
| Begin | The transition to `running` | `run.running` |
| Model call | The content of the response | none |
| Tool call | The step, its resource references, its arguments, and its result | `run.tool_called` when executed or failed, `run.tool_refused` when refused |
| Answer | The step, the result, and the transition to `completed` | `run.completed` |
| End | The transition to `stopped` or `failed` | `run.stopped`, `run.failed` |

Each row of the table is one transaction. An entry carries the refs `agent`, `version`, and `run`; a step adds `step`, `outcome`, `reason`, and `tool` when the spec declares the tool; an end adds `reason`. The digests are `spec`, `input`, and `end_user` for the start, `arguments` and `result` for a tool call, and `result` for the answer. The actor is the subject for the start and `control-plane` for everything the worker records.

Every record is keyed by the run and a number: the model call, the step, or the transition. It is inserted with `ON CONFLICT DO NOTHING`, which needs no privilege beyond `INSERT`, and when the row already exists the transaction writes nothing else and appends no entry. An activity also reads its record before it acts and returns what the record says, so an activity that completed and is executed again calls neither the model nor the tool. Two executions that overlap may both reach the tool, under one idempotency key, and leave one record.

### Workflow, activities, and the import boundary

The workflow and its activities are in `internal/temporal/runtime`, under the import boundary that ADR-0001 states, and `internal/run` imports no SDK. An exported function of `internal/temporal` or of a package under it may return or take an SDK type only for an entry point under `cmd/`, which passes the value on without importing the SDK.

Workflow history holds the identifiers of the tenant and the run, the budgets, counts, costs, stop reasons, outcomes, and reasons. It holds no content and no resource reference. An activity returns its error as a type and a fixed text, with the cause logged by the worker and left out.

| Activity | One attempt | Retries |
|---|---|---|
| Begin, finish, end | 10 s | Without limit: a run that cannot be recorded cannot end |
| Model call | 2 min | 5 attempts, then the run fails: with `model_error` when the provider was the cause, with `internal` otherwise |
| Tool call | 1 min | Without limit, for a source that cannot be read; a refusal and a failure are results |

The wait between attempts starts at one second and doubles up to one minute. A workflow has no timeout of its own.

### Versioning of workflow code

The workflow and its activities are registered under fixed names. A change that alters the commands of the workflow for a run in flight enters behind `workflow.GetVersion`. A history of a completed run is kept as a fixture and replayed by a test, so a change that breaks determinism fails the build, and `workflowcheck` runs in CI over the package. Worker Versioning is named for phase 5, which plans worker deploys with runs in flight.

### A version that leaves service

A start on a version that is `suspended`, `deprecated`, or `retired` is refused. A run in flight when its version is suspended or deprecated continues under the spec it started with until it ends. Stopping such runs is built in 3b, with the wait and the signal it needs.

### Replacing Temporal

What would justify it: an operational cost of the server that the demo cannot carry, or a measured latency that a session cannot accept (ADR-0001). The cost is the package `internal/temporal/runtime`, under three hundred lines, the starter, the readiness check, and the tests that run against the server. The decision function, the records, the policy seat, the pipeline seat, and dispatch do not import the SDK and stay.

## Alternatives

**The state of a run as a column that is updated.** One row to read. The application role would need `UPDATE` in the `control` schema, and the history of a run would exist only in the audit log.

**Content in workflow history.** No table for content and no reads in activities. History is kept for a retention period by the engine and cannot be erased row by row, a payload is limited to 2 MB, and an erasure request would have to reach into the engine.

**A plain digest of the content in the audit entry.** No salt to store. The entry outlives the content, and the digest of an order number or of a short answer is found by trying values.

**One salt per run.** One value to store. Two equal results of one run would then have equal digests, which says something about content that was erased.

**The policy as a step of dispatch.** One place for every check of a call. ADR-0008 fixes the order of dispatch, and 3b replaces this rule with one that waits for a person, which dispatch cannot do. The loop is where a call can wait.

**An idempotency table for activities.** A record of what ran, apart from the records. The records already carry the run and the number of what they record, so the key that makes them idempotent is their own.

**An audit entry for each model call.** A complete trail in one store. The plan names no action for it, the call changes no state of the run, and the row of the call holds what an entry would.

## Consequences

A run cannot execute without Temporal and Postgres, and each activity reads the spec and the content it needs from Postgres, so a step costs a few queries. A model call whose record fails after the provider answered is repeated and paid twice, while the cost budget counts it once.

A run that stays `accepted` or `running` because its API process or its workflow was lost is not ended by anything in this decision.

Adding a state, a reason, or a kind of content is a migration that widens a `CHECK`. Erasing the content of a run means deleting rows of `control.run_content` and `control.run_step_resources`, which the application role cannot do today; phase 7 decides the role that does.

Changing the derivation of a content digest enters under another version text, as the idempotency key does.
