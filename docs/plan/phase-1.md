# Phase 1: spec

Milestone: [Phase 1: spec](https://github.com/AndersonMonteiro/cursus/milestone/2)

Phase 1 builds the first transition of the agent lifecycle: a version is created in `draft` through the API, and the API refuses the request unless every condition the baseline attaches to that transition is met. At the end of the phase the control plane accepts a spec as data, validates it, identifies it by a hash, checks its threat model and design record against it, records the creation in the audit log, and can suspend a version. No run exists yet, and no version can be promoted.

The phase closes when a fixture agent with synthetic content is created in `draft` through the API by `agentctl apply`, a request without a threat model is refused with nothing written, and `CONTRIBUTING.md` opens periphery work to contributors. The first agent is registered in phase 2, when its design record is accepted.

## Conditions of creation in `draft`

Each condition comes from README or ADR-0001 and is built by the slice named.

| Condition | Slice |
|---|---|
| The spec arrives as JSON and conforms to the published JSON Schema | 1 |
| The version is identified by a hash over normalized content, so two writings of one spec are one version | 2 |
| Every part validates, and every tool declares its effect, whether it touches private data, and whether what it returns is untrusted | 3 |
| A risk tier is declared, and a spec that combines private data, untrusted input, and an outbound channel is refused below `high` | 3 |
| A threat model and a design record are present, cover what the spec declares, and are bound to the hash by digest | 5, 6 |
| The creation is recorded in the audit log in the same transaction | 4, 6 |
| The request comes from a `spec_author`, the creator is recorded, and every row is scoped by tenant | 6 |
| The version is immutable: its content cannot change once created | 6 |
| Revising a document is recorded and leaves the hash unchanged | 7 |

## Decisions of this plan

### Spec fields

```yaml
format: cursus.agent/v1
name: <agent>
task: {description, success_criterion}
instructions: <text>
run: {shape: task | session}
model: {provider, id, parameters}
risk_tier: low | medium | high
untrusted_inputs: [run_input]
budgets: {max_steps, max_cost: {amount, currency}}
tools:
  <name>:
    type: http
    description: <text>
    input_schema: <JSON Schema>
    output_schema: <JSON Schema>
    effect: {kind: read | write | send, sensitive: {quantity, unit}}
    private_data: <bool>
    untrusted_output: <bool>
allowlists: {domains: [...]}
policies: {approval, sensitive_operations}
guardrails: {input: [...], output: [...]}
memory: {corpora, write, retention, compaction}
```

The API accepts JSON; the YAML above is `agentctl`'s way of writing it. Unknown fields are refused and no field has a default, so a default introduced later cannot change the hash of an existing spec. The `tools` map is the tool allowlist, and a map keyed by name keeps tool order out of the hash. `model.id` is the exact identifier the provider serves, never an alias.

Some sections belong to mechanisms that later phases build. The schema of phase 1 states exactly what it accepts for each, so that no slice has to name a field this plan has left open.

| Section | Accepted in phase 1 |
|---|---|
| `model.parameters` | An open object, covered by the hash. The provider checks its content in phase 3. |
| `policies.approval`, `policies.sensitive_operations` | The empty object only. |
| `guardrails.input`, `guardrails.output` | The empty list only. |
| `memory` | The empty object only. `corpora`, `write`, `retention`, and `compaction` are reserved names, accepted from the phase that builds each. |

`cursus.agent/v1` is extended by addition. A later phase adds optional fields inside these sections with the ADR of the mechanism that reads them, and a field that is absent means the mechanism is not used. A spec accepted in phase 1 therefore stays valid and keeps its hash. A change that cannot be made by addition is a new `format` value.

### Tool declarations

`effect.kind` is `read` when the call changes nothing, `write` when it changes state inside the client's systems, and `send` when it delivers content outside the client's boundary. The optional `effect.sensitive` block makes the effect sensitive and states where the quantity and the unit of the operation are read. `private_data` and `untrusted_output` are the other two declarations. All three are under the hash.

The quantity is always read from the arguments of the call, so the amount checked is the amount executed. It is written as an RFC 6901 JSON Pointer that is resolved through the `properties` of the tool's input schema only, without following `$ref` or a combinator such as `oneOf`, and that must reach a property that is required at every level and has a numeric type. A unit written as a pointer is resolved the same way and must reach a property of type string. A pointer that does not resolve this way is refused at validation.

### Structural check and risk tier

The three legs are read from the spec as follows.

| Leg | Present when |
|---|---|
| Private data | any tool has `private_data: true` |
| Untrusted input | `untrusted_inputs` is not empty, or any tool has `untrusted_output: true` |
| Outbound channel | any tool has `effect.kind: send` |

A spec with all three legs must declare `risk_tier: high`. A lower declaration is refused, and the refusal names the tools and inputs that form each leg. The tier has no other effect in phase 1; what `high` requires of a run and of evaluation coverage is stated in the plans of phases 3 and 4.

### Registries read by validation

Validation checks tool types and guardrail checker names against two registries. In phase 1 the registry of tool types holds `http`, and the registry of checkers is empty, so a phase 1 spec carries empty guardrail lists and one that names a checker is refused. Adding guardrails to an agent later is a new version.

The tool type `agent` enters with the ADR on delegation, when an agent requires it. That ADR names the field that identifies the delegated agent, states how the structural check reads the declarations of that agent, and refuses `untrusted_output: false` on such a tool, since what a delegated agent returns is untrusted content for the run that called it.

### Policies, allowlist, and bindings

The approval policy and the limits of the sensitive operation policy are spec fields under the hash, so changing a limit is a new version, evaluated and approved like any other. The domain allowlist lists every domain the agent's HTTP tools may reach under any binding set, test or production, and a binding whose address lies outside it is refused. A production binding changes only by a request from a subject with the `owner` role; the request is its approval and is recorded. Bindings and the enforcement of the allowlist are built in phase 3.

### Threat model and design record

Both are data, stored by the control plane where content can be erased without touching the audit chain, and bound to the version by their digests. The digest of a document is computed over the same canonical form as the hash of a spec, so a client can reproduce it. The threat model lists threats, each naming the tools, untrusted inputs, or legs of the structural check it concerns. Creation is refused when a tool with `untrusted_output`, a tool with a sensitive effect, or a present leg has no threat entry. The design record has five required sections: autonomy, run shape, budgets, allowlists, and flow. The template of the threat model refers to the OWASP Top 10 for LLM applications (2025), the OWASP Top 10 for Agentic Applications for 2026, and MITRE ATLAS.

### Roles

| Action | Role |
|---|---|
| Create a version, validate with a dry run, revise a document | `spec_author` |
| Suspend a version | `owner` |
| Read agents and versions, read the spec schema | any authenticated subject of the tenant |

Owner means any subject holding the `owner` role in the tenant; an agent has no owner field of its own. A version records the subject that created it, which later phases compare with the subject that evaluates it. Every endpoint of this phase is behind authentication, `GET /v1/spec/schema` included. A request that names an agent or a version of another tenant answers 404, for a write as for a read, so the answer does not show that the resource exists.

### States and transitions

| From | To | Who | Conditions built in |
|---|---|---|---|
| none | `draft` | `spec_author` | phase 1 |
| `draft` | `active` | `owner`, with passing evidence | phases 4 and 5 |
| `active` | `suspended` | `owner`, or the control plane | phase 1; phase 6 for the control plane |
| `suspended` | `active` | `owner`, with fresh passing evidence | phase 5 |
| `active`, `suspended` | `deprecated` | `owner` | phase 5 |
| `draft`, `deprecated` | `retired` | `owner` | phase 7 |

An owner suspends at once and gives a reason; there is no other condition. The control plane suspends by itself when red-team evidence fails or expires, without waiting for an owner. Suspension applies to one version. An owner retires a draft that will not be promoted, which gives a draft an exit other than promotion. Phase 1 builds the transition function for the whole table and the suspend endpoint; every other transition is refused until the phase that builds its conditions, so a promotion is refused unconditionally before phase 5. Rollback and how a deprecated version relates to its successor are set in the phase 5 plan and may add an edge.

### Names

| Kind | Names |
|---|---|
| Packages | `internal/spec`, `internal/audit`, `internal/registry`, `internal/lifecycle` |
| Tables | `audit.entries`, `control.agents`, `control.versions`, `control.version_documents`, `control.version_transitions` |
| Endpoints | `POST /v1/agents/{agent}/versions` (with `?dry_run=true` to validate only), `GET /v1/agents`, `GET /v1/agents/{agent}`, `GET /v1/agents/{agent}/versions`, `GET /v1/agents/{agent}/versions/{hash}`, `PUT /v1/agents/{agent}/versions/{hash}/threat-model`, `PUT /v1/agents/{agent}/versions/{hash}/design-record`, `POST /v1/agents/{agent}/versions/{hash}/suspend`, `GET /v1/spec/schema` |
| Commands | `agentctl validate -f <file>`, `agentctl apply -f <file> --threat-model <file> --design-record <file>`, `agentctl audit verify` |
| Environment | `CURSUS_API_URL`, `CURSUS_TOKEN`; `CURSUS_DATABASE_URL` for `agentctl audit verify` |
| Version metadata outside the hash | `supersedes`, `change_reason` with `spec_change`, `model_retired`, `tool_contract_changed` |

An agent is created by its first version. A model retired by its provider is recorded by creating the new version with `supersedes` naming the previous hash and `change_reason: model_retired`.

A dry run checks what it is sent. With the spec alone it validates the spec and reports that the documents were not checked; with the documents it also checks them and their coverage, and answers the hash and the legs. It reads no stored version, so a repeated creation or a wrong `supersedes` is reported by the creation itself (ADR-0006). `agentctl validate` takes `--threat-model` and `--design-record` as optional flags for that reason. The document files are written in YAML and converted to JSON by `agentctl`, as the spec is.

`agentctl audit verify` is the command an operator runs to recompute the audit chain. It reads the database directly with `CURSUS_DATABASE_URL`, since the application role may select the entries (ADR-0005) and phase 1 has no endpoint that reads the audit log.

### Run fields

Phase 1 creates no run. The fields a run carries are named here so that the phase 3 plan starts from them: `shape` (`task`, `session`), `kind` (`evaluation`, `production`), `source`, `parent_run`, and `delegation_depth`. The table is created in phase 3 by the first slice that writes a run.

### Rules of format, identity, and creation

Format and identity:

- Tool schemas are written inline in the spec, in JSON Schema 2020-12, and the version hash covers them as part of the content.
- The hash is SHA-256 over the canonical form of RFC 8785 (JSON Canonicalization Scheme), written `sha256:<hex>`. The agent name is inside the hash; the tenant, the documents, and the version metadata are outside. RFC 8785 sorts object properties and leaves arrays in the order given, so normalization first sorts and deduplicates the two arrays of the spec that are sets, `allowlists.domains` and `untrusted_inputs`. A tool schema is covered as written apart from the order of its properties: arrays inside it, such as `required` or `enum`, are not sorted, and two schemas that differ only there are two versions.
- `model.provider` is checked as a non-empty string until phase 3 names the provider.
- `untrusted_inputs` accepts one value in phase 1, `run_input`.
- `budgets.max_cost` is `{amount, currency}`, with `amount` an integer in the minor unit of the currency, which keeps fractions out of the canonical form. `currency` is three uppercase letters, checked by the schema as a pattern; the code holds no list of ISO 4217 codes.
- The unit of a sensitive operation is either read from the call or fixed by the tool: `unit: {pointer: <JSON Pointer>}` or `unit: {const: <text>}`. The quantity is always a pointer.
- Agent names use lowercase letters, digits, and hyphens; tool names use lowercase letters, digits, and underscores; both start with a letter and have at most 63 characters. A tool is not named `private_data`, `untrusted_input`, `outbound`, or `run_input`, the words a threat model uses in `concerns` for the legs and the untrusted input. The slice that writes the rule reads the tool name constraints of the model provider first.
- An entry of `allowlists.domains` is an exact host name: lowercased, without a trailing dot, with internationalized names in their ASCII form. Wildcards are refused in phase 1.

Creation:

- The request body of creation has the fields `spec`, `threat_model`, `design_record`, `supersedes`, and `change_reason`. The first version of an agent carries neither of the last two; a later version carries both, and `supersedes` must name an existing version of the same agent.
- Creating a version whose hash already exists for the agent answers 200 with the existing version, against 201 for a new one, when the document digests, `supersedes`, and `change_reason` are the same, and writes no audit entry. When any of them differs the request is refused, and for documents the refusal points to the revision endpoints.
- A `PUT` of a document whose digest equals that of the current one answers 200, stores nothing, and writes no audit entry.
- Threat model fields: `format: cursus.threat-model/v1`, `threats[]` with `id`, `title`, `description`, `concerns` (tool names, untrusted inputs, or `private_data`, `untrusted_input`, `outbound`), `references`, and `mitigations`. Design record fields: `format: cursus.design-record/v1` and the sections `autonomy`, `run_shape`, `budgets`, `allowlists`, `flow`.

Environment, files, and ADRs:

- `CURSUS_MIGRATE_DATABASE_URL` for the role that runs migrations, with `CURSUS_DATABASE_URL` kept for the role of the application.
- The fixture agent's files live in `examples/fixture-agent/`.
- ADR numbers: 0003 spec format and version identity, 0004 validation and the structural check, 0005 audit log, 0006 registry and creation in draft, 0007 lifecycle states and suspension.

## Slices

Each slice has an issue on the milestone that carries the text of the slice, and a change to one is made in both. Every core slice that introduces a mechanism carries the `adr-required` label.

| # | Slice | Scope | Depends on | Issue |
|---|---|---|---|---|
| 1 | Spec format | core | none | [#24](https://github.com/AndersonMonteiro/cursus/issues/24) |
| 2 | Version identity | core | 1 | [#25](https://github.com/AndersonMonteiro/cursus/issues/25) |
| 3 | Validation and the structural check | core | 1 | [#26](https://github.com/AndersonMonteiro/cursus/issues/26) |
| 4 | Audit log | core | none | [#27](https://github.com/AndersonMonteiro/cursus/issues/27) |
| 5 | Threat model and design record formats | core | 3 | [#28](https://github.com/AndersonMonteiro/cursus/issues/28) |
| 6 | Registry and creation in `draft` | core | 2, 3, 4, 5 | [#29](https://github.com/AndersonMonteiro/cursus/issues/29) |
| 7 | Revision of documents | core | 6 | [#30](https://github.com/AndersonMonteiro/cursus/issues/30) |
| 8 | Lifecycle states and suspension | core | 6 | [#31](https://github.com/AndersonMonteiro/cursus/issues/31) |
| 9 | `agentctl validate`, `agentctl apply`, and `agentctl audit verify` | periphery | 6 | [#32](https://github.com/AndersonMonteiro/cursus/issues/32) |
| 10 | Contribution guide | periphery | none | [#33](https://github.com/AndersonMonteiro/cursus/issues/33) |
| 11 | Closing: the fixture agent registered | periphery | 7, 8, 9 | [#34](https://github.com/AndersonMonteiro/cursus/issues/34) |
| 12 | Depth limit on a decoded document | core | none | [#49](https://github.com/AndersonMonteiro/cursus/issues/49) |
| 13 | Read, write, and idle timeouts on the API server | core | none | [#50](https://github.com/AndersonMonteiro/cursus/issues/50) |
| 14 | Concurrent first creations of one version | core | none | [#61](https://github.com/AndersonMonteiro/cursus/issues/61) |

Slice 4 has no dependency and can proceed alongside the chain that starts at slice 1. Slices 2 and 3 both follow 1 and can proceed in either order. Slices 7, 8, and 9 can proceed in any order after 6, and slice 10 at any time. Slices 12, 13, and 14 are hardening, have no dependency, and can proceed at any time.

### Delivery groups

Slices 1 and 2 are each delivered by a pull request of their own. The other slices are delivered in groups, one pull request per group, which closes the issue of every slice in it. A group gathers the slices of one mechanism and holds either core or periphery slices, never both. The text of a slice and of its issue is the same inside a group as outside it.

| Group | Slices | Issues | Scope | ADRs | Depends on |
|---|---|---|---|---|---|
| A | 3, 5 | #26, #28 | core | 0004 | slice 1 |
| B | 4 | #27 | core | 0005 | none |
| C | 6, 7, 8 | #29, #30, #31 | core | 0006, 0007 | slice 2, A, B |
| D | 9, 11 | #32, #34 | periphery | none | C |
| E | 10 | #33 | periphery | none | none |
| F | 12, 13 | #49, #50 | core | 0003 | none |
| G | 14 | #61 | core | 0006 | none |

Groups A, B, and E can proceed in parallel. C follows slice 2, A, and B, and D follows C. Slices 1 to 11 are required for the closing condition of the phase. Slices 12 and 13, group F, and slice 14, group G, are hardening: they keep their issues, may be delivered after the phase closes, and do not hold the next phase.

### 1. Spec format

- Goal: the spec exists as Go types and as a JSON Schema, and a document that does not conform is refused with the path of each fault.
- Files: `docs/adr/0003-*.md`, `internal/spec` (types, embedded schema, decoding).
- Acceptance: a conforming spec decodes. The schema accepts for the sections of later mechanisms exactly what the table under "Spec fields" of the plan lists, and ADR-0003 states the rule of extension by addition. The failure tests refuse an unknown field, a missing required field, a tool without one of its three declarations, a `sensitive` block without `quantity` or `unit`, a tool schema that is not valid JSON Schema, a non-empty `policies.approval`, a `memory` that carries a reserved name, an `untrusted_inputs` value other than `run_input`, and a `budgets.max_cost.currency` that is not three uppercase letters, each with the path reported.
- Out of scope: the hash, checks across fields, HTTP.
- Points of variation: run shape is a field now and executed later (interface now); the sections of later mechanisms are extended by addition (noted seam); the JSON Schema library is concrete, confined to `internal/spec` (noted seam).

### 2. Version identity

- Goal: a spec has one hash whatever way it is written.
- Files: `internal/spec` (normalization, hash), ADR-0003 completed.
- Acceptance: two writings of one spec that differ in key order, whitespace, and the order of `allowlists.domains` and `untrusted_inputs` give the same hash. The failure tests show that changing the model identifier, a model parameter, a tool's input or output schema, or any of its three declarations gives a different hash, that reordering an array inside a tool schema gives a different hash, and that a document with a duplicate key is refused. ADR-0003 states what normalization covers and what it leaves as written.
- Out of scope: storage, documents.
- Points of variation: the hash algorithm is written into the hash string, so another can be added (noted seam); canonical form is a deliberate commitment.

### 3. Validation and the structural check

- Goal: every part of a spec validates, and the three legs and the tier floor are computed from the declarations.
- Files: `docs/adr/0004-*.md`, `internal/spec` (validation, registries, structural check).
- Acceptance: a valid spec passes and the result reports which legs are present. The failure tests refuse a spec with all three legs declared `medium`, naming the tools of each leg; the tool type `agent` and any other type outside the registry; any checker name while the registry is empty; a budget that is not positive; an agent or tool name outside the naming rule; a domain entry that is not an exact host; and a quantity pointer that is not RFC 6901, that passes through `$ref` or a combinator, or that reaches a property which is optional or not numeric. They also refuse a unit pointer that does not reach a required property of type string, and a tool named as a leg or as an untrusted input.
- Out of scope: checking that a model or a domain exists, what `high` requires at run time.
- Points of variation: the registries of tool types and checkers are interfaces now, filled in phase 3; the three tier values are a deliberate commitment.

### 4. Audit log

- Goal: an append-only log, chained by hash, that the database itself protects and a verifier can recompute.
- Files: `docs/adr/0005-*.md`, `internal/audit`, `internal/config`, a migration for `audit.entries` and for separate migration and application roles, `compose.yaml`, `.env.example`, `Makefile`, the CI service container.
- Acceptance: an entry holds references and hashes, never content, and is appended inside a transaction the caller provides. Appends are serialized on the head of the chain, and ADR-0005 states the rule and its cost, which is that every audited write waits for the one before it. The application role inserts and selects; an update or a delete is rejected by the database. The migration role and the application role connect through separate variables. The failure tests alter a row with the migration role, after which the verifier reports the entry where the chain breaks, and run concurrent appends, after which the chain has one successor per entry and verifies. ADR-0005 records as a known limit that a role able to delete can remove the last entries of the chain without the chain showing it.
- Out of scope: writes from Temporal activities and their idempotency on run and step, the record of sensitive operations, trace correlation, anchoring the head of the chain outside the database.
- Points of variation: the store is concrete on Postgres, with a repository interface for tests only; the chain format carries a version (noted seam).

### 5. Threat model and design record formats

- Goal: the two documents are data the control plane can check against a spec.
- Files: `internal/spec` (document types, schemas, coverage check, digest), templates of both documents, ADR-0004 extended.
- Acceptance: documents that cover the spec pass, and the digest of a document is the same for two writings of it. The failure tests refuse a threat model with no entry for a tool with `untrusted_output`, for a tool with a sensitive effect, and for a present leg; a threat whose `concerns` names a tool or an untrusted input that the spec does not declare; and a design record with a missing or empty section.
- Out of scope: judging the quality of the content, the control mapping to OWASP and MITRE ATLAS, which is a periphery slice at the end of phase 3.
- Points of variation: both formats carry a `format` field (noted seam).

### 6. Registry and creation in `draft`

- Goal: `POST /v1/agents/{agent}/versions` creates a version in `draft` when every condition holds and writes nothing otherwise, and a version cannot change once created.
- Files: `docs/adr/0006-*.md`, `internal/registry`, a migration for `control.agents`, `control.versions`, `control.version_documents`, `control.version_transitions`, `cmd/api` routes, the JSON envelope for 404.
- Acceptance: a valid request from a `spec_author` returns the version with its hash, state, creator, and document digests, and the audit log holds the creation. `?dry_run=true` checks what it is sent and writes nothing. The read endpoints and `GET /v1/spec/schema` answer an authenticated subject. The content of a version is immutable: the API has no path that changes it, and the database rejects a change by the application role. ADR-0006 chooses how the current state is held, either as a column the application role may update alone or as the latest row of `control.version_transitions` with `control.versions` insert-only. The migration grants the application role, which slice 4 creates, only the privileges ADR-0006 states for each table. The failure tests show that a request without a threat model, without a design record, from another role, with a spec that fails validation, or with a spec whose `name` differs from `{agent}` in the path is refused with no row written; that a failed audit insert rolls the creation back; that a repeated creation returns the existing version and writes no audit entry; that a repeated creation whose document digests, `supersedes`, or `change_reason` differ is refused; that a `supersedes` naming a version that does not exist or that belongs to another agent is refused; that a first version carrying `supersedes` or `change_reason`, and a later version missing either, are refused; that an update of a version's content is rejected by the database; that one tenant cannot read another's agent; and that two tenants can each hold an agent of the same name.
- Out of scope: any transition out of `draft`, bindings, runs.
- Points of variation: repository interface for tests only; document content is stored apart from the audit entry so that it can be erased (deliberate commitment).

### 7. Revision of documents

- Goal: a threat model or a design record is revised without changing what executes.
- Files: `internal/registry`, ADR-0006 extended.
- Acceptance: a `PUT` by a `spec_author` stores the new document, keeps the previous digest in the record, appends an audit entry, and leaves the hash and the state unchanged. A `PUT` of a document whose digest equals that of the current one answers 200, stores nothing, and writes no audit entry. The failure tests refuse a revision that no longer covers the spec, a revision of a retired version, and a revision by another role, and show that a revision of a version of another tenant answers 404 with nothing written. The test places a version in `retired` directly in the database, since no retirement exists.
- Out of scope: erasure of earlier content, which belongs to phase 7.

### 8. Lifecycle states and suspension

- Goal: the transitions of a version are one function, and an owner can suspend.
- Files: `docs/adr/0007-*.md`, `internal/lifecycle`, `internal/registry` (suspend handler), `cmd/api` routes.
- Acceptance: the transition function answers, for a state, a target, and an actor, whether the transition is allowed and what it requires, for the whole table under "States and transitions" of the plan. `POST .../suspend` by an `owner` with a reason moves an active version to `suspended`, writes the transition record and the audit entry in one transaction. The failure tests refuse every edge outside the table, a suspension without a reason or by another role, a suspension of a `draft`, a promotion in any form, and the second of two concurrent transitions of one version, and show that a suspension of a version of another tenant answers 404 with nothing written. The test places a version in `active` directly in the database, since no promotion exists.
- Out of scope: promotion, lifting a suspension, deprecation, retirement, suspension by the control plane, runs in flight.
- Points of variation: the actor is a type that admits the control plane besides a subject (interface now); conditions of later edges are named and refused (noted seam).

### 9. `agentctl validate`, `agentctl apply`, and `agentctl audit verify`

- Goal: a spec written as `agent.yaml` is validated and applied from the command line through the API, and the audit chain is verified from the command line.
- Files: `cmd/agentctl`.
- Acceptance: `validate` converts the file to JSON, calls the dry run with the documents when their flags are given, and prints the hash, the legs present, whether the documents were checked, and each fault with its path. `apply` creates the version and prints its hash and state. `audit verify` connects with `CURSUS_DATABASE_URL`, calls `audit.Verify`, and prints the number of entries verified. The failure tests cover a refused spec, a missing document file, a YAML file with a duplicate key, a YAML value such as `no` that an older YAML reading would turn into a boolean, an unreachable API, and a refused token, each with a non-zero exit and without printing the token. For `audit verify` they cover a chain with an altered entry, which exits non-zero and prints the position of the entry where the chain breaks, and an unreachable database, which exits non-zero without printing the database URL.
- Out of scope: any validation performed by the command itself; the API is the only validator. An endpoint that reads the audit log, and any check of the chain other than `audit.Verify`.
- Points of variation: the YAML library is concrete and confined to `cmd/agentctl` (noted seam).

### 10. Contribution guide

- Goal: a contributor knows how to take a periphery slice.
- Files: `CONTRIBUTING.md`, `.github/ISSUE_TEMPLATE/`, `README.md` ("How the work is done" shortened).
- Acceptance: the guide states Conventional Commits, branch naming, issue before pull request, the walkthrough and the reviewer note, an ADR before a mechanism, tests under failure, and that contributions are accepted under Apache 2.0 with nothing to sign.
- Out of scope: a code of conduct beyond a pointer, `CODEOWNERS`.

### 11. Closing: the fixture agent registered

- Goal: the phase's closing condition is shown end to end and written up.
- Files: `examples/fixture-agent/` (spec, threat model, design record), `docs/lifecycle/spec/`.
- Acceptance: against the running stack, `agentctl apply` creates the fixture agent in `draft`, `agentctl audit verify` passes, and the same command without the threat model is refused with nothing written. `docs/lifecycle/spec/` holds the account of the stage with the commands and their output.
- Out of scope: the first agent, which is registered in phase 2.

### 12. Depth limit on a decoded document

- Goal: the work one request can cause in validation is bounded by the depth of the document, as it already is by its size.
- Context: `registry.MaxBodyBytes` bounds a body at 1 MiB. Several checks of `spec.Decode` grow with the square of the nesting depth: the duplicate-key scan and the validation of a tool schema against the metaschema. The walkthrough of PR #36 measured about one second of CPU for one schema nested 8,000 deep in 67 KB. A review on 2026-12-02, on a development machine, measured 17.7 seconds of CPU and 9.6 GiB of cumulative allocation for a valid body of 1 MiB holding 14 tool schemas nested 9,000 deep. The request is open to any `spec_author`, and a dry run leaves no audit entry.
- Files: `internal/spec` (the shared decoder and its tests), `internal/registry` (one test through the API), `docs/adr/0003-spec-format-and-version-identity.md`, `docs/adr/0004-validation-and-structural-check.md` where it describes the decoding of the two documents, `docs/plan/phase-1.md` (this slice added as hardening).
- Acceptance: `Decode`, `DecodeThreatModel`, and `DecodeDesignRecord` refuse a document whose arrays and objects are nested deeper than a fixed limit, with one fault at the root that states the limit. The check reads the tokens once, builds nothing, and runs before every check whose cost grows with depth: the duplicate-key scan, the U+0000 scan, the schema, and the metaschema of a tool schema. The limit is one constant; 64 is proposed, and the PR confirms that every fixture of the repository stays under it. ADR-0003 states the limit, how depth is counted, and that a client validating against the published schema alone does not see this refusal. The failure tests cover: a document at the limit, accepted; one level beyond, refused, nested by objects, by arrays, and inside a tool schema; each of the two documents beyond the limit; a body of 1 MiB with tool schemas nested thousands deep, refused with that one fault; the same body sent to the API for creation and as a dry run, answered 422 with nothing written.
- Out of scope: a limit on concurrent validations, a time limit per request, a linear rewrite of the duplicate-key scan, and any change to `MaxBodyBytes`.
- Points of variation: the limit is a constant of `internal/spec` (noted seam).
- Hardening: it does not hold the closing of the milestone.

### 13. Read, write, and idle timeouts on the API server

- Goal: a client that sends its body slowly, reads the answer slowly, or keeps an idle connection cannot hold a connection of the API open without bound.
- Context: `cmd/api` sets `ReadHeaderTimeout` only. A review on 2026-12-02 observed, against the running API, that a request whose headers were sent and whose body then stalled was still open after 25 seconds. By the documentation of `net/http`, an idle keep-alive connection has no deadline when `IdleTimeout` and `ReadTimeout` are both zero.
- Files: `cmd/api`, `docs/plan/phase-1.md` (this slice added as hardening).
- Acceptance: The server of `cmd/api` sets `ReadTimeout`, `WriteTimeout`, and `IdleTimeout` as constants beside `readHeaderTimeout`. The values are chosen in the PR against the current documentation of `net/http` and listed under "Decisions taken"; the write timeout is longer than the longest request the API serves today. The failure tests build the server through the same function `cmd/api` uses, with short timeouts, and cover: a request whose headers arrive and whose body stalls, closed by the server within the read timeout; a keep-alive connection left idle after a first request, closed within the idle timeout; a complete request, answered as before.
- Out of scope: rate limiting, an access log, a request identifier, metrics, `statement_timeout` and `lock_timeout` in Postgres, the size of the connection pool, and pagination of the list endpoints.
- Points of variation: the three values are constants (noted seam); a deadline per request with `http.ResponseController` is the later option.
- Hardening: it does not hold the closing of the milestone.

### 14. Concurrent first creations of one version

- Goal: concurrent creations of one version answer what ADR-0006 states: one 201, and 200 or 409 for the others. None answers 422.
- Context: `TestConcurrentCreationsOfOneVersionYieldOneRow` fails on `main` with "a creation answered 422". PR #51 found it in CI on code it does not touch and measured 30 failures in 300 local runs. `build-test` is a required check, so about one run in ten of any branch fails until this is fixed. The creation in `internal/registry/create.go` reads the version and then, in `insertVersion`, reads the agent. The transaction runs at READ COMMITTED, so each statement sees what was committed up to that statement. With two identical first creations of an agent: request A reads the version and finds none; request B inserts the agent and the version and commits, answering 201; request A reads the agent and finds it; request A carries no `supersedes`, so it answers 422 `invalid_supersedes`, "a later version of an agent carries both supersedes and change_reason". Request A is a repetition of the version B created, which answers 200. No row is written wrong; the defect is the answer. A client that applies one spec from two jobs at once receives a validation error for a valid request. ADR-0006 states that concurrency rests on the keys and that a unique violation answers 409, without a lock. The correction keeps that rule, or changes the ADR in the same PR and states why.
- Files: `internal/registry/create.go`, `internal/registry/registry_test.go`, `docs/adr/0006-registry-and-creation-in-draft.md` if the rule it states changes or gains a sentence, `docs/plan/phase-1.md` (this slice added as hardening).
- Acceptance: identical concurrent creations of the first version of an agent answer one 201 and, for each of the others, 200 or 409; one agent, one version, two documents, one transition, and one audit entry are written. A request that is a repetition of a committed version answers 200 whichever statement first sees the commit. The refusals of `supersedes` and `change_reason` for requests that are not repetitions stay as they are, with their tests unchanged. The PR reproduces the failure before the correction and records the count of failures over at least 300 runs of `TestConcurrentCreationsOfOneVersionYieldOneRow` with `-race`, before and after; after, none fails. A test that forces the interleaving above is added if one can be written without a hook in production code; if not, the PR states it and the repeated run is the evidence.
- Out of scope: the revision that can land after a retirement, which ADR-0006 leaves to the phase that builds retirement; retries inside the API; a change of isolation level; the 409 answered to a unique violation and its message; the audit chain lock of ADR-0005.
- Points of variation: proposed: read the agent before the version, so a request that finds the agent then reads the version after the commit that created both, with no lock. The alternative is a transaction-level advisory lock per tenant and agent taken before the first read, which changes what ADR-0006 states about concurrency.
- Hardening: it does not hold the closing of the milestone. It corrects slice 6 (#29) and makes the required `build-test` check reliable.

## Continuous integration

No job is added. The tests of slices 4, 6, 7, 8, 12, and 14 run against the Postgres service container of `build-test`, which applies the migrations before the tests.

## Out of scope

Runs and the runs table, the runtime loop, tool dispatch, the tool type `agent`, bindings, agent credentials, guardrail checkers, the content of the policy and memory sections, the enforcement of policies and of the domain allowlist, evaluation evidence, promotion, deprecation, retirement, and the first agent.
