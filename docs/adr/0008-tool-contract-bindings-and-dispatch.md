# ADR-0008: Tool contract, bindings, and dispatch

Status: accepted
Date: 2026-12-17

## Context

ADR-0001 states that every tool follows one contract, that tools are registered by type and dispatched with an idempotency key derived from the run and the step, and that the address of a tool and the reference to its secret are a binding kept outside the version. ADR-0004 holds the registry that says which tool types a spec may name. What was missing is what the adapter of a type receives and returns, the checks a call passes before it leaves, where bindings are stored and who may change them, and what the record of a call says about what the agent touched.

The contract is written with two types in view, `http` and `mcp`, so that the second enters without changing it. Four points of variation are involved. The adapter of a type, the source of bindings, and the source of credentials are interfaces. A tool schema is compiled at dispatch, with compiling it when a version is created as the noted seam. A binding carries the fields of the `http` type, and the fields of another type enter with its ADR. The derivation of the idempotency key is a deliberate commitment.

## Decision

### The contract

`internal/tool` holds the contract. The adapter of a type implements one method, `Call`, and receives the name of the tool and its entry in the spec, the arguments as the model wrote them, the binding of the set the run uses, the credential of the call, and the idempotency key. It returns the result as JSON, or an error. An adapter performs no check of the contract and holds no control: by the time it is called, dispatch has decided that the call may leave.

| Type | In the spec, under the hash | In the binding |
|---|---|---|
| `http` | The contract alone: description, schemas, and the three declarations | `url`, the endpoint, and `secret_ref`, the name of the key its credential is made with |
| `mcp` | The contract, the name of the tool at the server, and the hash that pins its description (ADR-0001) | The address of the server and the reference to its secret |

`mcp` is named here and is not registered: ADR-0004 keeps it outside the registry of tool types, no adapter exists for it, and its fields in the spec and in the binding are decided by its own ADR. A registry in `internal/tool` holds one adapter per type and refuses a second. A process registers its adapters when it starts.

### Dispatch

`Dispatcher.Dispatch` takes the spec of the version that runs, the set of the run, the name of the tool, the arguments, and the end-user claims of the run, which the source of credentials alone reads. The checks run in this order, and the first that fails ends the call without the adapter being called:

1. The tool is in the spec: refused, `unknown_tool`.
2. The arguments satisfy the input schema: refused, `invalid_arguments`. They are refused as well when they are not one JSON value, hold invalid UTF-8, or repeat a key, since the schema would be checked against the last of two equal keys and the tool may read the first.
3. The set of the run has a binding for the tool: refused, `no_binding`.
4. The host of the binding is in `allowlists.domains` of the version, as an exact match: refused, `outside_allowlist`. The binding was checked when it was written, against the versions that existed then; this check is against the version that runs.
5. The type of the tool has an adapter: failed, `no_adapter`.

Dispatch then asks the source of credentials for the credential of the call, calls the adapter, and checks the result against the output schema. The source may end the call there with a reason of ADR-0011: `no_secret` or `key_too_short`, both failed, with a fixed text in the result. An error of the adapter fails the call with `adapter_error`, and a result outside the schema with `invalid_result`, in which case the result is dropped. The text of an adapter's error may hold an address or a credential, so the result of the call carries a fixed text in its place and the model never reads it.

A tool schema passes the metaschema when a version is created and is compiled here (ADR-0003). One that does not compile fails the call with `invalid_tool_schema`: the input schema at step 2, the output schema before the adapter is called, so a tool whose answer could never be accepted is not asked to act. The compiler loads nothing, so a schema that refers to a file or to an address fails to compile and nothing is read; the default loader of the library would open a file. A schema that names a dialect other than 2020-12 does not compile either, at any depth: ADR-0004 refuses it when a version is created, and dispatch holds the same rule for a version stored before it. The JSON Schema library stays in `internal/spec`, which exports the two checks.

A call ends `executed`, `refused`, or `failed`. A refusal is a condition of the call that did not hold, and a failure is a call that could not be carried out or whose result could not be accepted. Both are results, which the loop gives back to the model as an error. The Go error of `Dispatch` is kept for a source that could not be read, which the caller retries. The result carries the `untrusted_output` declaration of the tool, the output, and the fields of the access record.

### Idempotency key

The key of a call is the SHA-256, in lowercase hexadecimal, of four fields written as netstrings in the encoding of ADR-0005: the text `cursus.idempotency/v1`, the tenant, the identifier of the run, and the number of the step in decimal. One run and step give one key, so a dispatch that is retried carries the key of the first attempt, and a tool that honours it acts once. The tenant is part of the key so that two tenants bound to one endpoint never share a key, whether or not the identifier of a run is unique across tenants. The key is 64 characters whatever an identifier of a run looks like.

### `effect.resources` and the access record

A tool may declare where a call carries the identifiers of what it touches:

```yaml
effect:
  kind: read
  resources:
    - type: order
      pointer: /order_id
```

The field is optional and is added to `cursus.agent/v1` by addition (ADR-0003), with the validation of ADR-0004. Its list is ordered, like every array of the format that is not a set.

Once the arguments satisfy the input schema, dispatch reads each pointer and returns the references in the order declared, for an executed call as for a refused or a failed one. A call refused as `unknown_tool` or `invalid_arguments` returns none. A reference is a string, or an integer written as plain digits, of at most 256 bytes. The input schema cannot state all of that: `maxLength` counts characters, and no keyword bounds how an integer is written. An argument that holds no such reference, an absent one included, refuses the call with `invalid_arguments`, and no reference of the call is returned.

The result of a dispatch therefore states the type of the tool, its declared effect, the set, the host of the binding, and the resource references. The type and the effect are absent when the tool is not in the spec, and the host when the set has no binding. The record of runs (ADR-0009) stores them with each step.

This record states what the agent asked for through Cursus, with the effect the tool declares. It does not state what the system of the client did, which is in the logs of that system. A resource reference is copied from arguments a model produced: it is untrusted content, may identify a person, never enters an audit entry, and no control reads it. Resources named only in the result of a tool are not read.

### Bindings

`control.bindings` is keyed by tenant, agent, set, tool, and revision, and is insert-only for the application role like the rest of the schema (ADR-0006). A binding belongs to the agent, so a new version serves under the bindings already set. The current binding is the revision with the highest number, and a removal is a revision without an address.

| Request | Role | Effect |
|---|---|---|
| `PUT /v1/agents/{agent}/bindings/{set}/{tool}` with `url` and `secret_ref` | `spec_author` for `test`, `owner` for `production` | The next revision and the audit entry `binding.set`, in one transaction |
| `DELETE` of the same path | the same | A revision that removes the binding, and `binding.removed` |
| `GET /v1/agents/{agent}/bindings` | any subject of the tenant | The current bindings of both sets |

A `PUT` is refused with 422 `invalid_binding` unless the URL uses `https`, carries no user information, no query, and no fragment, and names a host that is not an address, `secret_ref` matches `^[A-Z][A-Z0-9_]{0,62}$`, and one version of the agent that is not retired declares the tool and lists the host. A `PUT` equal to the current revision answers 200 and writes nothing. Another role answers 403, an agent of another tenant 404, and a removal of a binding that does not exist 404. Two changes at once compute the same revision, and the second fails on the primary key and answers 409.

An audit entry carries the refs `agent`, `set`, `tool`, and `revision`, and the digests `binding` and `binding_previous`: the SHA-256 of `url` and `secret_ref` written as netstrings, for the revision written and for the one it replaces or removes. The address and the reference stay in the table. `GET` shows the reference and nothing resolves it here; the secret it names is the subject of ADR-0011.

## Alternatives

**A contract per type.** Each type would receive exactly what it needs. The policy, the marks of a run, and the record of a call would then read a different shape for each type, and a type added later would bring its own checks. One contract keeps every check in dispatch and leaves an adapter only the transport.

**Compiling tool schemas when a version is created.** A schema that does not compile would be refused before any run. Compiling at dispatch is what a version already stored needs in any case, and the seam stays open for creation to compile as well. One refusal is at creation already, the dialect, because the pointer rules of ADR-0004 are not sound without it.

**A random idempotency key stored with the step.** The key would say nothing about the run. It would have to be written before the call and read again on a retry, which adds a write to every dispatch. A derived key needs no store and is the same wherever it is computed.

**The key as the tenant, the run, and the step in clear.** Readable in the logs of a tool. Its length and its characters would follow the identifier of a run, which another ADR decides, and a tool that limits the header would constrain that decision.

**Bindings inside the version.** One document would hold everything an agent executes with. An address or a rotated secret would then be a new version, evaluated and approved again, and one version could not serve under a test set and a production set.

**Updating a binding in place.** One row per binding. The application role would need `UPDATE` in the `control` schema, and the history of where a tool pointed would exist only in the audit log, as digests.

**Resource references in the audit entry.** One store for what a call did. A reference may identify a person and an audit entry is never erased (ADR-0005), so the reference lives where it can be deleted.

## Consequences

Adding a tool type is an adapter and a registration, an entry in the registry of ADR-0004, and the fields of its binding. The checks of dispatch apply to it unchanged.

A version whose tool schema does not compile is created and fails each call of that tool, with the reason recorded. A tool schema is compiled twice per call; caching by version hash is possible since a version is immutable.

Changing the derivation of the idempotency key gives a retry in flight a key its tool has not seen, so a second derivation enters under another prefix and applies to runs started after it.

A binding is checked against the versions that exist when it is written. A version created later with a narrower allowlist keeps the binding and has its calls refused at dispatch with `outside_allowlist`, which is where the allowlist of the version that runs is enforced.

A binding can be set for a tool of a draft, and nothing in this decision requires an approval of a production binding beyond the role of the request. A binding names its secret by reference, and a reference that resolves to nothing is found at dispatch (ADR-0011). A tool whose endpoint needs a query cannot be bound; a key pasted into a query or a fragment would be stored in a table that is never changed and shown by `GET`.

Reversing the insert-only rule for bindings means granting `UPDATE` on the table, which the test of the privileges of the application role would then refuse.
