# ADR-0011: Agent credentials

Status: accepted
Date: 2026-12-18

## Context

ADR-0001 separates two kinds of credential. A token identifies a caller of the API (ADR-0002). The credential an agent presents to its tools is another mechanism: it is scoped by version, it never enters the context of a model, and a version is not retired while one of its credentials remains active. ADR-0008 gives dispatch a source of credentials and a binding that names a secret by reference, and leaves to this ADR what the credential is, where its key comes from, and what is recorded.

A tool of the client has to answer three questions about a call without asking Cursus: whether the call comes from this deployment, which version, run, and step it belongs to, and for which end user it acts. Three points of variation are involved. The resolver of a secret is an interface, with the environment first. The kind of a credential is a noted seam: one kind is built, and a static secret is named and not built. The signing algorithm is concrete, with its seam noted.

## Decision

### The run token

The credential of a call is a run token: a JWT signed with HS256, minted by dispatch for one call of one tool and given to the adapter of the type, which presents it as the type states (ADR-0012 for `http`).

| Claim | Content |
|---|---|
| `iss` | `cursus` |
| `jti` | Identifier of the credential: 16 random bytes in hexadecimal |
| `iat`, `exp` | Issue and expiry, in seconds |
| `tenant`, `agent`, `version`, `run`, `step`, `tool` | What the call belongs to. `version` is the hash, and `step` is a number |
| `end_user` | The claims the client passed when it started the run, as it passed them; absent when it passed none |

A token is valid for 60 seconds from its issue. The lifetime is one constant, and it has to cover the time limit of one call of an adapter and the difference between the clocks of the worker and of the tool. A tool accepts a token when the signature verifies under HS256 with the shared key, `exp` is in the future, and `tool` names the tool that was called. The token carries no `aud`: the key belongs to the binding, and the `tool` claim says which tool it was minted for. `end_user` is what a `client_service` asserted at the start of the run. Cursus carries it unchanged and does not verify it, and it comes from the record of the run, never from what a model wrote.

### Where a key comes from

The `secret_ref` of the binding names the key. `credential.Resolver` gives the key of a reference, and its first implementation reads the variable `CURSUS_SECRET_<REF>` from the environment of the worker, as a raw string. The key is resolved at each dispatch and is shared with the tool that verifies the token. It has at least 32 bytes, the minimum RFC 7518 sets for HS256.

Two conditions end a call before the adapter, as `failed` (ADR-0008): `no_secret`, when the reference resolves to nothing, and `key_too_short`. The result of the call says only that the credential could not be issued, since that text goes to the model. The worker logs the reason with the name of the reference. A resolver that cannot be read returns an error, which the caller of dispatch retries.

### What is recorded

Each issue is a row of `control.credentials` and the audit entry `credential.issued`, written in one transaction before the token leaves the issuer. When the transaction fails the token is dropped and dispatch returns an error.

| Column | Content |
|---|---|
| `tenant`, `id` | The key of the row; `id` is the `jti` |
| `kind` | `run_token`, the one kind built |
| `agent`, `version`, `run`, `step`, `tool`, `binding_set` | What the credential was issued for. The version is a foreign key to `control.versions` |
| `issued_at`, `expires_at` | The `iat` and `exp` of the token |

The table is insert-only for the application role, like the rest of the schema (ADR-0006). The audit entry has the actor `control-plane`, as every entry the worker records, and the refs `credential`, `agent`, `version`, `run`, `step`, `tool`, and `set`, without a digest. The token, the key, the secret reference, and the end-user claims are in neither. A dispatch that is retried issues again, so the rows count issues, and one step may have more than one.

The token reaches the adapter and nothing else. The result of a dispatch has no field for it, dispatch replaces the text of an adapter's error (ADR-0008), and `tool.Credential` prints and logs as a fixed text.

### Active credentials and revocation

A credential is active from its issue until its `expires_at`, unless it is revoked. A version has an active credential when `control.credentials` holds such a row for it.

Revocation is built in phase 7, as follows. A revocation is a row that is inserted, with an audit entry of its own, and it names a version. The issuer reads it in the transaction that records the issue, so a revoked version receives no further credential and its calls end before the adapter with a reason of their own. A token already issued is verified by the tool without Cursus and cannot be withdrawn: it ends at its expiry, at most one lifetime after the revocation. The condition of retirement in ADR-0007 is therefore read from the table: the version is revoked and none of its rows has an `expires_at` in the future. A client that cannot wait one lifetime changes the key at the tool, which refuses every token signed with the old one. The table and the endpoint of a revocation are named by the plan of phase 7.

## Alternatives

**A static secret of the tool, passed through.** Many endpoints accept one fixed key, and it needs no verification code at the tool. Such a key says nothing about the version, the run, or the end user, and it stays valid until someone rotates it, so no moment exists at which a version has no active credential. It is the second kind of credential, named by the `kind` column and not built.

**An asymmetric signature with a published key set.** The tool would hold a public key only, so the configuration of a tool could not mint a token. It needs a private key per deployment, an endpoint that publishes the public keys, and a rule for their rotation. The claims and the record stay as they are, which makes it the first replacement of the algorithm.

**One token for the whole run.** One issue and one audit entry per run. The token would be valid for as long as a run may last, which includes a wait for approval, and it could be presented to every tool whose binding shares the key. A token per call names its step and its tool and ends within a minute.

**An opaque token that the tool looks up in Cursus.** Revocation would take effect at once. Every call of a tool would then depend on a request back to the API, and the tools of a client would need a credential of their own to make it.

**A secret store as the first resolver.** Keys would leave the environment of the worker. It adds a service to every deployment, the local one included, and the interface admits it later without a change to the issuer.

## Consequences

A tool can tie each call to a version, a run, a step, and an end user, and can refuse a call made for another tool. The `jti` joins the record of the tool with the access record of ADR-0008.

Every call that reaches an adapter adds one audited write, and appends are serialized on the head of the chain (ADR-0005). An issue is recorded even when the call then fails, so the table says what was issued and the step record says what was called.

The worker holds the key of every binding in its environment, and a tool holds the key of its own. Whoever holds a key can mint a token that its tool accepts, for any run and any end user, so a reference shared by two tools lets each mint for the other. A changed key reaches the worker when it restarts. Rotation of a key while runs are in flight is not designed here.

A reference is not scoped by binding set, by agent, or by tenant: the resolver gives the same key to every binding that names it, and a binding is checked only for the form of its `secret_ref`. Whoever may write a test binding can name the reference of a production key, for a tool of the same name at a host the allowlist of a draft lists. An evaluation run then delivers to that host a token signed with the production key, which the production tool accepts until it expires. The same holds between the tenants of one deployment. Nothing built here prevents it, and the control is not decided: references resolved per set and per tenant, or a claim of the set that a tool verifies, are the two candidates.

The times of a credential come from the clock of the worker, and a tool compares `exp` with its own. A difference close to the lifetime refuses valid calls, which is the first reason to change the constant.

Adding a claim is compatible with a tool that reads the ones it knows. Removing or renaming one breaks the tools that verify it. Replacing HS256 changes what the resolver returns and what a tool is given, and the `alg` header says which one a token was signed with.
