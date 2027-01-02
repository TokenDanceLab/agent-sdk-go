# RFC-0003 · Lifecycle hooks and middleware

- Status — Implemented
- Scope — `agents` and callers embedding `Controls` or `Host`
- Related — [configuration lifetimes](0001-harness-architecture-and-config.md), [recoverable tool errors](0002-recoverable-tool-errors.md), [running controls](../../DESIGN.md)
- Decision — Implemented (Shape B, runtime-only `Controls.Hooks`); refinements from the proposal are recorded in the body
- Implementation — [PR #10](https://github.com/TokenDanceLab/agent-sdk-go/pull/10); tests in [hooks_test.go](../../hooks_test.go); runnable example in [example_test.go](../../example_test.go)

## Problem

A CLI runtime traces each model attempt with its stable attempt ID and closes
one span around a tool call. A multi-tenant service meters tokens per run,
redacts secrets from tool output before it reaches the journal, and rejects a
call dynamically before it runs. Today each host either wraps its `Model` and
`Execute` callbacks itself or adds another field to `Agent` or `Controls`.

A callback wrapper can start and stop timers, but it sits below the loop's
state machine. It cannot observe an attempt's reconciliation, a denied call,
a skipped call, a recoverable receipt, a parallel group boundary, a handoff or
the terminal result. Wrappers also run differently on resume and on a handoff
target unless every caller rebuilds them. Adding one callback per feature
would scatter independent fields across `Agent`, `Host` and `Controls`.

The existing callbacks own different concerns. `Host.Before` is an authority
and correction guard: its return value can pause, deny or replace work, and
its presence is saved in the session policy. `Controls.OnEvent` is a
metadata-only observer that receives no prompts, arguments, results or
continuations. Neither is a place for payload interception or around-call
instrumentation.

## Design it twice

### Shape A: wrapper middleware functions

Wrap the model and executor function values. A host can already write these
wrappers without SDK support; an explicit API would only name the pattern.

```go
type ModelMiddleware func(next Model) Model
type ToolMiddleware func(next func(context.Context, Call) (string, error)) func(context.Context, Call) (string, error)

func (a Agent) WithModel(mw ...ModelMiddleware) Agent
func (a Agent) WithExecute(mw ...ToolMiddleware) Agent
```

Useful properties: no loop changes, idiomatic Go and easy to test in isolation.

| Criterion | Assessment |
| --- | --- |
| Depth | Shallow. The wrapper sees only the callback boundary, not attempts, receipts, skips, handoffs or the final result. |
| Locality | Split across construction sites. Per-run hooks, handoff targets and resumed sessions must each reapply the same chain. |
| Seam | Below the loop. Authority is already checked above the wrapper, but the wrapper can accidentally swallow `ErrDenied` or a cancellation and turn it into a confirmed result. |

Wrappers also cannot observe a tool call that never reached `Execute`, such as
a denied call, a skipped sibling or a failed handoff plan. Recovering that
context would require reading `Result` afterwards and correlating IDs by hand.

### Shape B: one explicit runtime `Hooks` struct

Attach ordered lifecycle callbacks to one run through a single field on
`Controls`. The loop calls them at defined points. The host still owns
authority through `Host.Before`; hooks add middleware without creating a
second authority path.

| Criterion | Assessment |
| --- | --- |
| Depth | High. One small shape exposes model attempts, tool execution, metadata IDs and the terminal result without opening the loop's state machine. |
| Locality | One per-run attachment point. Handoffs and resumes reuse it; omitting or changing it does not alter journal requirements. |
| Seam | Between the authority guards and the configured callbacks. Hooks see only work that passed `Host.Before` and projection, and the SDK controls how their return values are classified. |

Shape B is smaller to document, safer around authority and visible to the loop.
The remaining question is why the field belongs on `Controls` and not on
`Host`: a non-nil `Host` opts a session into persisted policy bits and strict
model reconciliation. Tracing alone must not require a host on resume or
change `ErrHostRequired` behavior.

## Proposed contract

```go
// In package agents.

// Hooks attaches runtime-only cross-cutting callbacks to one run.
// It is never persisted and is not part of Host policy.
type Hooks struct {
	// AroundModel wraps one model attempt after projection and the
	// BeforeModel guard. call.Turn is a snapshot without Continuation.
	// next must be called at most once with the run context or a context
	// derived from it; the SDK rebinds the attempt reporter inside next.
	AroundModel func(ctx context.Context, call ModelCall, next func(context.Context) (Step, error)) (Step, error)

	// AroundTool wraps one authorized tool execution after the BeforeTools
	// guard, corrections and any handoff planning. next executes the exact
	// validated call at most once with the run context or a context derived
	// from it; the SDK rebinds the operation key inside next.
	AroundTool func(ctx context.Context, call ToolCall, next func(context.Context) (string, error)) (string, error)

	// OnRunFinish runs once on every normal return of RunWith, Run or Resume,
	// including error and cancellation returns, after the final result and any
	// turn commit or Committed stream have finished, and before RunFinished is
	// emitted. It cannot change result or err. RunID is empty when validation
	// failed before a turn was created or loaded.
	OnRunFinish func(ctx context.Context, summary RunSummary)
}

// ModelCall identifies one model attempt.
type ModelCall struct {
	RunID, AttemptID string
	Step             int
	Turn             Turn // snapshot; Continuation is always nil
}

// ToolCall identifies one call about to enter Execute.
type ToolCall struct {
	RunID       string
	OperationID string // same value as OperationID(ctx); empty without a session
	Step        int
	Call        Call
}

// RunSummary is the terminal snapshot passed to OnRunFinish.
type RunSummary struct {
	RunID  string
	Result Result
	Err    error
}

// ErrHook reports a hook that violated its contract, such as returning
// without calling next or calling next more than once.
var ErrHook = errors.New("agents: invalid hook result")

type Controls struct {
	// ... existing fields unchanged ...
	Hooks *Hooks
}
```

The model and tool hooks receive the existing `Turn` and `Call` shapes rather
than new payload structs. `ModelCall.Turn` uses the existing snapshot that
omits `Continuation`. A hook that needs to redact traces or logs owns that
redaction; the SDK still passes the real `Turn` to the model and never logs
hook inputs.

### Ordering and scope

| Point | Order |
| --- | --- |
| Model attempt | `Host.Project` → `Host.Before` (`BeforeModel`) → `ModelStarted` → attempt save → `AroundModel` → `Model` → decision validation and save → `Host.Stream` (`Accepted`) |
| Tool group | `ToolRequested` per call → `Host.Before` (`BeforeTools`) → correction and context checks → handoff `Plan` → intent and in-flight save → `AroundTool` → `Execute` → outcomes saved → `ToolConfirmed` / `ToolErrored` / `ToolDenied` / `ToolUnconfirmed` per call in request order → `ToolSkipped` |
| Run return | loop or turn commit → `Host.Stream` (`Committed`) → `OnRunFinish` → `RunFinished` event |

- A call stopped by `Host.Before`, `Execute == nil`, a failed handoff `Plan`,
  a prior correction, `ErrStepLimit`, `ErrCallLimit`, or a skip never calls a
  hook. A queued follow-up does not call `OnRunFinish` until the whole
  `RunWith` or `Resume` call returns.
- The model hook runs with the attempt reporter in `ctx`. `AttemptID(ctx)`,
  `ReportModel(ctx, ...)` and `EmitText(ctx, ...)` behave as they do inside
  `Model`. The tool hook runs with the operation key in `ctx`, so
  `OperationID(ctx)` returns the same value in `AroundTool` and `Execute`.
  The SDK rebinds the attempt reporter and the operation key inside `next`, so
  the IDs inside `Model` and `Execute` match the hook's call even when the hook
  passes a context that does not derive from the run context.
- During independent parallel reads `AroundTool` runs concurrently on executor
  goroutines. Receipts, events and `Result` stay in request order. Hooks
  shared by concurrent runs or parallel reads must be concurrency-safe and
  return promptly.
- `Host.Stream(Committed)` runs before `OnRunFinish`. `OnRunFinish` observes
  `ErrAfterCommit`, and `RunFinished` keeps its invariant as the last event.
- `OnRunFinish` is not called when a callback or hook panics. A panic
  propagates unchanged: an `AroundModel` panic leaves a hosted attempt
  ambiguous, and an `AroundTool` panic leaves the in-flight calls uncertain.
  For a parallel group the loop waits for all goroutines and re-raises the
  first panic in request order, matching an executor panic today.

### How hook results are classified

The SDK records the outcome of `next` first. A hook can add a span, transform
successful output or refuse a call before it runs; it cannot reclassify an
executor or model outcome.

| Situation | Recorded behavior |
| --- | --- |
| Hook calls `next`; `next` returns `ErrDenied`, `ErrPaused`, a cancellation, `Recoverable(...)` or another error; hook returns `nil` | The `next` error is restored and classified exactly as without the hook. `ctx.Err()` is joined when cancellation coincided with the error. |
| Hook calls `next`; `next` returns an error; hook returns another error | The call is classified from the `next` error alone. The hook error is joined for diagnostics but cannot add `ErrDenied`, `Recoverable` or a model classification sentinel (`ErrNotSent`, `ErrModelFailed`) that the `next` error lacked. |
| Hook calls `next`; `next` returns success; hook returns success | Success. A hook may return a redacted tool output or a modified `Step`; validation still runs on the returned step before a decision is accepted. |
| Hook calls `next`; `next` returns success; hook returns an error | The effect may have happened. A tool call is recorded as unconfirmed, never denied, recoverable or confirmed. A model attempt is marked `ModelFailed`; any reported usage stays in the attempt report. If the only hook error is the run context's cancellation, a confirmed write stays confirmed and the run returns cancellation as it does today; the receipt keeps the hook's output, or the executor's output when the hook returned none. |
| Tool hook returns before calling `next` with `ErrDenied` | `ToolDenied` with no external effect. `Execute` is not called. |
| Tool hook returns before calling `next` with `Recoverable(...)` | `ReceiptError` with no external effect, as if the executor returned it. |
| Tool hook returns before calling `next` with a nil error | Contract violation: `ErrHook` joined with `ErrDenied`. A hook cannot fabricate a confirmed receipt. |
| Tool hook returns before calling `next` with any other error | Recorded as an execution error with unknown effect, matching an executor returning that error. Use `Host.Before` for a resumable pause or correction; a hook `ErrPaused` is not a pause point. |
| Model hook returns before calling `next` | No request was sent: the attempt is saved as `ModelNotSent` with zero usage and no open attempt, and the hook error is returned. A nil error is replaced with `ErrHook`. |
| Hook calls `next` more than once | The second call does not execute and returns `ErrHook`. The first outcome is classified as above. |

Model `Turn` validation happens after `AroundModel` returns, so a hook cannot
bypass `ErrInvalidStep`, duplicate call checks or budget checks by editing a
`Step`. For a tool call, `next` is bound to the exact `Call` that passed
`Host.Before`; the hook cannot change its name, arguments or `OperationID`.

### Invariants

- Hooks are runtime-only. They are not serialized into entries or cursors, do
  not change cursor version, and are not part of `Host.policy`. A resumed
  session may attach different hooks or none.
- A hook must never silently swallow `ErrDenied`, `ErrPaused`,
  `context.Canceled`, `context.DeadlineExceeded` or an error that leaves an
  effect uncertain. Removing the restoration and classification rules above
  must fail the precedence tests.
- Hook-returned output is the authoritative output for the receipt and for
  `MaxToolOutputBytes`; the SDK does not retain a second unredacted copy for
  the hook's transformation. The one exception is a tool hook whose only error
  is the run cancellation and whose output is empty: the confirmed receipt then
  keeps the executor's output.
- The root `agents` package stays standard-library only. The types above add
  no dependency.

## Compatibility and authority

- Adding `Hooks *Hooks` to `Controls` is additive. Existing callers compile
  unchanged; a nil field costs nothing and leaves behavior byte-for-byte
  identical.
- Hooks are not authority guards and add no resumable pause or correction
  point. `ErrPaused` from a hook is propagated as an error but must not be used
  as a substitute for `Host.Before`.
- `Host.Before` remains the only authority, pause and correction guard. Hooks
  run after its checks and cannot accept a correction, resume a pending turn,
  alter dispatch budgets or approve a call. `Host.Project`, `Handoffs` and
  `Stream` are unchanged.
- `OnEvent` remains metadata-only. Hooks do not replace events, and every
  normal return still ends with one `RunFinished` event after `OnRunFinish`
  (a session lock failure still suppresses `RunFinished`, as before).
- `OperationID(ctx)` and `AttemptID(ctx)` keep their existing meanings in
  `Execute` and `Model`; they also work inside `AroundTool` and `AroundModel`.
- `testdata/` cursor fixtures 1 through 4 are untouched. Hook errors can
  create the existing unconfirmed or not-sent states, which already have
  defined recovery rules. No journal field, cursor version or recovery command
  is added.
- A hook that fails after a confirmed write leaves that call unconfirmed.
  Recovery uses the existing `Pending().Unresolved()` and `Resolve` / `Discard`
  paths; attaching hooks differently on resume never widens or narrows the
  pending turn's budget.

## Verification

All cases run offline with scripted models, executors and event recorders.

- Ordering: record `Project`, `Before`, `ModelStarted`, hook and model calls,
  `Accepted`, `ToolRequested`, `BeforeTools`, hook and executor calls, outcome
  events, `Committed`, `OnRunFinish` and `RunFinished`; assert the table order.
  Include a denied guard, a correction at `BeforeTools`, a skipped sibling and
  a handoff plan failure and assert the hook count for those calls is zero.
- Parallel reads: run a group of at least two eligible reads with a slow first
  hook; assert hooks overlap, receipts and events stay in request order, and
  `Result` matches a run without hooks.
- Panic propagation: panic inside `AroundModel` and inside `AroundTool`, both
  serial and in a parallel group. Assert the same panic value reaches the
  caller, siblings finish before a parallel group re-raises, `OnRunFinish` is
  not called, and a session reports an ambiguous attempt or unconfirmed call
  according to the existing recovery rules.
- Cancellation: cancel `ctx` while `next` is running and have the hook return
  `nil`; assert the run returns cancellation and no error was swallowed. Cancel
  during a tool whose executor already returned success; assert the receipt
  stays confirmed and the run still returns cancellation.
- Reverse-verified authority precedence: for each row below, a variant without
  the invariant must fail the test.
  - `Host.Before` returns `ErrDenied` or `ErrPaused`: hooks are never called.
  - Executor returns `ErrDenied`, hook returns `("forged", nil)`: no receipt,
    `Result.Unconfirmed` is nil, the execution count is zero and `errors.Is`
    matches `ErrDenied`.
  - Executor returns `Recoverable("fix", cause)`, hook returns `nil`: the
    receipt stays `ReceiptError` and no unconfirmed call appears.
  - Executor returns a plain error, hook returns `nil` or `ErrDenied`: the call
    stays in `Result.Unconfirmed` and the error is not classified as a denial.
  - Tool hook returns before `next`: `ErrDenied` denies with zero executions;
    `nil` yields `ErrHook` and denial with zero executions.
  - Tool hook returns an error after `next` succeeded: the call is unconfirmed,
    not confirmed and not denied.
  - Model returns an error, hook returns `nil`: the original error and its
    classification are preserved. Model hook returns before `next`: the
    attempt is `ModelNotSent`, usage is zero, `OpenAttempt` is empty, and a
    hosted session can resume without `ErrModelUnresolved`.
- Resume and compatibility: run with hooks, reopen a v4 journal without hooks
  and resume; assert no `ErrHostRequired`, no cursor change, and that
  `testdata/` fixtures 1 through 4 still load. Verify `go list -deps .` adds no
  module outside the standard library.

## Alternatives and open questions

- A host that wraps a durable ledger boundary (`BeginStep` → permit →
  `EndStep`) around `Execute` records the executor's output before
  `AroundTool` returns. For such a host a hook transformation is post-ledger,
  so `Hooks` cannot provide redaction before the ledger write; redact inside
  the executor or at the ledger boundary.
- Shape A could stay as an undocumented wrapper pattern for callers that
  need only timers. It does not cover the loop lifecycle, so this RFC does not
  export a wrapper helper.
- More specific hook interfaces (`Tracer`, `Meter`, `Redactor`) would make each
  concern type-safe but multiply the attachment surface and ordering rules.
  One `Hooks` struct keeps order in one place and leaves policy to the host.
- Hook-level trace attributes and provider request IDs belong to telemetry.
  `RunSummary.Result.Attempts` already exposes `Attempt.Report` for metering;
  this RFC adds no exporter, sampler or attribute schema.
- Hooks may transform successful output in place. If a host must retain the
  original tool output for reconciliation while redacting the model view, it
  should keep that copy outside the receipt or use `Receipt.Output` versus
  `ModelOutput` policy rather than expecting hooks to supply both.
- Hooks cannot schedule durable work or pause a run. Durable waiting stays
  with `Host.Before` and `ErrPaused`.
