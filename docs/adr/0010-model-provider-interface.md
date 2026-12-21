# ADR-0010: Model provider interface

Status: accepted
Date: 2026-12-18

## Context

ADR-0001 names the model provider as a point of variation: an interface, one provider, and a fake in tests. The loop of ADR-0009 calls a model on every turn and must not know which provider answers. The adapter of the first provider is built in phase 3c, so the interface is written now against the documentation of that provider, the Messages API of Anthropic, and exercised by a scripted fake.

Read on 2026-12-18 at platform.claude.com, on the pages of the Messages API reference, defining tools, handling tool calls, stop reasons, errors, and pricing:

- A tool is a `name` matching `^[a-zA-Z0-9_-]{1,128}$`, a `description`, which the reference marks optional, and an `input_schema`. The naming rule of ADR-0004 is a subset of that pattern.
- A response holds content blocks. A tool call is a `tool_use` block with `id`, `name`, and `input`, and one response may hold several. The next message is a `user` message with one `tool_result` block for each call, each naming its call in `tool_use_id`, with `is_error` for a call that failed, and no message may stand between the two.
- `thinking` and `redacted_thinking` blocks go back unmodified and in their original order, and a modified block is refused with a 400.
- Stop reasons: `end_turn`, `max_tokens`, `stop_sequence`, `tool_use`, `pause_turn`, `refusal`, `model_context_window_exceeded`.
- Usage has `input_tokens`, `output_tokens`, `cache_creation_input_tokens`, and `cache_read_input_tokens`. The input of a request is the sum of the three input counts, and thinking is billed within the output count.
- Errors: 400, 401, 402, 403, 404, 409, 413, 429, 500, 504, and 529. The page classes none as retryable; it states that the SDK retries connection errors, timeouts, and the statuses 408, 409, 429, and 500 and above, that a 500 with the header `x-should-retry: false` is not retried, and that a 429 from a spend cap keeps failing. Every response carries a `request-id` header.
- `claude-haiku-5-5` is priced by the length of the prompt of each request, with one set of prices up to 100,000 input tokens and another above. At the lower set a call with 1,000 input tokens costs a hundredth of a cent.

The plan of phase 3a records one more fact, read on 2026-12-16 and not found again on the pages read today: on API version `2026-10-21` a request that carries `temperature`, `top_p`, or `top_k` is refused. It matters to the adapter and changes nothing here, since `model.parameters` stays an open object that the provider checks.

## Decision

### The interface

`internal/model` holds `Provider`, with one method, `Call`, that takes a request and returns a response or an error. The package imports no SDK of any provider.

| Part | Content |
|---|---|
| Request | The model identifier, the parameters as the spec holds them, the instructions, the messages, and the tools, each with its name, description, and input schema |
| Message | A role, `user` or `assistant`, and blocks |
| Block | Text; a tool call with an identifier, a name, and arguments; the result of a tool call, which names its call and carries a flag for an error; or an opaque block |
| Response | Blocks, a stop reason, the four token counts, the cost of the call, and the request identifier of the provider |

An opaque block is one the caller cannot read, such as a thinking block. It is held as the JSON the provider sent, stored with the response, and sent back in its place with its value unchanged: every character of it is kept, and the space between its tokens is not. The loop reads text and tool calls and nothing else.

The interface has five stop reasons of its own: `end_turn`, `tool_use`, `max_tokens`, `refusal`, and `context_window_exceeded`. The loop sends no stop sequence and uses no tool that runs at the provider, so `stop_sequence` and `pause_turn` cannot be answered to it, and an adapter that meets either returns an error. A response states `tool_use` exactly when it holds a tool call; the loop treats a response that breaks this, a stop reason outside the five, a tool call without an identifier, a negative count, or a cost in another currency than the budget of the version as a failure of the provider.

### Cost

The provider reports the cost of each call, and the loop adds the costs. A price that depends on the request, as the one above does, is therefore computed where the request and the usage are both known. The cost is an integer number of millionths of the minor unit of its currency, together with the currency: `budgets.max_cost.amount` is in minor units (ADR-0003), one call costs a small fraction of one, and an integer keeps the sum exact. One minor unit is 1,000,000 of these.

### Errors

An error of a provider is a `model.Error` that states whether it is retryable. The adapter decides the class; for the provider read above, connection errors, timeouts, and the statuses 408, 409, 429, and 500 and above are retryable unless the response says otherwise, and every other status is not. A caller retries only a retryable error. The text of an error may quote the request, so the loop logs its class and stores nothing of it.

### Registration

`model.Registry` holds one provider per name and refuses a second under the same name. The name is the one a spec states in `model.provider`. A process registers its providers when it starts, and a run whose provider has no registration fails with `model_error` (ADR-0009).

### The scripted fake

`internal/model/fake` is a provider that answers from a script, for tests and for the local stack. A script is a JSON document with `format`, which is `cursus.fake-model/v1`, and `turns`. A turn holds what a response holds, and may hold `error` with `retryable` and `times`: the turn then fails that many requests before it answers, or every request when `times` is absent. A script with another format, an unknown field, no turn, or a turn the interface would not accept does not decode.

The fake answers the turn whose position equals the number of assistant messages in the request. A conversation therefore receives its turns in order, and a request that is repeated, as an activity that is retried repeats it, receives the same turn. It keeps every request it received. It fails a request that asks for a turn beyond the script, one that leaves a tool call of an earlier turn without its result in the message that follows, and one that holds a string registered as a canary, looked for in every field as written and as JSON writes it. The worker registers the fake under the name `example` when `CURSUS_FAKE_MODEL_SCRIPT` names a script.

## Alternatives

**Using the SDK types of the provider as the interface.** No translation in the adapter. The loop, the stored content of a run, and the fake would then be written in the types of one vendor, and a second provider would have to imitate them.

**Computing the cost in the loop from a table of prices.** One place for prices. The price read above depends on the length of each prompt, and other providers price by other rules, so the table would have to hold a rule per model. The provider knows its own rule.

**The cost as a decimal number of the currency.** Readable. A sum of many small decimal fractions held as a floating-point number drifts, and the budget it is compared with is an integer.

**A cursor in the fake that advances with each call.** It is the plain reading of "in order". An activity that is retried, or a second worker that takes a run over, would then receive the next turn for the same request, and a test of either would fail for a reason that has nothing to do with the loop.

**Passing a stop reason of the provider through as text.** Nothing to map. The decision function would then branch on the vocabulary of one provider.

## Consequences

A provider is added by an adapter and a registration, and the loop does not change. The adapter owns the check of `model.parameters`, the mapping of stop reasons and of errors, and the price of each call.

The content of a run is stored in the block types of this interface (ADR-0009), so a change to them has to read what is already stored. A block type added later enters as a new kind.

The fake answers by position, so a script describes one conversation: a worker given a script answers every run with the same turns.

A cost is trusted as the provider reports it. An adapter that reports zero makes the cost budget of a version ineffective, which is why the adapter of 3c carries a test of its prices.
