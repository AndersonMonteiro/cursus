# ADR-0005: Audit log

Status: accepted
Date: 2026-11-29

## Context

ADR-0001 states that the audit log is append-only and chained by hash, and that its entries hold references and hashes while the content they refer to is stored where it can be erased. Until now the `audit` schema was empty, and the API, the worker, and the migrations all connected with the superuser that the Postgres image creates, so nothing in the database stood between the application and a change to a stored entry.

This ADR fixes what an entry holds, how entries are chained and verified, how appends are ordered, and which role may do what. The store is concrete on Postgres. The format of the chain carries a version, which is the seam for changing it.

## Decision

### Entries

The log is the table `audit.entries`, one chain for the whole database.

| Column | Content |
|---|---|
| `seq` | Position in the chain, from 1, assigned by the append as the head plus one |
| `chain_version` | Format of the chain the entry was hashed under; `1` today |
| `occurred_at` | Time of the append, from the clock of the process, in microseconds |
| `tenant`, `actor`, `action` | The tenant the entry belongs to, the subject that acted, and what was done |
| `refs` | A JSON object of names to identifiers: what the entry is about |
| `digests` | A JSON object of names to hashes: the content the entry refers to |
| `prev_hash` | Hash of the entry before it, unique |
| `hash` | Hash of this entry, unique |

An entry carries no content. `audit.Append` refuses a digest that is not `sha256:` followed by 64 lowercase hexadecimal digits, and any other string of an entry that is empty, longer than 256 bytes, or not valid UTF-8, since the stored form of an invalid byte would differ from the hashed one. The values of `action` and the names used in `refs` and `digests` are chosen by the mechanism that writes the entry and stated in its ADR.

`seq` does not come from a sequence. A sequence leaves a gap when a transaction rolls back, and a gap would then have two readings. With positions assigned under the lock, a missing position always means a removed entry.

### Chain format, version 1

The hash of an entry is SHA-256 over the following fields, written `sha256:` followed by the digest in lowercase hexadecimal. Each field is written as a netstring, its length in bytes as a decimal number, a colon, the bytes, and a comma, in this order: `chain_version`, `seq`, `occurred_at` as microseconds since the Unix epoch, `tenant`, `actor`, `action`, `refs`, `digests`, `prev_hash`. Numbers are written in decimal. An object is written as the number of its pairs followed by each name and its value, with the pairs ordered by the bytes of the name. The `prev_hash` of the first entry is `sha256:` followed by 64 zeros.

The length prefixes make the encoding unambiguous without a library, so a verifier can be written in a few lines of any language. A second format enters as `chain_version` 2 with its own rule, and the verifier checks each entry under the version it names.

### Appending

`audit.Store.Append` takes a transaction from its caller, so an entry commits or rolls back together with the change it records. It takes a transaction-level advisory lock, `pg_advisory_xact_lock`, on one fixed key, reads the head, computes the hash, and inserts.

Appends are therefore serialized on the head of the chain. The lock is released when the caller's transaction ends, so every audited write waits for the one before it to commit or roll back, across all tenants. A transaction should append as late as it can and do nothing slow afterwards.

The primary key on `seq` and the unique constraint on `prev_hash` state in the database that an entry has one successor. A writer that reads a stale head, because it skipped the lock or runs under a snapshot taken before another append committed, fails on one of them. Callers append at the default isolation level, READ COMMITTED.

### Roles

Two roles connect to the Cursus database through separate variables.

| Role | Variable | May |
|---|---|---|
| Migration role, the one the Postgres image creates | `CURSUS_MIGRATE_DATABASE_URL` | Everything; owns the schemas and tables |
| Application role, `cursus_app` | `CURSUS_DATABASE_URL` | `SELECT` and `INSERT` on `audit.entries` |

The API and the worker read only `CURSUS_DATABASE_URL`. An `UPDATE`, a `DELETE`, or a `TRUNCATE` of `audit.entries` by the application role is rejected by Postgres for lack of privilege. The migration that creates the table grants the two privileges; each later migration grants the application role what its tables need.

The application role is created by the environment, which holds its password: an init script under Compose, a step of the workflow in CI. A migration is committed and applied to every deployment, so it names the role and carries no secret.

### Verification

`audit.Verify` reads the chain in order and returns the number of entries, or the first entry that fails one of four checks: its `seq` follows the previous one, its `prev_hash` is the previous hash, its `chain_version` is known, and its hash recomputes from its content. An altered entry is reported at its own position. An entry rewritten together with its hash is reported at its successor, and a removed entry at the one after the gap.

## Alternatives

**A trigger that rejects every update and delete.** It would bind the owner of the table too. The owner can disable a trigger, so it would add an obstacle and no guarantee, and privileges already reject the application role with nothing to maintain.

**A head row locked with `SELECT ... FOR UPDATE`.** The lock would be visible as data. The application role would need `UPDATE` on that row, which gives it something in the `audit` schema to alter, and the table is one more name to keep consistent with the entries.

**`LOCK TABLE`.** A mode that excludes other writers requires a privilege the application role is denied on purpose.

**SERIALIZABLE transactions with a retry.** No lock is held, and every caller of the log would then carry a retry loop around its whole transaction.

**One chain per tenant.** Writers of different tenants would not wait for each other. A whole chain could then be removed without any other chain showing it, and a verifier would need a list of tenants from outside the log. It is the first thing to revisit if the wait is measured as a problem, as a new chain version.

**RFC 8785 for the hashed form, as for a spec.** One canonical form for the whole project. ADR-0003 confines the canonicalization library to `internal/spec`, and an entry is flat enough that length prefixes do the same work.

**Creating the application role in a migration.** The role would exist wherever the migrations ran, with a password that is either committed or absent.

## Consequences

A change to an entry by the application is refused by the database, and a change by anyone else is found by the verifier, with the position where the chain breaks.

Known limits:

- A role able to delete can remove the last entries of the chain without the chain showing it, since nothing in the remaining entries says that the chain continued. Anchoring the head outside the database closes this and is not built.
- A role able to update can rewrite an entry and every hash after it. The same anchor would show it.
- The migration role is the superuser that the Postgres image creates. Whether migrations get an owner role of their own without superuser rights is left open.
- Throughput of audited writes is bounded by one writer at a time. No measurement exists yet. The lifecycle transitions of phase 1 are rare, and runs, which write far more entries, arrive in phase 3.

The process stamps `occurred_at`, so the order of the chain is `seq` and two entries may carry times out of order when clocks differ between processes.

Tests of the log run against a migrated database and need both variables. They leave their entries behind, because nothing can remove them.

Reversing the role split means pointing `CURSUS_DATABASE_URL` at the migration role, which removes the protection without any change of code; nothing checks at start-up which role the process holds. Replacing the lock, the hash, or the fields of an entry is a new chain version, and entries written under version 1 keep verifying under its rule.
