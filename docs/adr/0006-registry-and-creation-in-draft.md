# ADR-0006: Registry and creation of a version in draft

Status: accepted
Date: 2026-11-30

## Context

ADR-0001 states that a version is created in `draft` through the API, that every condition of that transition is verified when the request arrives, and that a version is immutable once created. ADR-0003 and ADR-0004 give the checks of the spec and of its two documents, and ADR-0005 gives the audit log that records the creation. What was missing is where agents and versions are stored, what the application role may do with those rows, how the current state of a version is held, what the endpoint accepts and answers, and how a document is revised afterwards without touching what executes.

Two points of variation are involved. The store is concrete on Postgres, with the repository interface limited to what the tests need to make an audit append fail. Document content is stored apart from the audit entry so that it can be erased later, which is a deliberate commitment.

## Decision

### Tables

Four tables in the `control` schema, every one keyed by tenant first, so that two tenants hold an agent of the same name and no query reaches across tenants without naming one.

| Table | Key | Holds |
|---|---|---|
| `control.agents` | `(tenant, name)` | When and by whom the agent was created, which is when its first version was |
| `control.versions` | `(tenant, agent, hash)` | The spec as JSON, the creator, `supersedes`, and `change_reason` |
| `control.version_documents` | `(tenant, agent, hash, kind, revision)` | One revision of a threat model or a design record: its content, its digest, and the digest it replaced |
| `control.version_transitions` | `(tenant, agent, hash, seq)` | One transition: the state before, the state after, the actor, the reason, and the time |

`supersedes` is a foreign key to a version of the same tenant and agent, and the database checks that it is present exactly when `change_reason` is, and that `change_reason` is one of `spec_change`, `model_retired`, and `tool_contract_changed`.

### State as the latest transition

The current state of a version is the `to_state` of its transition with the highest `seq`, and the current threat model and design record are the rows with the highest `revision` of their kind. Creation writes transition 1, from no state to `draft`, and revision 1 of each document. Nothing in the `control` schema is ever updated.

The application role, `cursus_app`, therefore has `USAGE` on the schema and `SELECT` and `INSERT` on the four tables, and nothing else. An `UPDATE`, a `DELETE`, or a `TRUNCATE` of any of them by the API is refused by Postgres, which is how the content of a version is immutable: the API has no path that changes a spec, and the database would refuse one. Each later migration grants the role what its own tables need.

Concurrency rests on the keys. Two requests that transition one version at once both compute the next `seq`, and the second insert fails on the primary key; two revisions do the same on `revision`, and two first creations of one agent on `control.agents`. The API answers 409 to a unique violation. A row lock would need the `UPDATE` privilege that the role is denied.

Creation reads the agent and then the version, and under READ COMMITTED each statement sees what was committed before it began. A first creation commits the agent together with its version, so a request that finds the agent also finds that version, and a repetition of a committed version answers 200 whichever of the two reads first sees the commit. A request whose reads both came before the commit fails on the key of `control.agents` and answers 409.

### What is stored for a spec

`control.versions.spec` holds the spec as the Go types write it back, which is the content the hash covers (ADR-0003), and not the bytes the client sent. Reading a stored spec and decoding it gives the same hash. A document is stored as sent, since its digest is what identifies it and nothing reads it back yet. Both columns are `jsonb`, which cannot hold U+0000; the decoders refuse it (ADR-0003), so a document that decodes is one the store accepts.

### Creation

`POST /v1/agents/{agent}/versions`, by a `spec_author`, takes a closed JSON object with `spec`, `threat_model`, `design_record`, and the optional `supersedes` and `change_reason`. The body is read up to 1 MiB, since validating a tool schema costs time that grows with its nesting. The checks run in this order, and the first that fails answers:

1. The body is one JSON object with no unknown field, `spec` is present, `change_reason` is one of its three values, and both documents are present: 400 `invalid_body`.
2. The spec decodes and validates (ADR-0003, ADR-0004): 422 `invalid_spec` with every fault and its path.
3. The spec's `name` equals `{agent}`: 422 `name_mismatch`.
4. The threat model decodes and covers the spec, and the design record decodes: 422 `invalid_threat_model` or `invalid_design_record`, with the faults.
5. In one transaction, which reads the agent and then the version: when the agent already holds this hash, the request is compared with the stored version. Equal current document digests, `supersedes`, and `change_reason` answer 200 with the stored version and write nothing; any difference answers 409 `conflict`, and for a document the message points to the revision endpoint. Otherwise the first version of an agent must carry neither `supersedes` nor `change_reason`, a later one must carry both, and `supersedes` must name a version of this agent: 422 `invalid_supersedes`.
6. The agent row when it is the first version, the version, the two documents at revision 1, transition 1 to `draft`, and the audit entry are inserted, and the transaction commits: 201 with the version.

The audit entry has the action `version.created`, the refs `agent`, `version`, and `supersedes` when present, and the digests `spec`, `threat_model`, and `design_record`. It is appended last, so a request that fails holds the head of the chain for as little as possible, and a failed append rolls the creation back with a 500.

`dry_run` is `true` or absent; any other value answers 400, so a client that meant to validate never creates. With `?dry_run=true` the request stops after step 4 and answers 200 with the hash, the three legs, and whether the documents were checked. The documents may be left out of a dry run, in which case the spec alone is checked; they are checked together or not at all. A dry run reads no row and writes none, so it does not report what step 5 would.

The response of every endpoint that returns a version carries `agent`, `hash`, `state`, `created_at`, `created_by`, `supersedes`, `change_reason`, and for each document its `digest` and `revision`; the single-version endpoints also carry `spec`. The list of versions leaves the spec out.

### Reads

`GET /v1/agents`, `GET /v1/agents/{agent}`, `GET /v1/agents/{agent}/versions`, `GET /v1/agents/{agent}/versions/{hash}`, and `GET /v1/spec/schema`, which serves the embedded schema of ADR-0003, answer any authenticated subject of the tenant. An agent or a version of another tenant does not exist for the caller: 404 `not_found`, for a read as for a write. A path the API does not serve answers the same envelope.

### Revision of documents

`PUT /v1/agents/{agent}/versions/{hash}/threat-model` and `.../design-record`, by a `spec_author`, take the document as the body. The document must decode, and a threat model must cover the stored spec, under the rules of ADR-0004. A version of another tenant answers 404, and a retired version answers 409 `version_retired`. When the digest of the body equals that of the current revision, the answer is 200 and nothing is written. Otherwise the next revision is inserted with the digest it replaces in `previous_digest`, and the audit entry `version.threat_model_revised` or `version.design_record_revised` records the new digest and the previous one under `<kind>` and `<kind>_previous`. The hash and the state of the version are not involved, since neither table is touched.

Earlier revisions keep their content until phase 7 decides how it is erased; the audit entry holds the digests only.

### Errors

Every error uses the envelope of ADR-0002. A refused document adds `faults`, a list of `path` and `message`, so a client sees each place to edit.

## Alternatives

**A `state` column on `control.versions`, updated by the application role.** One row per version and no join to read a state. The role would need `UPDATE` on the table that holds the spec, and the database would then enforce immutability only with a column-level grant or a trigger. Keeping every table insert-only gives one rule for the whole schema and makes the history of states a by-product.

**Documents inside the version row.** Fewer tables. A revision would be an update of the version, and erasing a document would touch the row that holds the spec. Separate rows let a revision be an insert and let erasure reach content without the version.

**Locking the version with `SELECT ... FOR UPDATE` before a transition.** The usual way to serialize a state change. It requires the `UPDATE` privilege on the table, which the role does not have on purpose. The primary key on `seq` refuses the second writer just as surely, after the first commits.

**Storing the bytes the client sent.** The stored spec would read exactly as written. Two clients writing one spec would then store two texts for one hash, and the stored text would be the one that happened to arrive first.

**A dry run that consults the database.** It would report a repeated creation or a wrong `supersedes` before the real request. It would also need to run the whole transaction and roll it back, taking the head of the audit chain for a request that writes nothing. The dry run checks what it is sent; the creation reports the rest.

## Consequences

A version, once created, is a set of rows that only grows: more revisions of its documents and more transitions. Reading its current state or document is a query for the latest row, which the registry does in one statement.

The application process cannot alter or remove a stored spec, a document, or a transition, whatever a bug or an injected instruction makes it ask for. The migration role can, and nothing in the schema shows it; the audit chain shows an altered state or document only through the digests it recorded.

Document content is reachable only through the version it belongs to, and no endpoint returns it yet. Erasing it means deleting rows of `control.version_documents` with the migration role, which phase 7 decides. The query that reads a version joins its current documents, so erasure that removes every revision of a document makes the version unreadable; phase 7 either keeps the latest row with its content blanked or changes the join.

A revision reads the state of the version and inserts without a lock, so a revision can land after a retirement that committed between the two. No endpoint retires yet; the phase that builds retirement decides whether the revision key or a check on insert closes it.

Reversing the insert-only rule for one table means granting `UPDATE` on it, which also opens the row lock as an option. Changing what is stored for a spec changes nothing in the hash, since the hash is computed from the decoded spec either way.
