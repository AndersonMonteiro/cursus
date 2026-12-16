# Phase 2: design

Milestone: [Phase 2: design](https://github.com/AndersonMonteiro/cursus/milestone/3)

Phase 2 takes the first agent through the spec and design stages. The mechanisms of both stages exist since phase 1: the API creates a version in `draft` only with a spec that validates, a threat model that covers it, and a design record. What this phase adds is the content, which belongs to the demo client: the spec of the first agent, its threat model, and its design record, the document that holds the reasoning behind the autonomy, the run shape, the budgets, and the allowlists the spec states, together with the flow. No mechanism enters, so the phase has no ADR and no migration, and its only Go code is a test that keeps the files of the agent accepted.

The phase closes when the pull request that carries the design record is merged, which is how the design record is accepted, and the account of the stage shows the first agent created in `draft` through the API with the digest of that design record, and a request without a design record refused with nothing written.

## Decisions of this plan

### The first agent

The first agent is `refund-agent`. It answers a question about one order and refunds the order when the refund rule allows. Its spec states the same values as the fixture agent of phase 1 under its own name, so the two differ in `name` alone and have different hashes.

| Field | Value |
|---|---|
| `name` | `refund-agent` |
| `task` | Answer a question about one order and refund it when the refund rule allows; the answer cites the order status, and a refund is issued only for an order the rule covers |
| `run.shape` | `task` |
| `model` | provider `example`, id `example-model-2026-01-15`, `temperature` 0.2, `max_tokens` 1024 |
| `risk_tier` | `high` |
| `untrusted_inputs` | `run_input` |
| `budgets` | 12 steps; 150 in the minor unit of USD |
| `allowlists.domains` | `orders.example.com`, `loyalty.example.com`, `help.example.com`, `mail.example.com` |
| `policies`, `guardrails`, `memory` | empty, which is all `cursus.agent/v1` accepts today |

| Tool | Effect | Sensitive | Private data | Untrusted output |
|---|---|---|---|---|
| `lookup_order` | `read` | no | yes | no |
| `refund_order` | `write` | quantity `/amount`, unit read from `/currency` | no | no |
| `grant_points` | `write` | quantity `/points`, unit `points` | no | no |
| `fetch_page` | `read` | no | no | yes |
| `send_email` | `send` | no | no | no |

The spec has the three legs of the structural check, which is why its tier is `high`.

The model is a synthetic placeholder. Phase 3 names the provider and the model, and the agent that runs is then a later version that supersedes this one. The same holds for the policies and the guardrails, which enter as new versions when their sections open.

### What the design fixes for phase 3

The run shape is `task`. Two tools have a sensitive effect, `refund_order` and `grant_points`. The run input is untrusted, so every run of the agent has read untrusted content from its first step, and both tools wait for human approval in every run. `send_email` delivers content outside the client's boundary and has no sensitive effect, so it does not wait; the tool takes an order identifier and resolves the recipient itself, which is what bounds where a message can go. The agent uses no memory between runs.

The threat model and the design record rest on four properties that nothing provides yet, and the plan of phase 3 takes them as requirements. Three are of the tools of the demo client:

- `send_email` resolves the recipient from the order and reads no address from the call.
- Each of the four tools that take an order identifier decides, from the claims of the end user, whether the requester may read or act on that order.
- `refund_order` and `grant_points` honour the idempotency key of a dispatch, so a dispatch that is retried has one effect.

One is of Cursus: an approval is of the call with its arguments. The approver is shown the order, the quantity, and the unit read from the arguments, and what is executed is what was approved.

### Names and files

| Kind | Names |
|---|---|
| Agent | `refund-agent` |
| Files of the agent | `examples/refund-agent/agent.yaml`, `examples/refund-agent/threat-model.yaml`, `examples/refund-agent/design-record.yaml` |
| Account of the stage | `docs/lifecycle/design/README.md` |

The directory is a sibling of `examples/fixture-agent/`. The demo client is built in phase 3, and its plan decides whether the files move under the directory of that service. `README.md` does not name the domain of the first agent until results exist; `docs/lifecycle/` documents the agent as it progresses.

### Acceptance and creation

The design record is accepted by the maintainer, by merging the pull request that carries it. The API accepts its form when the version is created: the five sections are present and hold text, and the digest of the record is bound to the version (ADR-0004, ADR-0006). The content is judged by the person who merges.

The agent is created in `draft` from the branch of that pull request, against a stack started for the run, and the account records the commands and what they printed. The hash of the version and the digests of the two documents are computed from content, so the recorded run is bound to the files that are merged.

## Slices

Each slice has an issue on the milestone that carries the text of the slice, and a change to one is made in both.

| # | Slice | Scope | Depends on | Issue |
|---|---|---|---|---|
| 1 | Spec and threat model of the first agent | periphery | none | [#69](https://github.com/AndersonMonteiro/cursus/issues/69) |
| 2 | Design record of the first agent | periphery | 1 | [#70](https://github.com/AndersonMonteiro/cursus/issues/70) |
| 3 | Closing: the first agent created in draft and the account of the design stage | periphery | 1, 2 | [#71](https://github.com/AndersonMonteiro/cursus/issues/71) |

### Delivery groups

The phase has no mechanism, so it has one delivery group, delivered by one pull request that closes the three issues and also carries this plan.

| Group | Slices | Issues | Scope | ADRs | Depends on |
|---|---|---|---|---|---|
| A | 1, 2, 3 | #69, #70, #71 | periphery | none | none |

The slices are implemented in order. The three are required for the closing condition of the phase, and the phase has no hardening slice.

### 1. Spec and threat model of the first agent

- Goal: `refund-agent`, the first agent, exists as a spec and a threat model that the API accepts.
- Files: `examples/refund-agent/agent.yaml`, `examples/refund-agent/threat-model.yaml`.
- Acceptance: The spec states the values listed under "The first agent" of the plan. A dry run of the spec with `agentctl validate` answers its hash and the three legs. The threat model names, in the `concerns` of at least one threat, each tool with untrusted output, each tool with a sensitive effect, and each of the three legs, and its references to the OWASP Top 10 for LLM Applications (2025), the OWASP Top 10 for Agentic Applications for 2026, and MITRE ATLAS are read at the source when it is written. A dry run with the threat model and the design record of slice 2 answers that the documents were checked. The failure case: a threat model in which no threat names `grant_points` is refused, and the fault names the tool.
- Out of scope: policies, guardrails, memory, bindings, the real provider and model, and the demo client service.
- Points of variation: the model is a synthetic placeholder, replaced in phase 3 by a version that supersedes this one (noted seam); the directory may move when the demo client is built (noted seam); the four hosts are synthetic `example.com` names, replaced by a later version when the demo client has addresses (noted seam); the tool set and its declarations are a deliberate commitment that phase 3 builds on.

### 2. Design record of the first agent

- Goal: the reasoning behind the autonomy, the run shape, the budgets, and the allowlists that the spec of `refund-agent` states, and its flow, is written and passes the format.
- Files: `examples/refund-agent/design-record.yaml`.
- Acceptance: The five sections argue the values of the spec and state none of their own. `autonomy` says why an agent is used and where a person decides: `refund_order` and `grant_points` wait for approval in every run, `send_email` does not, and why. `run_shape` says why the run is a task. `budgets` says how 12 steps and the cost limit follow from the flow. `allowlists` says why each tool and each host is needed. `flow` gives the steps of a run with the tools in order and where a run pauses. A dry run with the three files answers `documents checked: yes`. The failure case: the record with one section emptied is refused with the path of that section.
- Out of scope: any change to `cursus.design-record/v1`, and the design record of the fixture agent, which stays as merged.
- Points of variation: the record is revised through `PUT /v1/agents/{agent}/versions/{hash}/design-record` without a new version (noted seam).

### 3. Closing: the first agent created in draft and the account of the design stage

- Goal: the phase's closing condition is shown end to end and written up.
- Files: `docs/lifecycle/design/README.md`, `docs/lifecycle/spec/README.md` (one sentence), `cmd/agentctl/refund_agent_test.go`.
- Acceptance: Against the running stack, `agentctl apply` without the design record is refused with nothing written; with the three files it creates `refund-agent` in `draft`; `agentctl audit verify` passes, and the audit entry of the creation carries the digest of the design record. `docs/lifecycle/design/README.md` holds the account of the stage: its artifacts, its control, the commands with their output, and what the design fixes for phase 3, which is the run shape `task`, the two tools with a sensitive effect, and that every run is marked as having read untrusted content from its first step. A Go test sends the three files of `examples/refund-agent/` through a dry run of the API, compares the hash of the spec and the digests of the two documents with three constants, and checks that the account holds the same three values. The failure case: the test fails when a file of the agent changes or stops being accepted, and when the account records another value.
- Out of scope: `README.md`, promotion, and runs.

## Continuous integration

No job is added. The account of the stage records the hash of the agent and the digests of its documents, and the test of slice 3 runs in the `build-test` job with the others, so a change of a format that the files of the agent no longer pass, or a change of a file whose hash or digest the account does not record, fails the build.

## Out of scope

Any change to the formats of the spec, the threat model, or the design record; the runtime loop, tools and their bindings, the demo client service, the provider and the model the agent runs on, the content of the policy, guardrail, and memory sections, evaluation, and promotion.
