# Running one turn

An agent pairs a model with tools the application makes available. The SDK
runs the model, invokes requested functions and returns their results to
the model until it gets an answer or reaches a limit.

## From Go function to tool

`providers.Func` pairs a handler with an object schema inferred from its
input struct. The [Pi tool interface](https://github.com/earendil-works/pi/blob/6549fef836a13f6e9e8a073761c809616e5dd19a/packages/agent/src/types.ts#L485-L517)
keeps the tool definition and executable together. The Go binding infers
field names from `json` tags and descriptions from `jsonschema` tags.
Fields with `omitempty` or `omitzero` are optional.

`providers.NewAgent` registers those definitions and builds the dispatcher.
For a custom model use `providers.Bind` to get the definitions and executor.
For a custom schema, use `providers.New` with `Config.Tools` and provide
your own executor.

Each call is checked before its handler runs. Invalid arguments are denied.
The handler owns permissions and business rules. A string result is passed
through. Other results are encoded as JSON. A failure to encode the result
after execution leaves that operation unconfirmed.

## One execution loop

```text
prompt → Model → final text
            │
            └─ tool request → Execute → confirmed receipt → Model
                                 └────→ denied or uncertain → return
```

`Agent.Run` calls the model with the original prompt and a snapshot of
confirmed receipts. It rejects incomplete decisions, duplicate call IDs,
and tool calls on the final permitted step. A final-step call would leave
no opportunity for the model to use its result.

For example, a stock comparison can take three decisions. The first
requests the paper count. The second sees the paper receipt and requests
the ink count. The third sees both receipts in order and answers. Any
text introducing a tool call stays in the assistant history. Only the
answer ends a successful run.

Each successful tool call yields one receipt. A provider can also return
an opaque `Continuation`. It holds the history needed to append the
next results or a follow-up. The loop excludes it from the final result.
It belongs to a single run. A model adapter should treat earlier snapshots
as immutable. Never log continuation data or reuse it for another caller.

The loop copies the receipt slice at each step. Keep outputs small and
limit the number of decisions. Callbacks shared by concurrent runs must
be safe for concurrent use.

## Running controls

`Run` and `RunWith` share one loop. A run admits at most `MaxSteps` model
decisions and `MaxCalls` tool requests. Follow-ups share those budgets.
The loop checks every ID and name in the batch before the first dispatch.
A duplicate, an invalid request or a batch exceeding the remaining budget
prevents the entire batch from starting. Skipped calls consume their IDs
and call budget. Earlier writes are never undone because a later call failed.

The host owns the channels. Polls are nonblocking, ignore blanks, and take
at most one nonblank item per poll. A closed channel drains its buffered
values. Corrections are checked before decisions and dispatches and before
accepting an answer when another step is available. They can replace a stale
answer or skip pending calls. They do not interrupt an in-flight callback.
Use context cancellation when an operation needs to stop.

A follow-up is accepted only after a natural answer with another step
available. On an error, cancellation or exhausted budget, unconsumed items
stay in their channels. `Result.Inputs` records accepted text, the number
of prior receipts and, for follow-ups, the answer just completed.
`Turn.Inputs` and `Turn.Receipts` are snapshots. Keep them private.

`OnEvent` runs synchronously, in order, and must return promptly. Use it
for progress. It never receives prompts, tool arguments, results or opaque
continuations. Treat call IDs and names as untrusted. Every normal return,
including an error return, ends with one `RunFinished` event.

| Event | Interpretation |
| --- | --- |
| `ModelStarted` | A decision step started. |
| `ToolRequested` | One call is about to enter the executor. A correction or cancellation can still prevent it. |
| `ToolConfirmed`, `ToolDenied`, `ToolUnconfirmed`, `ToolSkipped` | A receipt exists, permission was denied, the effect is unknown, or the call never started. |
| `Steered`, `FollowedUp` | The run accepted a correction or a new task. |
| `Answered` | One answer completed. A queued follow-up may still run. |
| `RunFinished` | Inspect the outcome and the returned result. An uncertain effect takes priority over cancellation. |

## Independent reads

Execution is serial by default. To opt in, set `MaxParallelReads` above one
and supply a pure `IsIndependentRead` predicate. The predicate classifies
requests for scheduling. The executor still checks permission and input.
One unclassified request serializes the entire decision, even if it comes
last. Keep writes, dependent reads and approval prompts serial.

For five eligible requests and a limit of two, the loop runs **A and B**,
then **C and D**, then **E**. The limit applies per run. This leaves a slot
idle when one read is slow, but gives the host a predictable point to
stop pending work.

- The loop emits `ToolRequested` in order before launching a group. If a
  correction arrives during preparation, the whole unstarted group and
  all later calls are skipped.
- Once launched, the group finishes before the loop accepts a correction.
  If B finishes before A, receipts and outcome events still report A then B.
  A correction now skips C through E and records two prior receipts.
- Cancellation reaches in-flight executors through their context. The loop
  waits for them. An error stops later groups and the next model decision.
  The result keeps successful siblings, even if an earlier read failed.
  If an executor panics, the loop waits for the group and re-raises the
  panic on the goroutine that called `Run` or `RunWith`.

For example, if A fails and B succeeds, B has a receipt. A denial applies
only to the denied call. Other errors populate `Unconfirmed` and then
`AdditionalUnconfirmed` in request order. The loop joins errors from a
parallel group, so `errors.Is` can match more than one cause.

### Why the group boundary matters

[Pi](https://github.com/earendil-works/pi/blob/6549fef836a13f6e9e8a073761c809616e5dd19a/packages/agent/src/agent-loop.ts#L524-L533)
keeps a whole batch serial if any tool requires it. Here the host must
explicitly identify safe reads. [Google ADK for Go](https://github.com/google/adk-go/blob/ec3c7747bb098a469f3941611c11f25f88ab15fc/internal/llminternal/base_flow.go#L852-L877)
stores concurrent results by request index, which also lets our adapters
pair each response with the right call.

The OpenAI Agents SDK separates [local concurrency](https://github.com/openai/openai-agents-python/blob/e3b476e963b14f31e7f3c6b7de51135aa1afed0c/src/agents/run_config.py#L153-L157)
from the model's ability to request several calls and [fills available slots](https://github.com/openai/openai-agents-python/blob/e3b476e963b14f31e7f3c6b7de51135aa1afed0c/src/agents/run_internal/tool_execution.py#L1822-L1834)
as work finishes. This loop waits for the group. A user who changes course
while A is running can still prevent C from starting, even if B finishes
immediately.

## Authority and failure

A proposed call is untrusted input. The executor validates the tool name,
arguments and target, checks current authority, and requests approval when
needed. Bind approval to the exact operation. Recheck cancellation and
permission immediately before a write, especially after waiting for a user.

| Outcome | What the host can rely on |
| --- | --- |
| Success | `Text` is final. Each confirmed tool call has a receipt. |
| Executor returns `ErrDenied` | The host guarantees that the refused call had no effect. |
| Executor returns another error | Reconcile `Unconfirmed` and any `AdditionalUnconfirmed` calls. |
| Model fails or the context is cancelled | Inspect prior receipts. A write acknowledged during cancellation stays confirmed. |

Request IDs only guard against duplicates **within one run**. A fresh ID
can still propose the same operation. Before a durable write, the host
should record its own operation ID and use destination-side lookup or
idempotency. A process exit discards all in-memory state.

## Protocol adapters

`providers.New` selects one protocol for the run. The official Go clients
handle requests and streamed events. Each adapter maps the provider's
native history back to the same `Step` and `Receipt` interface.

| Protocol | Native continuation | Stream completion |
| --- | --- | --- |
| Chat Completions | Assistant tool calls and a `tool` message linked by `tool_call_id` | Finish reason followed by `[DONE]` |
| Responses | Output items, including returned reasoning items, plus `function_call_output` linked by `call_id` | `response.completed` with a completed response |
| Messages | Assistant content blocks, including signatures, plus a user `tool_result` linked by `tool_use_id` | Closed content blocks, stop reason and `message_stop` |

The default accepts a single call per decision. With `AllowMultipleCalls`,
the adapters validate the full set of tool names and JSON objects before
returning a batch. The executor still validates each schema and permission.
Adapters pair skipped requests with a skip marker so the next message can
correct the task. A skip marker never becomes a confirmed receipt.
Text in a tool-bearing response is never treated as a final answer.
`OnText` receives provisional text and may abort by returning an error.

Pass a trusted endpoint, an explicit key and tool definitions. The adapters
use the individual SDK services so ambient provider keys and profiles are
not selected implicitly. They disable SDK retries and redirects and bound
each response to 4 MiB. A 90-second HTTP timeout applies per request.
Use a context deadline for the full run. HTTP errors expose the status
or a fixed error. Host callbacks are responsible for their own redaction.

## Terminal sessions

The [terminal example](examples/code/) keeps the most recent four completed
questions and answers in memory, up to 4,096 characters each. It sends
them as text with the next question. It keeps provider-specific tool
history inside the current run. Switching models retains that text
history. Clearing the session drops it and the interrupted question.

The tools read regular Go files up to 32 KiB inside an `os.Root`. They skip
hidden paths, symlinks, vendor and node_modules directories. Search checks
at most 256 Go files and returns at most 12 matching lines. The format
check pipes one file into the Go installation's `gofmt` on standard input.
The model cannot supply a command line. Only share a project with an
endpoint you trust.

## How to verify

The [two-tool example](providers/loop_test.go) exercises three decisions
over each protocol, with streaming both on and off. It checks that each
request includes the previous calls and receipts once, in order.

- [Parallel reads](parallel_test.go) and [loopback HTTP benchmark](examples/parallel/main_test.go)
- [Run controls](control_test.go) and [batch protocol checks](providers/control_test.go)
- [Execution loop](agent_test.go) and [file effects](approval_test.go)
- [Chat Completions](providers/model_test.go) and [native protocol round trips](providers/protocol_test.go)
- [Concurrent runs, cancellation and credential isolation](providers/guards_test.go)
