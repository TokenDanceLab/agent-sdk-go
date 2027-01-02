# How the SDK runs an agent

Read this document when you need the current execution, recovery, protocol
and editor runtime contracts implemented in this tree.

An agent pairs a model with tools the application makes available. The SDK
runs the model, invokes requested functions and returns their results to
the model until it gets an answer or reaches a limit.

For signatures, defaults and examples, see the Go reference for [agents](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go),
[providers](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go/providers)
and [sessionfile](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go/sessionfile).
Use the version selector for a release or `go doc` for the local module.
[RFCs](docs/rfcs/README.md) record proposed changes and the reasons behind
design decisions.

## Choose the lifetime of the state

| Entry point | State available after a return | After a process exit |
| --- | --- | --- |
| `Agent.Run` or `Agent.RunWith` | The returned `Result` | Only what the caller saved |
| A zero-value `Session` | Completed branches and at most one pending turn | In-memory state is lost |
| `sessionfile.Open(path)` or `agents.OpenSession(store)` | The same session API with an exclusive journal | Reopen the durable store and inspect `Pending()` before continuing |

The model, executor and budgets belong to `Agent`. A `Session` owns its
history window and any journal. Pass `Controls` to `RunWith` and `Resume`
for per-run input, events, optional `Host` callbacks and runtime `Hooks`. A
Host enables strict model reconciliation in a session. It does not add
storage. The [editor runtime](#editor-sessions) has its own transcript format.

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

Each call is checked before its handler runs. Invalid JSON, schema mismatches
and unknown fields return a recoverable tool error by default so the model can
fix the arguments within its remaining budget. Unknown tool names and canceled
contexts remain denied. The handler owns permissions and business rules. A
string result is passed through. Other results are encoded as JSON. A failure
to encode the result after execution leaves that operation unconfirmed.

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
| `ToolConfirmed`, `ToolErrored`, `ToolDenied`, `ToolUnconfirmed`, `ToolSkipped` | A receipt exists, a model-correctable error was recorded, permission was denied, the effect is unknown, or the call never started. |
| `Steered`, `FollowedUp` | The run accepted a correction or a new task. |
| `Answered` | One answer completed. A queued follow-up may still run. |
| `RunFinished` | Inspect the outcome and the returned result. An uncertain effect takes priority over cancellation. |

## Lifecycle hooks

`Controls.Hooks` attaches runtime-only cross-cutting callbacks to one run.
Hooks are never persisted, are not part of `Host.policy`, do not change the
cursor format and require no journal migration. A resumed session may attach
different hooks or none. Shared `Hooks` and the callbacks they call must be
safe for concurrent use. Three callbacks cover the loop boundaries:

- `AroundModel(ctx, ModelCall, next)` wraps one model attempt after projection,
  the `BeforeModel` guard, `ModelStarted` and the attempt checkpoint save.
  `ModelCall` carries `RunID`, `AttemptID`, `Step` and a `Turn` snapshot whose
  `Continuation` is nil. `ctx` carries the attempt reporter, so `AttemptID`,
  `ReportModel` and `EmitText` work inside the hook as they do inside `Model`.
- `AroundTool(ctx, ToolCall, next)` wraps one authorized tool execution after
  `ToolRequested`, the `BeforeTools` guard, corrections, handoff planning and
  the in-flight save. `ToolCall` carries `RunID`, `OperationID` (the same value
  as `OperationID(ctx)`, empty outside a session), `Step` and the exact `Call`.
  `ctx` carries the operation key, and `next` keeps `OperationID(ctx)`
  identical inside `Execute`.
- `OnRunFinish(ctx, RunSummary)` runs once on every normal return of `RunWith`,
  `Run` or `Resume`, including error and cancellation returns, after the final
  result and any turn commit or `Committed` stream, and before `RunFinished`.
  `RunSummary` holds a `Result` snapshot and the returned error; mutating it
  cannot change the return. `RunID` is empty when validation failed before a
  turn was created or loaded. A panic in a callback or hook skips
  `OnRunFinish` and propagates unchanged.

Model attempt order is `Host.Project` → `Host.Before` (`BeforeModel`) →
`ModelStarted` → attempt save → `AroundModel` → `Model` → decision validation
and save → `Host.Stream` (`Accepted`). Tool order is `ToolRequested` →
`Host.Before` (`BeforeTools`) → correction and context checks → handoff `Plan`
→ intent and in-flight save → `AroundTool` → `Execute` → outcomes saved →
outcome event per call in request order → `ToolSkipped`. Hooks are not called
for work stopped before these points, such as a guard denial or pause, a
correction, a skipped sibling, a failed handoff plan, `Execute == nil` or an
exhausted budget. Independent parallel reads call `AroundTool` concurrently;
receipts and events stay in request order, and a panic waits for the group and
re-raises the first panic in request order.

`next` executes the original model call or exact validated tool call at most
once; a second call does not run and returns `ErrHook`. Pass the run context
or a context derived from it: the SDK rebinds the attempt reporter and the
operation key inside `next`, so the IDs inside `Model` and `Execute` always
match the hook's call. The SDK classifies the
outcome of `next` first, so a hook cannot reclassify an executor or model error:

| Hook behavior | Recorded outcome |
| --- | --- |
| Calls `next`; `next` returns an error; hook returns `nil` | The `next` error is restored and classified as without the hook. `ctx.Err()` is joined when cancellation coincided. |
| Calls `next`; `next` returns an error; hook returns another error | Classification uses the `next` error alone. The hook error is joined for diagnostics but cannot add `ErrDenied`, a `ToolError` or model failure sentinels the `next` error lacked. |
| Calls `next`; both succeed | Success. Tool output comes from the hook for `Receipt.Output` and `MaxToolOutputBytes`; a modified model `Step` still passes duplicate, budget and blank validation. |
| Calls `next`; `next` succeeds; hook returns an error | The effect may have happened. A tool call is `ToolUnconfirmed`, never denied, recoverable or confirmed. A model attempt is `ModelFailed` while preserving reported usage. When a tool hook's only error is the run context cancellation, the receipt stays confirmed (its output is the hook's, or the executor's when the hook returned none) and cancellation is still returned. |
| Tool hook returns before `next` | `ErrDenied` records `ToolDenied`; `Recoverable(...)` records `ReceiptError`; `nil` joins `ErrHook` with `ErrDenied`; any other error records `ToolUnconfirmed`. `Execute` never runs. |
| Model hook returns before `next` | No request was sent: the attempt is `ModelNotSent` with zero usage and no open attempt, and the hook error (or `ErrHook` if nil) is returned. A hosted session can resume without `ErrModelUnresolved`. |

`Host.Before` remains the only authority, pause and correction guard. A hook
`ErrPaused` is propagated as an error but is not a pause point. Hooks cannot
change `Host.Project`, `Host.Handoffs` or `Host.Stream`, and `OnEvent` remains
metadata-only. The root `agents` package stays standard-library only.

A host that wraps a durable ledger around `Execute` records the executor's
output before `AroundTool` returns, so a hook transformation is post-ledger:
hooks cannot redact before such a ledger write. Redact inside the executor or
at the ledger boundary.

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
| Success | `Text` is final. Each confirmed tool call has a receipt (`ReceiptOK`). |
| Executor returns `Recoverable(...)` | The call had no effect. Only the safe message enters a `ReceiptError` receipt so the model can adjust within its budget. Hard stops (`ErrDenied`, `ErrPaused`, cancellation) still take precedence even when wrapped. |
| Executor returns `ErrDenied` | The host guarantees that the refused call had no effect. |
| Executor returns another error | Reconcile `Unconfirmed` and any `AdditionalUnconfirmed` calls. |
| Model fails or the context is cancelled | Inspect prior receipts. A write acknowledged during cancellation stays confirmed. |

Set `Agent.MaxToolOutputBytes` to bound the UTF-8 byte length of a single tool
output (or recoverable error message) sent to the model. Full authoritative
outputs stay on `Receipt.Output` for reconciliation while `Receipt.ModelOutput`
and `Receipt.ModelView()` hold the bounded model-facing view. On resume, saved
receipts replay their stored `ModelView()` unchanged.

Call IDs guard against duplicates within one run. A fresh ID can still
propose the same operation. In a session, the executor can pass
`agents.OperationID(ctx)` to the destination for lookup or deduplication.
It returns an empty string in plain `Agent.Run` and `Agent.RunWith`.
Enforce business-level uniqueness at the destination across fresh runs.

## Hosted model decisions

With `Controls.Host`, a session saves a stable attempt ID before calling
the model. As in [Pi's durable generation loop](https://github.com/earendil-works/pi/blob/6549fef836a13f6e9e8a073761c809616e5dd19a/packages/durable/src/harness/generation.ts#L874-L918),
observing a response and committing it are separate operations. The decision
and its usage share one checkpoint before any tool runs. A lost response
can be reconciled with `ResolveModel`. A restored answer still goes through
the current commit guard. The [embedding guide](examples/host/README.md)
covers status, tool approval, media references and streaming.

A session without a Host preserves the earlier explicit retry policy.
A model request repeated after interruption may cost tokens. Automatic
history summarization belongs to the application and is outside the turn's
attempt count. The reader accepts cursor formats 1 through 4. Writes use
format 2 until a handoff policy upgrades the journal to format 3, or a
recoverable error or bounded receipt upgrades it to format 4. Once upgraded,
the journal stays at that version even after the pending turn completes so
older readers reject it with `ErrSessionData` instead of misreading visibility
boundaries or error receipts. Back up the file before upgrading if you need to
reopen it with an older reader.

A v1 cursor has no model attempt ID. If the last decision is ambiguous,
enabling a Host on resume returns `ErrModelUnresolved` with an empty
`OpenAttempt`. Check the provider record before explicitly retrying in
the original mode or discarding the pending turn. Start the next turn
with a Host to track each request from dispatch.

## Consult or hand off

A consultation is a tool call. Its result goes back to the calling model.
Use a [handoff](examples/handoff/main.go) when a different agent should finish
the run. Set `Host.Handoffs` and give the transfer tool a single reserved name.
The host and the executor have separate jobs.

1. `Plan` checks the request and selects a stable target and a self-contained
   prompt. Keep it free of side effects. Returning `ErrPaused` puts the decision
   on hold. The host can reject an unapproved destination with `ErrDenied`.
2. The SDK saves the plan with the tool intent. The original `Execute` callback
   checks current authority and performs the transfer operation. It can use
   `OperationID` in a session to look up the outcome at the destination.
   Return a nil error only after acceptance. Even `"rejected", nil` confirms
   the transfer. Return `ErrDenied` for a proven refusal with no effect,
   or another error if delivery is uncertain.
3. The receipt, transfer and removal of the remaining calls are saved together
   before observers see confirmation. If delivery is uncertain, verify the
   original call and use `Session.Resolve` with its exact receipt, or discard
   the turn after verifying no effect. Never reissue an uncertain operation.
4. `Resolve` binds the target's current model, executor and read concurrency.
   It runs again on resume before any outstanding action. If the target is
   unavailable, the session stays pending. Reattach the policy and resume
   when the target is available.

The receiver begins with the approved prompt. The source projection, native
continuation, prior conversation, earlier corrections and receipts stay out of
its model requests. Corrections and receipts after the transfer use local
indices. `Host.Before` sees the current `Action.Target`. The host owns all
callbacks and must keep private data out of the replacement prompt and model.

The run keeps its original budgets, IDs and full private audit. Even a skipped
call consumes its ID and budget. `Result.Transfers` records visibility offsets
and skipped IDs. The selected branch's future context and summaries start at
the last transfer. Checking out an earlier parent restores that branch's view.
Choose the agent for each new turn explicitly.

### Read the recipient's results

Each `Turn.Inputs` entry counts preceding receipts within `Turn.Receipts`.
`Result.Inputs` uses offsets into the full `Result.Receipts`, including the
transfer itself. This distinction also applies on cancellation and error.
Call `r.CurrentView()` to get an independent `AgentView` containing the
current agent's `Target`, `Prompt`, `Receipts`, and locally indexed `Inputs`
without mutating the full audit on `Result`.

In the [runnable example](example_test.go) a reviewer receives a follow-up
and its first tool is canceled. The full result has one transfer receipt while
`r.CurrentView()` has zero receipts and a local offset of zero. Run
`go test -run '^ExampleResult$' -v .` from the repository root.

## Protocol adapters

`providers.New` selects one protocol for the run. The official Go clients
handle requests and streamed events. Each adapter maps the provider's
native history back to the same `Step` and `Receipt` interface.

Set `Config.Effort` to carry one reasoning level to any protocol. The zero
value leaves the choice to the provider and sends no effort field. Responses
sends `reasoning.effort`, Chat Completions sends `reasoning_effort`, and
Messages sends `output_config.effort` (`low`, `medium`, `high`, `xhigh`,
`max`) or `thinking: {type: "disabled"}` for `none`. Levels are passed
through; unknown values fail `providers.New` with `ErrConfig` before any
request. See [RFC-0005](docs/rfcs/0005-reasoning-effort.md).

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

## Session tree and context

An `agents.Session` keeps a parent ID on each completed turn. `Checkout(id)`
moves the selected head. A new turn branches from that head and keeps the
previous branch intact. Head zero is the empty root. Concurrent mutations
return `ErrBusy`. A caller may inspect committed snapshots during a run.

As in [Pi's session manager](https://github.com/earendil-works/pi/blob/6549fef836a13f6e9e8a073761c809616e5dd19a/packages/coding-agent/src/core/session-manager.ts#L473-L513),
the latest summary on the selected path covers a prefix of that path.
Here each cut is between complete runs. A follow-up and the preceding
answer stay together. The next summarization receives the prior summary
and newly covered turns. Failed or canceled summaries leave the head
unchanged. Checking out a node before compaction restores the old view.

`SetWindow` limits UTF-8 bytes of prior conversation text. Reserve additional
space for tool declarations, the current turn, model instructions, protocol
overhead and output. Supply a summarizer that fits the remaining budget.
If the retained turns alone consume the window or the summary does not
fit, the call returns `ErrWindow`. Compact with fewer retained turns or
increase the window. No input is silently clipped.

## Durable execution

`sessionfile.Open` owns a local bbolt file until `Close`. Each transaction
updates the selected head and current checkpoint, optionally appending one
completed record. Earlier turns stay intact. An uncertain store commit
disables further writes on that handle. Close it and reopen from disk.
Choose a private directory per user, project and trusted model destination.
The file is unencrypted and includes prompts, tool arguments and outputs.
Credential configuration, callbacks and provider continuations stay in memory.

The [Pi durable harness](https://github.com/earendil-works/pi/blob/6549fef836a13f6e9e8a073761c809616e5dd19a/packages/durable/src/harness/tool.ts#L223-L305)
records intent before execution. Here the checkpoint covers an entire
concurrent group. On recovery, the following rules apply.

| Last durable state | Next action |
| --- | --- |
| Proposed batch, no intent | Run unstarted calls serially through the current executor and its permission checks. |
| In flight or unconfirmed | Return `ErrUnresolved` before any model or tool runs. |
| Confirmed receipts | Continue with the confirmed outputs in request order. |
| Answer saved | Finish the turn without another model call. |

Use `agents.OperationID(ctx)` in an executor to identify a write at its
destination. It is the pending run ID, a slash and the exact call ID.
Check `Pending().Unresolved()` there. Use `Resolve` with the verified
receipts in order before `Resume`. If all unknown calls had no effect,
pass those exact calls to `Discard` to close the turn. A new run gets a
new ID. Business-level idempotency remains the application's responsibility.

A restart retains consumed steps, admitted IDs and budget ceilings. Resume
can tighten those limits. Reattach the agent, current tool selection and
any required Host hooks. Missing required hooks or a different reserved
handoff name yield `ErrHostRequired`. The host remains responsible for the
actual policy in those callbacks. The first provider request rebuilds the
conversation using user and assistant roles plus labeled data for confirmed operations.
Native continuation resumes with the new response. Past branches and
opaque provider reasoning do not enter the restored request.
See the [process interruption tests](sessionfile/file_test.go) and
[recovery example](examples/recovery/main.go).

## Stateless replay

`Agent.RunWith` without a session keeps no state beyond values supplied
through `Model`, `Execute`, `Host` and `Controls`; fresh runs with the same
script match, and interleaved scripts do not leak into each other. Replaying
the same `Step` and execution results reproduces `Host.Before` actions,
receipt order, terminal outcome and error classification, including
request-ordered parallel reads. A replayed `Recoverable` error stays a
`ReceiptError` with the same `ModelView()` and never enters
`Result.Unconfirmed`. Attempt IDs keep the `<RunID>:model:<step>` form with a
stable `:model:<step>` suffix across re-entry. See [replay_test.go](replay_test.go).

## Tools and terminal sessions

Like [Pi's tool selection](https://github.com/earendil-works/pi/blob/6549fef836a13f6e9e8a073761c809616e5dd19a/packages/coding-agent/src/core/agent-session.ts#L1678-L1700),
a catalog separates registration from activation. Each `With` returns a
new catalog. Duplicate registration and unknown selections fail atomically.
Both the provider and the executor use the selected snapshot. Closures
still share any state the application captured.

The [terminal example](examples/code/) uses one session. Its optional
journal stores the selected branch across restarts. Automatic compaction
keeps two complete turns, with a 32 KiB history budget. Manual `/compact`
can summarize even a single oversized turn. A cleared view selects the
root and retains the original entries.

The tools read regular Go files up to 32 KiB inside an `os.Root`. They skip
hidden paths, symlinks, vendor and node_modules directories. Search checks
at most 256 Go files and returns at most 12 matching lines. The format
check pipes one file into the Go installation's `gofmt` on standard input.
The model cannot supply a command line. Only share a project with an
endpoint you trust.

## Editor sessions

[tdagent](cmd/tdagent/README.md) exposes the same turn loop on ACP stdio.
The read-only tools share the terminal source reader. Each session owns an
open directory root. History lives in memory unless the user chooses a
[private session directory](cmd/tdagent/README.md#reopen-a-conversation).

The editor needs completed dialogue and visible tool activity. It shares the
exclusive local file opener with `sessionfile` and uses a separate transcript
format. An empty session is durable before `session/new` returns. A successful
turn commits before `end_turn`. Losing the final acknowledgement can leave
a completed turn on disk. Use `session/load` to rebuild the transcript before
deciding whether to submit another prompt. Clients that have their own
transcript can use `session/resume` without replay. Neither operation reruns
tools or restores provider state.

A client may opt into [reviewed creation](cmd/tdagent/README.md#review-a-new-go-file).
The request ID and single-use grant belong to one proposal. A database intent
precedes publication. A hard link publishes the validated bytes only at an
unused path. The destination's file identity and digest must both match to
confirm an interrupted operation. The write receipt is independent of the
answer, so a canceled conversation cannot erase an acknowledged effect.

## How to verify

The [two-tool example](providers/loop_test.go) exercises three decisions
over each protocol, with streaming both on and off. It checks that each
request includes the previous calls and receipts once, in order.

- [Parallel reads](parallel_test.go) and [loopback HTTP benchmark](examples/parallel/main_test.go)
- [Run controls](control_test.go) and [batch protocol checks](providers/control_test.go)
- [Lifecycle hooks and authority precedence](hooks_test.go)
- [Execution loop](agent_test.go) and [file effects](approval_test.go)
- [Chat Completions](providers/model_test.go) and [native protocol round trips](providers/protocol_test.go)
- [Concurrent runs, cancellation and credential isolation](providers/guards_test.go)
- [Handoff visibility](handoff_test.go), [protocol views](providers/handoff_test.go) and [process recovery](sessionfile/handoff_test.go)
- [Recoverable tool errors, output bounds and cursor v4](toolerror_test.go) and [protocol encoding](providers/toolerror_test.go)
- [Editor permission decisions and write receipts](cmd/tdagent/create_test.go)
