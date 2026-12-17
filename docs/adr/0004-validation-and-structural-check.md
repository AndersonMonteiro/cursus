# ADR-0004: Validation, the structural check, and the documents of a version

Status: accepted
Date: 2026-11-29

## Context

ADR-0003 defines what one field of a spec can say by itself and leaves to this ADR the checks that read more than one field or a registry. ADR-0001 asks for three things when a version is created: every part of the spec validates, a spec that combines private data, untrusted input, and an outbound channel is held to the highest risk tier, and a threat model and a design record are present and cover what the spec declares.

Two points of variation are involved. The registries of tool types and of guardrail checkers are interfaces, filled in phase 3. The threat model and the design record each carry a `format` field, so either can gain a second format. The three tier values and the reading of the three legs are a deliberate commitment.

## Decision

### Validation

`spec.Validator` holds the two registries, and `Validate` takes a spec that `Decode` returned. It returns the legs of the spec, or every fault it found, each with an RFC 6901 path into the spec, ordered by path. `NewValidator` returns the registries of phase 1.

| Rule | Fault at |
|---|---|
| An agent name matches `^[a-z][a-z0-9-]{0,62}$` | `/name` |
| A tool name matches `^[a-z][a-z0-9_]{0,62}$` and is none of `private_data`, `untrusted_input`, `outbound`, and `run_input` | `/tools/<name>` |
| `budgets.max_steps` and `budgets.max_cost.amount` are at least 1 | the field |
| A tool type is in the registry of tool types, which holds `http` | `/tools/<name>/type` |
| A guardrail entry names a checker in the registry of checkers, which is empty | `/guardrails/<list>/<index>` |
| A domain is an exact host name | `/allowlists/domains/<index>` |
| A tool schema gives `$schema`, wherever the key appears in it, the value `https://json-schema.org/draft/2020-12/schema` and no other | the `$schema` key, under `/tools/<name>/input_schema` or `/tools/<name>/output_schema` |
| A quantity pointer resolves to a numeric argument that every call carries | `/tools/<name>/effect/sensitive/quantity` |
| A unit pointer resolves to a string argument that every call carries | `/tools/<name>/effect/sensitive/unit/pointer` |
| A resource type matches `^[a-z][a-z0-9_]{0,62}$` | `/tools/<name>/effect/resources/<index>/type` |
| A resource pointer resolves to an argument that every call carries: an integer, or a string whose schema states a `maxLength` of at most 256 | `/tools/<name>/effect/resources/<index>/pointer` |
| A spec with all three legs declares `risk_tier: high` | `/risk_tier` |

A registry is an interface with one method, `Known(name) bool`. The tool types `mcp` and `agent` are outside the registry until the ADR of each adds it. A validator without a registry knows no name. A guardrail entry is read as a string that names a checker; the schema of ADR-0003 still accepts only empty lists, so this rule is reached once a later phase opens them.

An exact host name is one that the IDNA lookup processing of UTS #46 returns unchanged, under STD3 rules with the DNS length limits: lowercase, in ASCII form with valid A-labels, without a trailing dot, a wildcard, a scheme, a port, or a path. An IP address is refused, and so is a name whose last label is a number, which URL parsers read as an IPv4 address. Whether the host exists is not checked.

### The dialect of a tool schema

A tool schema is written in JSON Schema 2020-12 (ADR-0003), and the check against the metaschema does not hold it to that: a schema may name another dialect in `$schema`, and the library that compiles it for a call follows what it names. In draft-07 and earlier the keywords beside `$ref` are ignored, so `properties`, `required`, and `maxLength` written there are read by the pointer rules below and enforced on no call.

Validation therefore reads every key of both schemas of a tool, at any depth, and refuses a `$schema` whose value is not exactly `https://json-schema.org/draft/2020-12/schema`. Every key is read, and not only those where the dialect places a schema, because a reference can make a schema of any part of the document.

### The quantity pointer, the unit pointer, and the resource pointer

`effect.sensitive.quantity` is an RFC 6901 JSON Pointer into the arguments of the call. Validation resolves it against the tool's `input_schema`, one reference token at a time. At each level the schema must state `type: object`, since `required` binds only a value that is an object, and the token must be a key of `properties` and be listed in `required`. The schema the pointer reaches must state `type` as `integer`, `number`, or a list of only those. Nothing else is followed: a property declared behind `$ref`, `$dynamicRef`, `allOf`, `anyOf`, `oneOf`, `not`, or `if` is not found, and the fault names the keyword. An item of an array cannot be reached, and neither can anything under a boolean schema. The empty pointer, which names the arguments as a whole, is refused whatever the input schema states.

`effect.sensitive.unit.pointer` is resolved by the same rule and must reach a schema that states `type` as `string`. A unit written as `const` reads nothing from the call and has no rule here.

The `pointer` of an entry of `effect.resources` (ADR-0008) is resolved by the same rule. It must reach a schema that states `type` as `integer`, as `string`, or as a list of only those, and one that admits a string must state `maxLength` as a number from 0 to 256. The reference a call carries there is stored, and the bound is what keeps a stored reference short; dispatch holds the reference itself to 256 bytes (ADR-0008), since `maxLength` counts characters. A `number` is refused, since an identifier is not a fraction.

A combinator beside `properties` does not refuse the pointer. Keywords of one schema apply together, so a sibling can only narrow a property that `properties` and `required` already make present and numeric.

### The structural check

| Leg | Present when |
|---|---|
| Private data | any tool has `private_data: true` |
| Untrusted input | `untrusted_inputs` is not empty, or any tool has `untrusted_output: true` |
| Outbound channel | any tool has `effect.kind: send` |

`Validate` reports each leg with the tools and the untrusted inputs that form it. A spec with all three legs and a tier other than `high` is refused, and the fault lists what forms each leg. One tool can form all three. The tier has no other effect at validation.

### Threat model and design record

Both are JSON documents with a JSON Schema in draft 2020-12, embedded beside the schema of the spec, with closed objects and every field required. `DecodeThreatModel` and `DecodeDesignRecord` apply the refusals of `Decode` in the same order, the depth limit and the refusal of U+0000 included.

```yaml
format: cursus.threat-model/v1
threats:
  - id: <text>
    title: <text>
    description: <text>
    concerns: [<tool> | <untrusted input> | private_data | untrusted_input | outbound]
    references: [<text>]
    mitigations: [<text>]
```

```yaml
format: cursus.design-record/v1
autonomy: <text>
run_shape: <text>
budgets: <text>
allowlists: <text>
flow: <text>
```

A section of the design record, and the `id`, `title`, and `description` of a threat, hold at least one character that is not whitespace. `concerns` has at least one entry. `threats`, `references`, and `mitigations` may be empty.

`CheckCoverage` takes a spec and a threat model and reports faults with paths into the threat model. It refuses a `concerns` entry that is not a tool of the spec, an untrusted input of the spec, or one of the three leg names, and a threat `id` used twice. It then requires a threat that names each tool with `untrusted_output: true`, each tool with a sensitive effect, and each present leg, the leg by its own name. Naming a leg that the spec does not have is accepted. The design record is checked by its schema alone, and the content of both documents is not judged.

The digest of a document is SHA-256 over its RFC 8785 canonical form, written `sha256:` and lowercase hexadecimal, as the hash of a spec is. No array of either document is a set, so two threat models that list the same concerns in another order have two digests.

Templates of both documents are in `docs/templates/`, written in YAML as `agentctl` reads them.

## Alternatives

**The rules in the JSON Schema.** The naming rules and the positive budgets could be a `pattern` and a `minimum`, and a client would see them in the published schema. The registries, the pointer, the host rule, and the tier floor cannot be stated there, so validation would still exist, and the rules would be split between two places by what the schema language happens to express. They are kept together, and mirroring the two simple ones in the schema stays possible by addition.

**Following `$ref` and combinators when resolving the pointer.** More tool schemas would be accepted as written. Whether an argument is always present and always numeric under `oneOf` or behind a reference depends on evaluating the schema, and the policy that reads the quantity at run time would have to agree with that evaluation in every case. Reading `properties` and `required` alone gives one answer that both sides compute the same way.

**Deriving the tier instead of refusing.** The control plane could raise the tier of a spec with three legs by itself. The tier is under the hash and decides what a version requires later, so the author states it and the control plane holds it to the floor.

**Coverage by reference to a catalogue.** A threat could be required to cite an entry of the OWASP lists or of MITRE ATLAS. Those lists change on their own schedule, and a version would become invalid when one did. `references` is free text and the templates point at the lists.

**A host rule written by hand.** A regular expression over labels has no dependency. It accepts any label that starts with `xn--`, valid or not. `golang.org/x/net/idna` was already in the module graph and implements the processing the rule names.

## Consequences

A spec that `Decode` accepts can still be refused, and a client that checks against the published schema alone does not see these rules before sending. The dry run of creation is where it learns them.

A tool whose quantity sits behind a reference or a combinator has to restate that argument under `properties` to be declared sensitive.

An argument of a tool, or a field of what it returns, cannot be named `$schema`, since the key is refused wherever it holds anything but the dialect. A version stored before the rule keeps its spec, and a tool of it whose schema names another dialect fails each call (ADR-0008).

A tool cannot be named `private_data`, `untrusted_input`, `outbound`, or `run_input`, so a `concerns` entry means one thing. A value added later to `untrusted_inputs` becomes a reserved name with it, and the ADR that adds the value states what happens to a stored spec whose tool already carries that name.

Adding a tool type or a checker is an entry in a registry and changes no rule. Changing how a leg is read changes which stored specs would pass, and it changes what `private_data`, `untrusted_input`, and `outbound` mean in every stored threat model, so it is a new `format` value of both.

The host profile is written out option by option, because the library states that its recommended lookup profile may change. A new Unicode version in the library can still change which internationalized names are valid; a name already in ASCII letters, digits, and hyphens is unaffected.
