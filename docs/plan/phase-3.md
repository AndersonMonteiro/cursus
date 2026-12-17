# Phase 3: build

Phase 3 takes the first agent through the build stage, at the end of which its version runs. The phase holds more mechanisms than one plan can carry, so it is divided into four parts. Each part has a milestone, a plan of its own in `docs/plan/`, a closing condition that the API or a command shows, and three or four delivery groups. This document states the division, and the slices of a part are in the plan of that part.

`refund-agent` stays in `draft` through the whole phase, so every run of phase 3 is an evaluation run under the test bindings.

| Part | Mechanisms | Depends on |
|---|---|---|
| [3a: runs](https://github.com/AndersonMonteiro/cursus/milestone/4) | The runtime loop on Temporal for task runs, with the step and cost budgets and the audit entries of runs; the model provider interface and its fake; the tool contract, bindings, and dispatch; agent credentials; the HTTP adapter and the tools of the demo client | phases 1 and 2 |
| [3b: approvals](https://github.com/AndersonMonteiro/cursus/milestone/10) | The marks of a run; the sensitive operation policy; the wait for human approval, approval through the API, and suspension of runs in flight | 3a |
| [3c: guardrails](https://github.com/AndersonMonteiro/cursus/milestone/11) | The guardrail pipeline with the hook for a client's checker; the built-in checkers; the adapter of the model provider | 3a |
| [3d: demo](https://github.com/AndersonMonteiro/cursus/milestone/12) | The demo client service; the three screens; spans without content at the model, tool, and policy boundaries; the mapping of the controls to the OWASP guidance and MITRE ATLAS; the account of the build stage | 3b, 3c |

3b and 3c do not depend on each other and can proceed in parallel.

## Closing conditions

| Part | Closes when | `refund-agent` then |
|---|---|---|
| 3a | The API shows an evaluation run of `refund-agent` that ended with a result after calling `lookup_order` through its test binding | Answers a question about an order, reads the help page, and sends the message. A call to `refund_order` or `grant_points` is refused, since nothing can approve it yet |
| 3b | The API shows a refund waiting for approval with its order, quantity, and unit, and the approved call is executed once with those arguments | Refunds and grants points with a person's approval given through the API, in a version that states the limits of the policy. It names no checker and has no screen |
| 3c | The API shows a run that a checker blocked, with the block in the run record and in the audit log | Runs on the model of a provider, in a version that names its checkers |
| 3d | `make demo` runs the full scenario end to end | Is provisioned, run, and approved by the demo client, with the approval queue on screen |

## What the design of the first agent requires

The plan of phase 2 lists four properties that the design rests on. 3a takes the three of the tools of the demo client: `send_email` resolves the recipient from the order, each tool that takes an order identifier decides from the claims of the end user, and `refund_order` and `grant_points` honour the idempotency key of a dispatch. 3b takes the one of Cursus: an approval is of the call with its arguments.

## Tool types

The ADR of the tool contract, in 3a, is written with the `http` and `mcp` types in view, and 3a builds `http`. The `mcp` type, delegation to another agent, and an agent of another system over A2A are built when an agent requires them (ADR-0001), and `refund-agent` requires none.

## Out of scope

Evaluation evidence, promotion, and everything a later phase builds; the content of spans, with its masking and retention, which phase 6 builds.
