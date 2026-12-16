# Spec stage

The spec stage ends when a version of an agent exists in `draft`. This account shows that transition for the fixture agent of [`examples/fixture-agent/`](../../../examples/fixture-agent/), with the commands that were run and what they printed. The content of the fixture is synthetic; the first agent goes through this stage together with the design stage, in [the account of that stage](../design/README.md).

## What the stage produces

| Artifact | Where it is |
|---|---|
| The spec, as data in the format `cursus.agent/v1` | [`agent.yaml`](../../../examples/fixture-agent/agent.yaml), stored by the control plane as the version |
| The threat model, in the format `cursus.threat-model/v1` | [`threat-model.yaml`](../../../examples/fixture-agent/threat-model.yaml), stored with the version and bound to it by its digest |
| The design record, in the format `cursus.design-record/v1` | [`design-record.yaml`](../../../examples/fixture-agent/design-record.yaml), stored with the version and bound to it by its digest |
| The identity of the version | A hash over the normalized content of the spec |
| The record of the creation | One entry of the audit log, holding the hash and the two digests |

## The control

A version is created in `draft` only when the API has verified every condition of that transition on the request itself. The conditions are listed in [the plan of the phase](../../plan/phase-1.md#conditions-of-creation-in-draft), and each mechanism has its ADR: the format and the hash in [ADR-0003](../../adr/0003-spec-format-and-version-identity.md), validation and the structural check in [ADR-0004](../../adr/0004-validation-and-structural-check.md), the audit log in [ADR-0005](../../adr/0005-audit-log.md), the registry in [ADR-0006](../../adr/0006-registry-and-creation-in-draft.md), and the states in [ADR-0007](../../adr/0007-lifecycle-states-and-suspension.md).

The conditions are held by the API alone. `agentctl` converts the three YAML files to JSON, sends them, and prints what the API answers, so a client that calls the API directly meets the same refusals.

## The environment of the run

The commands below ran on 2026-12-15 against the API of this repository, a Postgres 17.12 container started empty for this run, and the Temporal dev server of `compose.yaml`. Every value is one of the synthetic values of `.env.example`.

The database was started without the init scripts of `compose.yaml`, so the application role was created by hand with the statements the CI workflow uses, and the three migrations were then applied:

```
$ docker run --rm --detach --name cursus-spec-stage \
    -e POSTGRES_USER=cursus -e POSTGRES_PASSWORD=local-dev-postgres -e POSTGRES_DB=cursus \
    -p 127.0.0.1:55432:5432 postgres:17.12
$ export PGPASSWORD=local-dev-postgres
$ q() { docker exec -e PGPASSWORD cursus-spec-stage psql --host 127.0.0.1 --username cursus --dbname cursus "$@"; }
$ q --quiet --set ON_ERROR_STOP=1 \
    --command "REVOKE CONNECT ON DATABASE cursus FROM PUBLIC" \
    --command "CREATE ROLE cursus_app LOGIN PASSWORD 'local-dev-postgres-app'" \
    --command "GRANT CONNECT ON DATABASE cursus TO cursus_app"
$ make migrate
go run -tags postgres github.com/golang-migrate/migrate/v4/cmd/migrate@v4.20.1 -path migrations -database "postgres://cursus:local-dev-postgres@127.0.0.1:55432/cursus?sslmode=disable" up
1/u create_schemas (8.462042ms)
2/u create_audit_entries (18.962708ms)
3/u create_control_tables (30.392959ms)
```

`.env` was a copy of `.env.example` with the Postgres port set to 55432 in `POSTGRES_PORT` and in the two database URLs, and `CURSUS_API_ADDR` set to `127.0.0.1:18000`. The API was started with `make run-api` and answered its readiness probe:

```
$ curl -sS http://127.0.0.1:18000/readyz
{"status":"ok","checks":{"postgres":"ok","temporal":"ok"}}
```

`agentctl` was built from the same commit with `go build -o agentctl ./cmd/agentctl`. It read the variables of `.env`, the address of the API, and a token minted for a `spec_author` of the tenant `demo`:

```
$ set -a; . ./.env; set +a
$ export CURSUS_API_URL=http://127.0.0.1:18000
$ export CURSUS_TOKEN="$(agentctl token --subject author-1 --tenant demo --role spec_author)"
$ cd examples/fixture-agent
```

## Validating

A dry run checks the spec and the two documents and writes nothing. It answers the hash the version will have and the legs of the structural check that the spec has. The fixture has all three, which is why it declares `risk_tier: high`.

```
$ agentctl validate -f agent.yaml --threat-model threat-model.yaml --design-record design-record.yaml
hash: sha256:b22f927c932aa7f9fb0b052f8f6f8f7c93df698185b6c37b399116063a23f7d8
leg private_data: tools lookup_order
leg untrusted_input: inputs run_input; tools fetch_page
leg outbound: tools send_email
documents checked: yes
```

## A request without a threat model

The same spec sent for creation without its threat model is refused, and the command exits with status 1:

```
$ agentctl apply -f agent.yaml --design-record design-record.yaml
agentctl apply: the API answered 400 invalid_body: threat_model is required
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

## Creating the version in `draft`

With both documents the version is created. Its hash is the one the dry run answered.

```
$ agentctl apply -f agent.yaml --threat-model threat-model.yaml --design-record design-record.yaml
hash: sha256:b22f927c932aa7f9fb0b052f8f6f8f7c93df698185b6c37b399116063a23f7d8
state: draft
```

The creation wrote the agent, the version, the two documents, the transition to `draft`, and one audit entry, in one transaction:

```
$ q --command "SELECT (SELECT count(*) FROM control.agents) AS agents, (SELECT count(*) FROM control.versions) AS versions, (SELECT count(*) FROM control.version_documents) AS documents, (SELECT count(*) FROM control.version_transitions) AS transitions, (SELECT count(*) FROM audit.entries) AS audit_entries"
 agents | versions | documents | transitions | audit_entries 
--------+----------+-----------+-------------+---------------
      1 |        1 |         2 |           1 |             1
(1 row)
```

## Verifying the audit chain

`agentctl audit verify` recomputes the chain from its first entry, reading the database as the application role:

```
$ agentctl audit verify
entries verified: 1
```

The entry names the tenant, the subject that created the version, and the action, and it carries the hash of the spec and the digests of the two documents. It holds no content of any of them.

```
$ q --expanded --command "SELECT seq, tenant, actor, action, jsonb_pretty(refs) AS refs, jsonb_pretty(digests) AS digests FROM audit.entries"
-[ RECORD 1 ]-------------------------------------------------------------------------------------------
seq     | 1
tenant  | demo
actor   | author-1
action  | version.created
refs    | {                                                                                             +
        |     "agent": "fixture-agent",                                                                 +
        |     "version": "sha256:b22f927c932aa7f9fb0b052f8f6f8f7c93df698185b6c37b399116063a23f7d8"      +
        | }
digests | {                                                                                             +
        |     "spec": "sha256:b22f927c932aa7f9fb0b052f8f6f8f7c93df698185b6c37b399116063a23f7d8",        +
        |     "threat_model": "sha256:268f7fc84624d3f2e10cd47f142d53aa6568c2b4602b38a8566cb9a5f4995f93",+
        |     "design_record": "sha256:18fd886ccd360925ef5049b624165c229e7d6217782d465de7c4de12e3fa6bdb"+
        | }
```

## What the stage leaves for the next ones

The version stays in `draft`. No path of the API promotes it: the transition to `active` requires evaluation evidence and an owner's approval, which phases 4 and 5 build. The fixture agent exists to show this stage and is never run.
