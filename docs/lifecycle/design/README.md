# Design stage

The design stage ends when the reasoning behind an agent's design is written as its design record and a version carrying that record exists in `draft`. This account shows the stage for `refund-agent`, the first agent, whose files are in [`examples/refund-agent/`](../../../examples/refund-agent/). The agent answers a question about one order and refunds the order when the refund rule allows. Its content is synthetic.

Spec, design, and build are verified together when a version is created, so the run below also takes `refund-agent` through the spec stage, whose mechanisms are shown for the fixture agent in [the account of that stage](../spec/README.md).

## What the stage produces

| Artifact | Where it is |
|---|---|
| The design record, in the format `cursus.design-record/v1` | [`design-record.yaml`](../../../examples/refund-agent/design-record.yaml), stored with the version and bound to it by its digest |
| The values the record argues for: run shape, budgets, tools, and domains | [`agent.yaml`](../../../examples/refund-agent/agent.yaml), inside the hash of the version |
| The threat model, in the format `cursus.threat-model/v1` | [`threat-model.yaml`](../../../examples/refund-agent/threat-model.yaml), stored with the version and bound to it by its digest |
| The record of the creation | One entry of the audit log, holding the hash and the two digests |

The design record holds reasoning and no value of its own. Its five sections say why an agent is used and where a person decides, why the run is a task, how the step and cost budgets follow from the flow, why each tool and each host is on its list, and what the steps of a run are.

## The control

A version is not created without a design record, and the tool and domain allowlists are fixed in the version. The API holds the first by refusing a creation whose design record is missing or has an empty section ([ADR-0004](../../adr/0004-validation-and-structural-check.md), [ADR-0006](../../adr/0006-registry-and-creation-in-draft.md)). It holds the second through the hash: the tools and the domains are part of the content the hash covers ([ADR-0003](../../adr/0003-spec-format-and-version-identity.md)), so a different list is a different version.

The API checks the form of the record. Whether the reasoning is sound is judged by a person: the maintainer accepts the design record by merging the pull request that carries it, as [the plan of the phase](../../plan/phase-2.md#acceptance-and-creation) states. The record can be revised afterwards without a new version, and each revision is recorded with the digest it replaces.

## What the design fixes

The build stage starts from three points of this design.

| Point | Design of `refund-agent` |
|---|---|
| Run shape | `task`: one request about one order, one result, and a wait for an approver that may last days |
| Tools with a sensitive effect | `refund_order`, with the amount and its currency read from the call, and `grant_points`, counted in points |
| Untrusted content | The run input is untrusted, so every run is marked as having read untrusted content from its first step, and both sensitive tools wait for human approval in every run |

`send_email` is the outbound channel and has no sensitive effect, so it does not wait for approval. It takes an order identifier and the client resolves the recipient, which bounds where a message can go. The agent keeps no memory between runs.

The version created here names a placeholder model and carries empty policy and guardrail sections, which is all the format accepts today. The agent that runs is a later version that supersedes this one.

## The environment of the run

The commands below ran on 2026-12-15 against the API of this repository, a Postgres 17.12 container started empty for this run, and the Temporal dev server of `compose.yaml`. Every value is one of the synthetic values of `.env.example`. The database, the roles, the migrations, `.env`, and `agentctl` were prepared as in [the account of the spec stage](../spec/README.md#the-environment-of-the-run), with the container named `cursus-design-stage`.

```
$ curl -sS http://127.0.0.1:18000/readyz
{"status":"ok","checks":{"postgres":"ok","temporal":"ok"}}
$ set -a; . ./.env; set +a
$ export CURSUS_API_URL=http://127.0.0.1:18000
$ export CURSUS_TOKEN="$(agentctl token --subject author-1 --tenant demo --role spec_author)"
$ q() { docker exec -e PGPASSWORD=local-dev-postgres cursus-design-stage psql --host 127.0.0.1 --username cursus --dbname cursus "$@"; }
$ cd examples/refund-agent
```

## Validating

A dry run checks the spec and the two documents and writes nothing. The spec has the three legs of the structural check, which is why it declares `risk_tier: high`.

```
$ agentctl validate -f agent.yaml --threat-model threat-model.yaml --design-record design-record.yaml
hash: sha256:bb97dc5bf7754e8f3682b75ec55df64df41b5ef0501cbfd61781cc24a75c8e42
leg private_data: tools lookup_order
leg untrusted_input: inputs run_input; tools fetch_page
leg outbound: tools send_email
documents checked: yes
```

A design record with a section left empty is refused, and the fault points at the section. Here `dr-empty.yaml` is the record with `run_shape: ""`:

```
$ agentctl validate -f agent.yaml --threat-model threat-model.yaml --design-record dr-empty.yaml
agentctl validate: the API answered 422 invalid_design_record: the design record does not conform to the format
  /run_shape: '' does not match pattern '\\S'
$ echo $?
1
```

## A request without a design record

The same spec sent for creation without its design record is refused, and the command exits with status 1:

```
$ agentctl apply -f agent.yaml --threat-model threat-model.yaml
agentctl apply: the API answered 400 invalid_body: design_record is required
$ echo $?
1
```

Nothing was written. The audit chain is empty, and so are the four tables of the `control` schema:

```
$ agentctl audit verify
entries verified: 0
$ q --command "SELECT (SELECT count(*) FROM control.agents) AS agents, (SELECT count(*) FROM control.versions) AS versions, (SELECT count(*) FROM control.version_documents) AS documents, (SELECT count(*) FROM control.version_transitions) AS transitions, (SELECT count(*) FROM audit.entries) AS audit_entries"
 agents | versions | documents | transitions | audit_entries 
--------+----------+-----------+-------------+---------------
      0 |        0 |         0 |           0 |             0
(1 row)
```

## Creating the first agent in `draft`

With the design record the version is created. Its hash is the one the dry run answered.

```
$ agentctl apply -f agent.yaml --threat-model threat-model.yaml --design-record design-record.yaml
hash: sha256:bb97dc5bf7754e8f3682b75ec55df64df41b5ef0501cbfd61781cc24a75c8e42
state: draft
$ q --command "SELECT (SELECT count(*) FROM control.agents) AS agents, (SELECT count(*) FROM control.versions) AS versions, (SELECT count(*) FROM control.version_documents) AS documents, (SELECT count(*) FROM control.version_transitions) AS transitions, (SELECT count(*) FROM audit.entries) AS audit_entries"
 agents | versions | documents | transitions | audit_entries 
--------+----------+-----------+-------------+---------------
      1 |        1 |         2 |           1 |             1
(1 row)
```

## The design record bound to the version

The audit chain verifies, and its one entry carries the digest of the design record beside the hash of the spec and the digest of the threat model. It holds no content of any of them.

```
$ agentctl audit verify
entries verified: 1
$ q --expanded --command "SELECT seq, tenant, actor, action, jsonb_pretty(refs) AS refs, jsonb_pretty(digests) AS digests FROM audit.entries"
-[ RECORD 1 ]-------------------------------------------------------------------------------------------
seq     | 1
tenant  | demo
actor   | author-1
action  | version.created
refs    | {                                                                                             +
        |     "agent": "refund-agent",                                                                  +
        |     "version": "sha256:bb97dc5bf7754e8f3682b75ec55df64df41b5ef0501cbfd61781cc24a75c8e42"      +
        | }
digests | {                                                                                             +
        |     "spec": "sha256:bb97dc5bf7754e8f3682b75ec55df64df41b5ef0501cbfd61781cc24a75c8e42",        +
        |     "threat_model": "sha256:2a01237c68a16555e222f07aae6e15f623a26fdb33c8304c39ff6d5df6cbe8c2",+
        |     "design_record": "sha256:ad8155bae656d7e89945967cbaa712c70819e298a2c00296053fdbc59183b7a2"+
        | }
```

The digest is computed over the canonical form of the record, so it identifies the content of [`design-record.yaml`](../../../examples/refund-agent/design-record.yaml) as it was sent, and a reader can recompute it from the file.

## What the stage leaves for the next ones

The version stays in `draft`. The build stage gives the agent a runtime: task runs, the tools of the demo client and their bindings, the marks of a run, and the approval that both sensitive tools wait for. The limits of the sensitive operation policy and the guardrails enter the spec when their sections open, each as a new version of `refund-agent`.

The threat model and the design record rest on properties that the build stage has to provide, listed in [the plan of the phase](../../plan/phase-2.md#what-the-design-fixes-for-phase-3): three of the tools of the demo client, and one of the approval, which is of a call with its arguments. Nothing checks the body of a message in this version, which the threat model records as an accepted risk.
