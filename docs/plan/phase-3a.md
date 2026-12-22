# Phase 3a: runs

Milestone: [Phase 3a: runs](https://github.com/AndersonMonteiro/cursus/milestone/4)

Phase 3a is the first part of the build stage ([phase 3](phase-3.md)). At its end a version executes: the API starts an evaluation run, a Temporal workflow drives the loop, the model is called through an interface, and a tool of the client is reached through its test binding with a credential that lives for one call. `refund-agent` stays in `draft`, so every run of this part is an evaluation run under the test bindings.

The part closes when the API shows an evaluation run of `refund-agent` that ended with a result after calling `lookup_order` through its test binding. A call to `refund_order` or `grant_points` is refused, since the approval that could allow it is built in 3b.

## Decisions of this plan

### What a run is

A run is a row the control plane keeps and a Temporal workflow that executes it. The API records the run and its audit entry in one transaction, then starts the workflow under the identifier of the run, so starting it twice starts one workflow.

The decision function is pure Go and maps the state of a run to the next action: call the model, dispatch tool calls, finish with a result, stop, or fail. An action carries one or more tool calls, dispatched one at a time and in order. Model calls, policy evaluations, tool dispatches, and the writing of records are activities, each a thin shell over an ordinary package.

A step is one tool call or the final answer. An action with three tool calls takes three steps, and a call that is refused takes one. This is the count the design record of `refund-agent` argues its twelve steps with. `budgets.max_steps` bounds the steps, and `budgets.max_cost` bounds the sum of what the provider reports for each model call. Both are checked before each model call, so a run can pass the cost limit by at most one call. An action with more tool calls than the steps left is cut to the steps left, so the step limit is never passed.

| State | Meaning |
|---|---|
| `accepted` | Recorded; the workflow has not reported yet |
| `running` | The loop is executing |
| `completed` | Ended with a result |
| `stopped` | A limit was reached: `max_steps` or `max_cost` |
| `failed` | `model_refusal`, `model_error`, `output_truncated`, `not_started`, or `internal` |

`waiting` and `cancelled` are named for 3b. A step is a `tool_call` or an `answer`, and its outcome is `executed`, `refused`, or `failed`. A refusal carries one reason: `unknown_tool`, `invalid_arguments`, `sensitive_effect`, `no_binding`, or `outside_allowlist`. A failed call carries one too: `invalid_tool_schema`, `no_adapter`, `adapter_error`, `invalid_result`, `no_secret`, or `key_too_short`. A refused or failed call goes back to the model as an error result, and the run continues.

The content of a run, which is its input, the messages exchanged with the model, and the arguments and results of tool calls, is stored in Postgres apart from the audit entries. Workflow history carries identifiers, digests, and counts, never content, so erasing content is a deletion in one table and the payload limits of Temporal do not bound a tool result.

A completed run is read with `GET`. Delivery by webhook is slice 11, a hardening slice.

### Two seats in the loop

The loop calls the model through the guardrail pipeline, which is empty in this part, so 3c adds checkers without changing the loop. The loop evaluates the policy before every tool call. In this part the policy has one rule: a call to a tool with a sensitive effect is refused. 3b replaces that rule with the marks of a run, the sensitive operation policy, and the wait for approval.

### Model provider

The interface is written against the Messages API of Anthropic, the provider the adapter of 3c calls, with `claude-haiku-5-5` as its model. Read on 2026-12-16 at platform.claude.com:

- A tool is a name matching `^[a-zA-Z0-9_-]{1,128}$`, a description, and an input schema. The naming rule of ADR-0004 is a subset.
- A response holds content blocks. A tool call is a block with an identifier, a name, and arguments. One response may hold several, and the results of all of them go back together in the next message, each naming its call, with a flag for an error.
- A response may open with blocks the caller cannot read, such as thinking blocks, which must go back unchanged. The interface carries them as opaque blocks.
- Stop reasons: `end_turn`, `tool_use`, `max_tokens`, `stop_sequence`, `pause_turn`, `refusal`, `model_context_window_exceeded`. The loop sends no stop sequence and no server tool, so it handles five.
- Usage has four counts: input tokens, output tokens, tokens written to the cache, and tokens read from it. Total input is the sum of the three input counts. Thinking is billed as output.
- The price of `claude-haiku-5-5` depends on the length of the prompt of each request, with one set of prices up to 100,000 tokens and another above. The provider therefore reports the cost of each call, and the loop adds the costs.
- Errors 429, 500, and 529 can be retried; 400, 401, 403, 404, and 413 cannot.
- On API version `2026-10-21` a request that carries `temperature`, `top_p`, or `top_k` is refused. The spec of `refund-agent` states `temperature: 0.2`, which matters to the version that 3c creates and changes nothing here. `model.parameters` stays an open object that the provider checks.

3a builds the interface and a scripted fake. The worker registers the fake under the provider name `example` when `CURSUS_FAKE_MODEL_SCRIPT` names a script file, and a run whose provider has no registration fails with the reason recorded.

### Tools, bindings, and dispatch

One contract serves every tool type. The ADR is written with `http` and `mcp` in view and names both; `mcp` stays outside the registry of tool types until its own ADR. One optional field is added to `cursus.agent/v1`, by addition: `effect.resources`, described under "The access record". A version stored before it keeps its hash and its meaning.

A binding belongs to an agent: its key is the tenant, the agent, the set (`test` or `production`), and the tool. A new version of the agent serves under the bindings already set. A binding is refused when it is written unless a version of the agent that is not retired declares the tool and lists the host, and dispatch checks the host again against the allowlist of the version that runs. A `spec_author` sets a test binding and an `owner` sets a production one. Every change is a new revision with an audit entry.

Dispatch refuses a call before it leaves when the tool is not in the spec, the arguments do not satisfy the input schema, the set of the run has no binding for the tool, or the host of the binding is outside the allowlist of the version. The idempotency key is derived from the run and the step, so a dispatch that is retried carries the same key.

The `http` type sends `POST` to the URL of the binding with the arguments as a JSON body, `Authorization: Bearer <run token>`, and `Idempotency-Key`. A 2xx answer whose body satisfies the output schema is the result. The adapter follows no redirect and uses no proxy. It resolves the host once, checks every address against the special-purpose registries of IANA, and connects to an address it checked.

`CURSUS_TOOL_HOSTS` holds the hosts an operator pins, as `host=ip` pairs, and is empty by default. A pinned host resolves to that address alone, and it is the one case in which a private address, `http`, and a port other than 443 are accepted. It is how the test bindings of `refund-agent`, whose hosts are `example.com` names, reach tools on a local machine and in CI.

### Agent credentials

The credential an agent presents is a run token: a JWT signed with HS256 by the key that the `secret_ref` of the binding names, minted for one call and valid for a short fixed time.

| Claim | Content |
|---|---|
| `iss` | `cursus` |
| `jti` | Identifier of the credential |
| `iat`, `exp` | Issue and expiry |
| `tenant`, `agent`, `version`, `run`, `step`, `tool` | What the call belongs to; `version` is the hash |
| `end_user` | The claims the client passed when it started the run |

A `secret_ref` matches `^[A-Z][A-Z0-9_]{0,62}$` and is resolved from `CURSUS_SECRET_<REF>` in the environment of the worker. The key, the token, and the reference never enter a request to the model. Each issue is recorded, which is what phase 7 reads to tell whether a version still has an active credential. Revocation is designed in the ADR and built in phase 7.

### The access record

A company that gives an agent access to its systems has to be able to say what the agent read and changed in each of them, how often, and in which run. The step record of a run is that record. A step belongs to a run, which names the tenant, the agent, and the version hash, and is recorded with its time. A step of kind `tool_call` holds, beside its outcome, the type of the tool, its declared effect, the set of the binding, and the host of the binding. The type and the effect are absent when the tool is not in the spec, and the host is absent when the set has no binding for the tool.

A tool may declare where the identifiers of what it touches are found in the arguments of a call:

```yaml
effect:
  kind: read
  resources:
    - type: order
      pointer: /order_id
```

`effect.resources` is optional. When present it is a list of one or more entries, each with a `type`, which matches `^[a-z][a-z0-9_]{0,62}$`, and a `pointer`, a JSON Pointer resolved as the pointer of `effect.sensitive.quantity` is, so it reaches an argument that every call carries. The argument is an integer, or a string whose schema states a `maxLength` of at most 256, so the check of the arguments against the input schema is what bounds a stored reference. An empty list is refused, so a tool without resources has one writing.

At dispatch, once the arguments satisfy the input schema, each declared pointer is read and stored as a row of `control.run_step_resources`, for an executed call as for a refused or a failed one. A call refused as `unknown_tool` or `invalid_arguments` stores none.

A resource reference is copied from arguments the model produced. It is untrusted content and may identify a person, so it is stored apart from the step, in rows that can be deleted, and it never enters an audit entry or workflow history. No control reads it.

The record states what the agent asked for through Cursus, with the effect the tool declares. What the system of the client did is in the logs of that system, and the `jti` of the run token is what joins the two.

Three stores hold three things. The audit log holds that a call happened and how it ended, chained and kept. The access record holds where the call went and which resources it named, and it can be queried and erased. Spans, which 3d adds, hold timing, are kept for a period, and carry no resource reference.

`GET /v1/runs/{run}` answers these fields with each step, to whoever may read the run. `refund-agent` declares no resource in this part, since its spec does not change.

What later parts take from this record:

| Part | Takes |
|---|---|
| 3b | How a call that waits for approval is recorded, and where the record of each sensitive operation is kept. Recommended: the step is recorded once, when the call ends, and the wait is the state of the run and of the approval request; the record of a sensitive operation is the step record, with the quantity and the unit as two columns. The ADRs of 3b decide both |
| 3c | The version of `refund-agent` that 3c creates declares `effect.resources` for its tools |
| 3d | Spans carry no resource reference; the run view shows the access fields of each step |
| Phase 6 | The query that counts calls by tool, resource, effect, and period, with its limits and the role that may read it. Recommended: `owner` |
| Phase 7 | Deletion of resource references together with the content of a run, under one retention period |
| When an agent requires it | Resources read from the result of a tool |

A screen over the query is named and belongs to no phase yet.

### Roles

| Action | Role |
|---|---|
| Start an evaluation run | `client_service` |
| Set or remove a test binding | `spec_author` |
| Set or remove a production binding | `owner` |
| Read runs and bindings | any authenticated subject of the tenant |

A run records the subject that started it, which phase 4 compares with the subject that created the version.

### Temporal

The workflows live in `internal/temporal/runtime`, under the import boundary that exists, so the lint rule does not change. `internal/run` holds the decision function, the budgets, the records, and the endpoints, and imports no SDK. Proposed for ADR-0009: an exported function of `internal/temporal` may return an SDK type only to an entry point under `cmd/`, which passes it on without importing the SDK.

Workflow code changes through `workflow.GetVersion`. A history kept as a fixture is replayed in CI, so a change that breaks determinism fails the build. Worker Versioning is named for phase 5, which plans worker deploys with runs in flight.

Read on 2026-12-16 at docs.temporal.io, pkg.go.dev, and in the source of the SDK: Go SDK v1.53.0 and CLI 1.10.2 with server 1.32.3 are the current releases; Worker Versioning is generally available and the versioning by Build ID that preceded it is deprecated; `testsuite.StartDevServer` downloads the CLI without a checksum; a payload is limited to 2 MB and a history to 51,200 events or 50 MB; the activity documentation recommends idempotent activities.

### Names

| Kind | Names |
|---|---|
| Packages | `internal/tool`, `internal/tool/httptool`, `internal/binding`, `internal/credential`, `internal/model`, `internal/model/fake`, `internal/guardrail`, `internal/run`, `internal/temporal/runtime`, `examples/demo-client` |
| Tables | `control.bindings`, `control.runs`, `control.run_transitions`, `control.run_model_calls`, `control.run_steps`, `control.run_step_resources`, `control.run_content`, `control.credentials` |
| Columns of the access record | `tool_type`, `effect`, `binding_set`, and `host` in `control.run_steps`; `resource_type` and `resource_ref` in `control.run_step_resources` |
| Endpoints | `POST /v1/agents/{agent}/versions/{hash}/runs`, `GET /v1/agents/{agent}/versions/{hash}/runs`, `GET /v1/runs/{run}`, `PUT /v1/agents/{agent}/bindings/{set}/{tool}`, `DELETE /v1/agents/{agent}/bindings/{set}/{tool}`, `GET /v1/agents/{agent}/bindings` |
| Request bodies | Start of a run: `input`, `end_user`. Binding: `url`, `secret_ref` |
| Commands | `agentctl binding set`, `agentctl binding list`, `agentctl binding remove`, `agentctl run start`, `agentctl run get` |
| Environment | `CURSUS_TEMPORAL_TASK_QUEUE`, `CURSUS_FAKE_MODEL_SCRIPT`, `CURSUS_TOOL_HOSTS`, `CURSUS_SECRET_<REF>`; for the demo tools, `DEMO_CLIENT_ADDR` and `DEMO_CLIENT_TOOL_KEY` |
| Audit actions | `binding.set`, `binding.removed`, `run.started`, `run.running`, `run.tool_called`, `run.tool_refused`, `run.completed`, `run.stopped`, `run.failed`, `credential.issued` |
| Error codes | `invalid_binding`, `version_not_runnable`, `unsupported_shape`, `run_not_started` |
| Demo tools | `POST /tools/lookup_order`, `/tools/refund_order`, `/tools/grant_points`, `/tools/fetch_page`, `/tools/send_email` |
| Files | `examples/refund-agent/fake/lookup-order.json`, `docs/lifecycle/build/README.md` |
| Spec fields | `effect.resources`, a list of entries with `type` and `pointer` |
| ADRs | 0008 tool contract, bindings, and dispatch; 0009 runs and the runtime loop; 0010 model provider interface; 0011 agent credentials; 0012 HTTP adapter and its SSRF policy; 0013 completion webhook |

Every table is keyed by tenant first and is insert-only for the application role, as ADR-0006 states for the `control` schema. The state of a run is its latest transition, and the current binding is its latest revision. Migrations are numbered in the order their pull requests merge, so the second of two groups that proceed in parallel takes the next number when it rebases.

## Slices

Each slice has an issue on the milestone that carries the text of the slice, and a change to one is made in both. Every slice that introduces a mechanism carries the `adr-required` label.

| # | Slice | Scope | Depends on | Closing | Issue |
|---|---|---|---|---|---|
| 1 | Tool contract, type registry, and dispatch | core | none | required | [#83](https://github.com/AndersonMonteiro/cursus/issues/83) |
| 2 | Bindings | core | 1 | required | [#84](https://github.com/AndersonMonteiro/cursus/issues/84) |
| 3 | Model provider interface and the scripted fake | core | none | required | [#85](https://github.com/AndersonMonteiro/cursus/issues/85) |
| 4 | Run record and the start of an evaluation run | core | none | required | [#86](https://github.com/AndersonMonteiro/cursus/issues/86) |
| 5 | The loop | core | 1, 2, 3, 4 | required | [#87](https://github.com/AndersonMonteiro/cursus/issues/87) |
| 6 | Run tokens | core | 1, 2 | required | [#88](https://github.com/AndersonMonteiro/cursus/issues/88) |
| 7 | HTTP adapter | periphery | 1 | required | [#89](https://github.com/AndersonMonteiro/cursus/issues/89) |
| 8 | Tools of the demo client | periphery | 6 | required | [#90](https://github.com/AndersonMonteiro/cursus/issues/90) |
| 9 | `agentctl binding` and `agentctl run` | periphery | 2, 4 | required | [#91](https://github.com/AndersonMonteiro/cursus/issues/91) |
| 10 | Closing: an evaluation run of `refund-agent` | periphery | 5, 6, 7, 8, 9 | required | [#92](https://github.com/AndersonMonteiro/cursus/issues/92) |
| 11 | Completion webhook | core | 5, 7 | hardening | [#93](https://github.com/AndersonMonteiro/cursus/issues/93) |
| 12 | Start of accepted runs left without a workflow | core | 5 | hardening | [#94](https://github.com/AndersonMonteiro/cursus/issues/94) |
| 13 | Fixtures that prove the import rules | periphery | 8 | hardening | [#95](https://github.com/AndersonMonteiro/cursus/issues/95) |
| 14 | Checks over the examples and over CI | periphery | 10 | hardening | [#96](https://github.com/AndersonMonteiro/cursus/issues/96) |

### Delivery groups

| Group | Slices | Issues | Scope | ADRs | Depends on |
|---|---|---|---|---|---|
| A: tools | 1, 2 | #83, #84 | core | 0008 | none |
| B: runs | 3, 4, 5 | #85, #86, #87 | core | 0009, 0010 | A |
| C: agent credentials | 6 | #88 | core | 0011 | A |
| D: HTTP adapter and demo tools | 7, 8, 9, 10 | #89, #90, #91, #92 | periphery | 0012 | A, B, C |
| E: completion webhook | 11 | #93 | core | 0013 | B, D |
| F: runs left without a workflow | 12 | #94 | core | 0009 extended | B |
| G: checks | 13, 14 | #95, #96 | periphery | none | D |

A goes first. B and C follow A and proceed in parallel, each in its own worktree. D follows B and C; its slices 7 and 8 need only A and C and can be written while B is in review. Groups A to D hold the slices the closing condition requires. E, F, and G are hardening: they keep their issues, may be delivered after the milestone closes, and do not hold 3b or 3c.

### 1. Tool contract, type registry, and dispatch

- Goal: a tool call is carried out through one contract whatever its type, and is refused before it leaves when a condition fails.
- Files: `docs/adr/0008-*.md`, `internal/tool`, `internal/spec` (validation of arguments and of a result against the schemas of a tool, exported so that the JSON Schema library stays in that package; the `effect.resources` field in the schema, the types, and the validation), ADR-0003 and ADR-0004 amended.
- Acceptance: ADR-0008 states the contract with the `http` and `mcp` types in view: what the adapter of a type receives (the entry of the tool in the spec, the arguments, the binding, the credential, the idempotency key) and what it returns, and what each type keeps in the spec and in the binding. It names `mcp` and states that the type is not registered. Dispatch checks, in order, that the tool is in the spec, that the arguments satisfy the input schema, that the set of the run has a binding, and that the host of the binding is in the allowlist of the version; it then calls the adapter with the key derived from the run and the step, and checks the result against the output schema. The result carries the `untrusted_output` declaration of the tool. The tests register an adapter of their own. The failure tests cover a tool outside the spec, arguments that violate the schema, an input schema that does not compile, a missing binding, a host outside the allowlist, a type without an adapter, an adapter that fails, and a result that violates the output schema: each is refused with its reason, and in every case before the adapter the adapter is not called. They also show that one run and step give one key and that another step gives another. ADR-0008 states `effect.resources` and what the access record does and does not state, ADR-0003 names the field as the second one that may be absent, and ADR-0004 gains its validation rule. Dispatch returns the resource references it read from the arguments. The failure tests refuse a spec whose resource pointer does not resolve, reaches an optional argument, or reaches a string without a `maxLength` of at most 256, one with an empty list, and one with a `type` outside its pattern, each with the path of the fault; they show that a spec without the field keeps its hash, that the same spec with the field has another, and that a call refused for its arguments returns no reference.
- Out of scope: the rule on sensitive effects (slice 5), credentials (slice 6), the HTTP adapter (slice 7), the types `mcp`, `agent`, and retrieval, the marks of a run, and resources read from the result of a tool.
- Points of variation: the adapter of a type and the sources of bindings and of credentials are interfaces now; the derivation of the idempotency key is a deliberate commitment; a tool schema is compiled at dispatch (noted seam: compiling it when a version is created).

### 2. Bindings

- Goal: the address of a tool and the reference to its secret are set through the API, outside the version, and every change is recorded.
- Files: `internal/binding`, a migration for `control.bindings`, `cmd/api` routes, ADR-0008.
- Acceptance: `PUT` by a `spec_author` on the `test` set, or by an `owner` on the `production` set, stores a revision and appends `binding.set` in one transaction; `DELETE` stores a revision that removes the binding and appends `binding.removed`; `GET` answers the current bindings of both sets, without resolving any secret. A `PUT` equal to the current revision answers 200 and writes nothing. The migration grants the application role `SELECT` and `INSERT` on the table. A test reads the privileges of `cursus_app` on every table of the `control` and `audit` schemas and fails on any other privilege. The failure tests refuse a URL that is not `https`, one with user information, one whose host is an address, a host that no version of the agent that is not retired lists, a tool that no such version declares, a `secret_ref` outside its pattern, a production binding set by a `spec_author`, and a test binding set by another role; they show that a binding of an agent of another tenant answers 404 with nothing written, that a failed audit append rolls the revision back, and that the second of two concurrent changes answers 409.
- Out of scope: resolving the secret, production runs, and any approval of a production binding beyond the role of the request.
- Points of variation: a binding carries the fields of the `http` type; the fields of another type enter with its ADR (noted seam).

### 3. Model provider interface and the scripted fake

- Goal: the loop can call a model without knowing the provider, and tests and the local stack have a provider that answers from a script.
- Files: `docs/adr/0010-*.md`, `internal/model`, `internal/model/fake`.
- Acceptance: ADR-0010 states what was read in the documentation of the provider and on which date, and the interface: the request (model identifier, parameters as the spec holds them, instructions, messages, tools), the response (text blocks, tool calls, opaque blocks that go back unchanged, a stop reason, the four token counts, the cost of the call, the request identifier of the provider), and errors classed as retryable or not. Providers are registered by the name in `model.provider`. The fake reads a script with a `format` field, answers its turns in order, keeps every request it received, and fails a request that holds a string registered as a canary. The failure tests cover a script that ran out, a script that does not decode, a request that leaves a tool call of the turn before without its result, a request that holds the canary, and a provider name without a registration.
- Out of scope: the adapter of the provider, streaming, prompt caching, the check of `model.parameters`, and the prices of any real model.
- Points of variation: the provider is an interface now; the cost of a call is reported by the provider (noted seam for prices that depend on the request); the script format carries a version.

### 4. Run record and the start of an evaluation run

- Goal: `POST /v1/agents/{agent}/versions/{hash}/runs` records an evaluation run and starts its workflow, and the API shows the run.
- Files: `docs/adr/0009-*.md`, `internal/run`, a migration for `control.runs`, `control.run_transitions`, `control.run_model_calls`, `control.run_steps`, `control.run_step_resources`, and `control.run_content`, `internal/temporal`, `internal/config`, `cmd/api` routes, `.env.example`.
- Acceptance: a request by a `client_service` on a version in `draft` or `active` records the run with `shape: task`, `kind: evaluation`, `source: api`, no parent, depth 0, the subject that started it, and the digests of its input and of the end-user claims, stores the content apart, writes the transition to `accepted`, and appends `run.started`, all in one transaction. It then starts the workflow under the identifier of the run and answers 202 with that identifier. `GET /v1/runs/{run}` answers the state, the reason, the result, the tokens and the cost used, and the steps with their outcomes, their times, and, for a tool call, the fields of the access record and its resource references; the list answers the runs of a version. The migration gives `control.run_steps` the four columns of the access record and creates `control.run_step_resources`. ADR-0009 states the records, what a step is, and what happens when the workflow cannot be started. It also decides how a digest of the content of a run enters an audit entry, since a plain digest of a short value can be reversed by trying values and an audit entry is never erased; the option this plan names is a random salt stored with the content. The failure tests show that another role answers 403; that a run or a version of another tenant answers 404, for the start as for the read; that a version in `suspended`, `deprecated`, or `retired`, placed directly in the database, answers 409 `version_not_runnable`; that a version whose spec states `shape: session` answers 422 `unsupported_shape`; that a failed audit append leaves no row; that with Temporal unreachable the request answers 503 `run_not_started` and the run is recorded as `failed` with the reason `not_started`; and that starting the workflow of one run twice starts one workflow.
- Out of scope: production runs, sessions, cancelling a run, delivery by webhook, and pagination.
- Points of variation: `kind`, `source`, `parent_run`, and `delegation_depth` are fields now with one value each; the start of the workflow sits behind an interface for tests only.

### 5. The loop

- Goal: a run executes to a result within its budgets, with every model call, tool call, and refusal recorded.
- Files: `internal/run` (decision function, budgets), `internal/temporal/runtime`, `internal/guardrail`, `internal/binding` (the source of bindings that dispatch reads), `internal/spec` (the naming rule of a tool, exported), `cmd/worker`, ADR-0009 completed, `.github/workflows/ci.yml`, `Makefile`, `.env.example`.
- Acceptance: the decision function is pure Go, fits on one screen, and is tested without Temporal. The workflow calls the model through the guardrail pipeline, which is empty, evaluates the policy before each tool call, dispatches the calls of an action one at a time, and records each model call, each step, and each transition with its audit entry in one transaction, idempotent on the run and the step. A tool with a sensitive effect is refused with `sensitive_effect`, its adapter is not called, and the run continues. The record of a step of kind `tool_call` holds the type of the tool, its effect, the set, and the host, and its resource references are written in the same transaction. The name of a tool that is not in the spec comes from the model, so it is stored only when it satisfies the naming rule of ADR-0004. The integration tests use a spec of their own that declares `effect.resources`. ADR-0009 states the package of the workflows and the rule on SDK types, the timeouts and retries of each activity, what would justify replacing Temporal and at what cost, what happens to runs in flight when a version is suspended or deprecated, and how workflow code is versioned. The integration tests run against Temporal and Postgres with the fake provider and an adapter of their own, and fail in CI when the variables of either service are unset. The failure tests show a run that reaches `max_steps` and one that reaches `max_cost`, each `stopped` with its reason; a call to a tool outside the spec; a refusal and a truncated answer of the model, each `failed` with its reason; a retryable error of the provider retried and a non-retryable one ending the run; a record activity executed twice that leaves one row and one audit entry; a worker stopped in the middle of a run, after which the run completes and each step was dispatched under one key; a history kept as a fixture that replays; a history in which the content of the run does not appear; a call refused with `sensitive_effect` whose resource references are stored, and one refused with `invalid_arguments` that stores none; a record activity executed twice that leaves one row for each reference; a resource reference that appears in no audit entry and not in the history; a tool name outside the naming rule that is not stored; and `audit.Verify` passing afterwards.
- Out of scope: approvals and the marks of a run, the limits of the sensitive operation policy, guardrail checkers, sessions, delegation, parallel dispatch, compensation, and Continue-As-New.
- Points of variation: the action type carries one or more calls (interface now); sequential dispatch (noted seam for parallel); the policy seat (noted seam for 3b); the pipeline seat (noted seam for 3c); the three kinds of wait are named and none is built; Temporal is a deliberate commitment.

### 6. Run tokens

- Goal: a tool receives a credential that names the version, the run, the step, the tool, and the end user, lives for one call, and never reaches the model.
- Files: `docs/adr/0011-*.md`, `internal/credential`, a migration for `control.credentials`, `internal/tool`, `cmd/worker`, `.env.example`.
- Acceptance: at dispatch a token with the claims of this plan is signed with the key the `secret_ref` of the binding resolves to, the issue is recorded with `credential.issued` in one transaction, and the adapter receives the token. ADR-0011 states the claims, the lifetime, where a key comes from, what an active credential of a version is, and how revocation works when phase 7 builds it. The failure tests show a `secret_ref` that does not resolve and a key shorter than 32 bytes, each ending the call before the adapter with its reason; tokens of two versions that carry each its own hash; and that the key and the token appear in no dispatch result, no error, no log line, and no stored content.
- Out of scope: revocation and its endpoint, static secrets, asymmetric keys, key rotation, and a secret store other than the environment.
- Points of variation: the resolver of a secret is an interface now, with the environment first; the kind of a credential (noted seam: a static secret is named and not built); the signing algorithm is concrete (noted seam).

### 7. HTTP adapter

- Goal: the `http` type calls an endpoint of the client and cannot be turned against the network the worker runs in.
- Files: `docs/adr/0012-*.md`, `internal/tool/httptool`, `internal/config`, `cmd/worker`, `.env.example`.
- Acceptance: the adapter sends the request of this plan and returns the body of a 2xx answer. It accepts `https` on port 443, resolves the host once, refuses the call unless every address passes the policy, connects to an address it checked while keeping the host name for TLS and for the `Host` header, and checks the address of the socket again before it connects. The policy is built from the special-purpose registries of IANA, applied after an IPv4-mapped address is unmapped, and refuses an address with a zone. The adapter uses no proxy, follows no redirect, and bounds the time and the size of an answer. `CURSUS_TOOL_HOSTS` pins hosts as this plan states. ADR-0012 states what was read in the OWASP guidance and in the Go documentation and on which date, the date of the registries, and whether the policy uses a library or a list of its own. The failure tests refuse a host that resolves to loopback, to a private range, to 100.64.0.0/10, to 169.254.169.254, to an IPv4-mapped form of a private address, and to a NAT64 prefix; a host with one public and one private address; a redirect, to another host and to a private address; an answer larger than the limit and one slower than the timeout; `http` and another port on a host that is not pinned; a proxy set in the environment, which is ignored; and a resolver that answers differently the second time, where the connection goes to the address checked first. One test shows that the policy refuses the address of a test server that is not pinned.
- Out of scope: the `mcp` type, mutual TLS, a method other than `POST`, and retries inside the adapter.
- Points of variation: the policy is data with a recorded date (noted seam); the limits are constants (noted seam).

### 8. Tools of the demo client

- Goal: the five tools of `refund-agent` exist as endpoints of the client, with the three properties its design rests on.
- Files: `examples/demo-client/`, `.golangci.yml` (a rule that rejects an import of `internal/` under `examples/`), `Makefile`, `.env.example`.
- Acceptance: each tool is a `POST` endpoint that accepts the arguments and answers the output the spec of `refund-agent` states, over synthetic orders held in memory. Each endpoint verifies the run token: its signature, its expiry, and that it was minted for that tool. A test checks every endpoint against the schemas in `examples/refund-agent/agent.yaml`. The failure tests show the three properties: `send_email` resolves the recipient from the order and refuses a body that carries an address; each of the four tools that take an order identifier answers 403 when the end-user claims name another customer; and `refund_order` and `grant_points`, called twice with one idempotency key, have one effect and answer the same. They also refuse a request without a token, with a token signed by another key, with an expired token, and with a token minted for another tool, and a refund larger than the total of the order.
- Out of scope: the demo client service that provisions, runs, and approves (3d), any store, real mail, and any screen.
- Points of variation: the directory may gain the files of the agents when 3d builds the service (noted seam).

### 9. `agentctl binding` and `agentctl run`

- Goal: bindings are set and runs are started and read from the command line, through the API.
- Files: `cmd/agentctl`.
- Acceptance: `binding set`, `binding list`, and `binding remove` call the binding endpoints and print the current revision. `run start` sends the input and, when given, the end-user claims from a file, prints the identifier, and with `--wait` polls until the run ends; `run get` prints the state, the reason, the result, the usage, and each step with its outcome and, for a tool call, its effect, set, host, and resource references. The failure tests cover a refused binding, a refused start, a run that ended `stopped` or `failed`, which exits non-zero, an unreachable API, and a refused token, each without printing the token.
- Out of scope: any check performed by the command itself.

### 10. Closing: an evaluation run of `refund-agent`

- Goal: the closing condition of the part is shown end to end and written up.
- Files: `examples/refund-agent/fake/lookup-order.json`, `docs/lifecycle/build/README.md`, a scenario test under `internal/temporal/runtime`.
- Acceptance: against the running stack, with the demo tools started, the five test bindings set, and the worker given the script and the pinned hosts, `agentctl run start` runs `refund-agent`, and `agentctl run get` shows the run `completed` with its result and the step `lookup_order` executed through the `test` set, with the effect `read` and the host of its binding. A second scripted run asks for `refund_order`: the step is refused with `sensitive_effect`, the demo tools record no refund, and the run still ends with a result. `agentctl audit verify` passes. `docs/lifecycle/build/README.md` opens the account of the build stage with the section on runs: the commands and what they printed. A Go test runs the same scenario in CI, checks that a canary placed in the key of a binding appears in no request the fake provider received, and calls `audit.Verify`. The failure case: a run started with the claims of another customer has `lookup_order` fail, and its answer holds no order data.
- Out of scope: the rest of the account of the stage, which 3b, 3c, and 3d complete, and `make demo`.

### 11. Completion webhook

- Goal: a client learns that a run ended without polling.
- Files: `docs/adr/0013-*.md`, `internal/run`, `internal/temporal/runtime`.
- Acceptance: a run started with `webhook_url` has its end delivered by a signed `POST` that carries the identifier, the state, and the reason, through the SSRF policy of ADR-0012 and with retries that end. ADR-0013 states where the URL may point, how the delivery is signed, and what is recorded. The failure tests cover an endpoint that fails and then answers, one that never answers, and a URL the policy refuses.
- Out of scope: approval requests, which 3b delivers.
- Hardening: it does not hold the closing of the milestone.

### 12. Start of accepted runs left without a workflow

- Goal: a run recorded by an API process that stopped before it started the workflow does not stay `accepted`.
- Files: `internal/run`, `internal/temporal/runtime`, ADR-0009 extended.
- Acceptance: a run that stays `accepted` beyond a fixed time has its workflow started, which is safe because the start is idempotent on the identifier of the run. The failure test records a run without starting it and shows that it completes.
- Hardening: it does not hold the closing of the milestone.

### 13. Fixtures that prove the import rules

- Goal: CI shows on every run that the import rules reject what they are meant to reject.
- Files: `.github/workflows/ci.yml`, fixtures outside the build.
- Acceptance: a step of the `lint` job lints a fixture that imports the Temporal SDK outside `internal/temporal` and one under `examples/` that imports `internal/`, and fails unless both are rejected.
- Hardening: it does not hold the closing of the milestone.

### 14. Checks over the examples and over CI

- Goal: three requirements of every phase are held by checks.
- Files: a test at the root of `examples/`, `.github/workflows/ci.yml`.
- Acceptance: a test walks `examples/` and `docs/templates/` and sends every spec, threat model, design record, and fake script through its decoder; a golden test holds the hash of every spec under `examples/`; and a job compares the jobs of `ci.yml` with the required checks of the ruleset, if the token of a pull request can read the ruleset. That job becomes a required check in the same pull request.
- Hardening: it does not hold the closing of the milestone.

## Requirements of every phase

| # | Requirement of ADR-0001 | Answer |
|---|---|---|
| 1 | An ADR and a test under failure for every mechanism | ADR-0008 (slices 1, 2), 0009 (4, 5), 0010 (3), 0011 (6), 0012 (7), 0013 (11); every slice lists its failure tests |
| 2 | Every control is verified by the control plane | The conditions of a start and of a binding are checked by the API (slices 2, 4). The budgets, the allowlists, and the refusal of a sensitive call are enforced by the worker, which is part of the control plane, on every run whoever started it (slices 1, 5). The demo tools hold no control of Cursus |
| 3 | Every change of state in the audit log, in its transaction; `agentctl audit verify` passes | Slices 2, 4, 5, and 6 append in the transaction of the row; slice 10 runs the verifier after the scenario, by hand and in a test |
| 4 | Every row belongs to a tenant; another tenant's resource answers 404 | Every table of this part is keyed by tenant; slices 2 and 4 test the 404 for a write and for a read |
| 5 | A database role that owns nothing; credentials never in the context of a model | Each migration grants `SELECT` and `INSERT` only, and slice 2 adds the test that reads the privileges; slices 6 and 10 show that a key and a token reach no request to the model |
| 6 | The version hash does not change; formats grow by addition | One optional field, `effect.resources`, is added to `cursus.agent/v1` by addition, and slice 1 shows that a spec without it keeps its hash; no migration touches `control.versions`; the test that pins the hash of `refund-agent` stays as it is |
| 7 | What a model produces and what an untrusted tool returns is untrusted content | Arguments from the model are checked against the schema and the allowlists before any effect (slice 1); a result carries the declaration of its tool for the marks of 3b; a resource reference and the name of a tool outside the spec come from the model, are stored as content, and are read by no control (slices 1, 5); no control of this part reads the text of a model or of a tool as a declaration |
| 8 | Tests against the real service; the provider is a fake | Slices 2, 4, 5, and 6 run against Postgres, and slices 5 and 10 against Temporal, in CI; the provider is the fake of slice 3 |
| 9 | Every example is kept valid by a test | Slice 8 checks the demo tools against the spec of `refund-agent`; slice 10 runs the fake script; slice 14 walks the rest |
| 10 | Every job added to CI becomes a required check | No required slice adds a job; slice 14 adds one and makes it required in the same pull request |
| 11 | Every stage leaves its account | Slice 10 opens `docs/lifecycle/build/README.md` with the section on runs; 3d closes the account of the stage |

Items this part turns into a check that runs: the privileges of the application role (slice 2), the canary in the requests to the model (slices 3, 10), the audit verifier after the scenario (slice 10), the import boundary of the examples (slice 8), and the replay of a stored history (slice 5). Slices 13 and 14 add the fixtures of the lint rules, the walk over the examples, the golden hashes, and the comparison of the jobs with the ruleset.

## Design inputs of this part

| Input | Answer |
|---|---|
| The package of the workflows and whether it lies under `internal/temporal` | `internal/temporal/runtime`; the lint rule is unchanged (slice 5) |
| Whether exported functions of the boundary package may return SDK types | Only to an entry point under `cmd/`; ADR-0009 states it (slice 5) |
| Activities as thin shells, the decision function in pure Go | Slice 5; the logic lives in `internal/run`, `internal/tool`, and `internal/model` |
| What would justify replacing Temporal, and the cost | ADR-0009 (slice 5) |
| Runs in flight when a version is suspended or deprecated | ADR-0009 states the rule; a start on such a version is refused (slice 4); stopping runs in flight is built in 3b |
| Workflow code versioning | `workflow.GetVersion` and a replayed history (slice 5); Worker Versioning named for phase 5 |
| The action type carries one or more tool calls | Slice 5 |
| Agent credentials scoped by version, short-lived, never in model context | Slice 6 |
| A call with a sensitive effect is refused until 3b | Slice 5, shown in slice 10 |
| The provider interface written after reading the provider's documentation | Slice 3; what was read is under "Model provider" and in ADR-0010 |
| The loop calls the model where the guardrail pipeline sits | Slice 5, `internal/guardrail` |
| A CI step that lints a fixture outside the import boundary | Slice 13, hardening |

## Continuous integration

No job is added by a required slice, so the ruleset does not change before slice 14.

- `build-test` starts the `temporalio/temporal` image of `compose.yaml` with `server start-dev`, beside Postgres (slice 5). Its tag is written in two files and compared by hand whenever either changes, as the tag of Postgres is. It is started by a step and not as a service container: the dev server needs a command, and actionlint 1.7.12, the latest release, refuses the `command` key of a service.
- `lint` gains a step that runs `workflowcheck` at a pinned version over `internal/temporal/runtime` (slice 5).
- The tests that need Temporal fail in CI when its variables are unset, as the database tests do.
- `.golangci.yml` gains the rule on `examples/` (slice 8).

## Out of scope

The marks of a run, the sensitive operation policy, the wait for approval, and suspension of runs in flight (3b); guardrail checkers and the adapter of the provider (3c); the demo client service, the screens, spans, and `make demo` (3d); production runs, sessions, delegation, the `mcp` type, A2A, retrieval, and memory between runs; the query that counts the calls of the access record, which the operate stage plans, a screen over it, and resources read from the result of a tool; evaluation evidence and promotion.
