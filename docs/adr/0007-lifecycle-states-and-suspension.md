# ADR-0007: Lifecycle states and suspension

Status: accepted
Date: 2026-11-30

## Context

ADR-0001 names the five states of a version, `draft`, `active`, `suspended`, `deprecated`, and `retired`, states that suspension takes an active version out of service at once, and leaves the transitions and who may suspend to the phase 1 plan. The plan gives the table of transitions and places most of their conditions in later phases. What this phase needs is one function that answers for the whole table, so that every endpoint that moves a version asks the same question, and the first transition beyond creation, suspension by an owner.

One point of variation is involved. The actor of a transition is a type that admits the control plane beside a subject of the API, since the control plane suspends by itself when evidence fails or expires. The conditions of the edges that later phases build are named now and refused until then.

## Decision

### States and the transition function

`internal/lifecycle` holds the states and `Transition(from, to, actor)`, which returns whether the move is allowed, what it requires, and, when it is refused, why. `StateNone` stands for a version that does not exist yet, so creation is a transition like the others.

| From | To | Who | Requires | Built in |
|---|---|---|---|---|
| none | `draft` | `spec_author` | the conditions of creation (ADR-0006) | phase 1 |
| `draft` | `active` | `owner` | passing evaluation evidence bound to the version hash | phases 4 and 5 |
| `active` | `suspended` | `owner` or the control plane | a reason | phase 1 |
| `suspended` | `active` | `owner` | fresh passing evidence | phase 5 |
| `active`, `suspended` | `deprecated` | `owner` | | phase 5 |
| `draft`, `deprecated` | `retired` | `owner` | no credential of the version remains active | phase 7 |

A pair outside the table is refused as no transition. A pair inside it is refused when the actor lacks the role, and the refusal names the role. A pair whose conditions a later phase builds is refused with the phase named and the requirements listed, so a promotion is refused in every form until phase 5, whoever asks. The two edges this phase builds are allowed, and suspension reports that it requires a reason, which the endpoint enforces.

The function reads no database and holds no state. The caller reads the current state, asks, and acts in the same transaction.

### Actors

`Actor` is an interface with a name and a role check. `Subject` wraps the subject and roles of a request's claims. `ControlPlane` has no role and is admitted only where the table says so, which today is suspension. Phase 6 gives it a caller; nothing calls it in this phase.

### Suspension

`POST /v1/agents/{agent}/versions/{hash}/suspend`, by an `owner`, takes `{"reason": <text>}`. A missing or blank reason answers 400. A version of another tenant answers 404. The registry reads the latest transition of the version, asks `Transition(state, suspended, subject)`, and answers 409 `invalid_transition` with the refusal when it is not allowed, which covers a `draft`, a version already suspended, and every other state. Otherwise it inserts the next transition, from the state it read to `suspended`, with the actor and the reason, appends the audit entry `version.suspended` with the refs `agent` and `version` and the digest `spec`, and commits. The reason stays in the transition row and not in the audit entry, which holds identifiers and hashes only (ADR-0005).

Suspension applies to one version and has no other condition. The table also states that a transition to `suspended` carries a reason. The second of two concurrent suspensions fails on the key of `control.version_transitions` (ADR-0006) and answers 409.

Lifting a suspension, deprecation, retirement, suspension by the control plane, and what happens to runs in flight are outside this phase.

## Alternatives

**A column with the current state, checked and updated by each endpoint.** Each handler would hold its own piece of the table, and a new edge would be a new handler with its own reading of who may ask. One function over the whole table is what keeps the table and the code the same thing.

**The claims as the actor.** No new type. The control plane has no claims, and the function would then take an optional second parameter or a sentinel, which is what the interface expresses.

**Allowing the later edges and checking their conditions where they are built.** The table would be complete from the start. An edge with no condition built yet would be a working promotion without evidence, so the edges are in the table and refused until their phase.

**A reason recorded in the audit entry.** The entry would say why by itself. A reason is free text, which ADR-0005 keeps out of the log; the entry references the version, and the transition row holds the text.

## Consequences

Every state change of a version goes through one function, and the table in this document can be checked against the tests, which enumerate every pair of states and every kind of actor.

An edge of a later phase is enabled by filling its conditions in `Transition` and building the endpoint that calls it, and the tests that refuse it today are the ones to update.

A suspended version cannot be moved again in this phase, so suspension is final until phase 5 builds the return to `active` and deprecation.

Adding a state, or a party other than an owner and the control plane that may ask for a transition, changes the table and this document.
