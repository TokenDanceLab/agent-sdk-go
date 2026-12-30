# Running one turn

The application owns credentials, authorization and the final write. The
SDK answers a narrower question after each decision. Can the next step
proceed, and what evidence should the caller keep if it cannot?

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
and call budget. Execution is sequential. Earlier writes are never undone
because a later call failed.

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

## Authority and failure

A proposed call is untrusted input. The executor validates the tool name,
arguments and target, checks current authority, and requests approval when
needed. Bind approval to the exact operation. Recheck cancellation and
permission immediately before a write, especially after waiting for a user.

| Outcome | What the host can rely on |
| --- | --- |
| Success | `Text` is final. Each confirmed tool call has a receipt. |
| Executor returns `ErrDenied` | The host guarantees that the refused call had no effect. |
| Executor returns another error | `Unconfirmed` identifies the call to reconcile at its destination. |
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

## How to verify

The [two-tool example](providers/loop_test.go) exercises three decisions
over each protocol, with streaming both on and off. It checks that each
request includes the previous calls and receipts once, in order.

- [Run controls](control_test.go) and [batch protocol checks](providers/control_test.go)
- [Execution loop](agent_test.go) and [file effects](approval_test.go)
- [Chat Completions](providers/model_test.go) and [native protocol round trips](providers/protocol_test.go)
- [Concurrent runs, cancellation and credential isolation](providers/guards_test.go)
