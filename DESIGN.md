# Running one turn

## What a caller needs

A Go application may already have a model client, a way to ask for approval,
and rules for writing files. It should be able to run a tool-using turn
without moving those decisions into another process or giving a model
access to its credentials.

The design starts with a question an application must answer after a failure.
**Which calls finished, and which one still needs investigation?**

## One module, two callbacks

`Agent.Run` owns step ordering, the model budget, duplicate detection, and
the result returned on every exit. The two callbacks are the places where
applications vary.

| Caller supplies | Caller decides | Run guarantees |
| --- | --- | --- |
| `Model(ctx, Turn)` | Model selection, prompt formatting, tool descriptions, provider credentials | A fresh snapshot of the prompt and confirmed receipts for each decision |
| `Execute(ctx, Call)` | Allowed tools, input validation, permission, isolation, the actual effect | At most one dispatch per exact call ID within this run |

A model adapter can retain provider-specific conversation state for one run.
A host that needs shared model state must isolate it across runs. The SDK
never writes conversation data to disk. A host can share an Agent across
goroutines when its callbacks are safe to share.

The executor receives untrusted strings. Validate size, shape, target and
current authority in the executor. Bind approval to the exact operation.
Check cancellation and revocation again before a write, especially after
waiting for a human. Keep credentials out of call arguments and receipts.

## Decision sequence

1. Check the context and ask the model for one step. An error discards the
   step, including any proposed call.
2. Check cancellation again. Accept a nonblank answer, or require a single
   call with a nonblank ID and name and no answer text.
3. Reject a repeated ID even if its arguments changed. Reject a call on the
   final allowed step because the model could never see its result.
4. Ask the executor to act. A successful return appends a receipt before
   the next cancellation check. A failed return ends the run.

Calls run sequentially. Each snapshot copies the receipt list, so a model
cannot rewrite the host's record through the slice. Copying costs grow with
the number of receipts. Keep tool outputs small and return only data that
the next model step may see.

## Reading a result

| Observation | Meaning | Host action |
| --- | --- | --- |
| `err == nil` | The model supplied final text | Read `Text` and the confirmed receipts |
| Error with `Unconfirmed != nil` | The executor returned an error without confirming that it refused the operation | Check the original operation before any retry |
| Other error | No outstanding call is reported by this run | Inspect the error and earlier receipts before deciding what to do |

An executor may wrap `ErrDenied` only if it can guarantee that the requested
action had no effect. A timeout after dispatch cannot provide that guarantee.
A model error ends the run without authorizing any accompanying call.
Callbacks must cooperate with cancellation. A confirmed write remains
confirmed if cancellation arrives during the write.

IDs are scoped to one invocation of `Run`. A new ID can request the same
effect again. A new run starts with an empty history. For externally visible
writes, the host should bind the operation to its own durable identifier and
use the destination's lookup or idempotency support. The in-memory result
alone cannot establish what happened across a crash.

## Chat Completions adapter

`chatcompletions.New` takes a configuration and an optional key. It returns
a model function without making a network request. The caller chooses a
trusted base URL, including its version prefix. The adapter appends
`/chat/completions`, sends a bearer token only when a key is supplied,
permits plain HTTP only on loopback, and refuses redirects. A request has
a 90-second limit. Use a context deadline to bound the entire run.

Each decision sends the system instructions, original prompt and tool
definitions along with earlier requests and confirmed results. Limit and
redact those values in the host before sending them. The adapter supports
one choice with text or one function call per decision. It requests serial
tool use and rejects multiple calls, mixed text and calls, undeclared tools,
incomplete frames and arguments that do not form a JSON object. The
executor still owns schema validation and approval.

Setting `OnText` enables streaming. Fragments are provisional. The adapter
waits for a supported finish reason and a `[DONE]` event before returning
a step. The callback runs synchronously and can stop the request by returning
an error. The adapter reads up to 4 MiB of response data per decision.
Provider errors expose an HTTP status or a fixed error. Errors returned by
application callbacks can contain sensitive data.

The [adapter tests](chatcompletions/model_test.go) use loopback HTTP
servers and exercise both response modes, cancellation, malformed tool
arguments, redirect refusal and error redaction.

## Check the contract

The [turn tests](agent_test.go) use the same exported interface as an
application. The [write tests](approval_test.go) exercise an actual file and
check both the result and the file after approval, refusal, cancellation, or
a lost acknowledgement.
