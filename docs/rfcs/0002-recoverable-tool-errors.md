# RFC-0002 · Recoverable tool errors and output limits

- Status — Implemented
- Decision — Accepted and implemented (explicit `ReceiptStatus` + separated `ModelOutput`, default recoverable argument validation in `providers.Func`, cursor format 4)
- Tests — [toolerror_test.go](../../toolerror_test.go), [providers/toolerror_test.go](../../providers/toolerror_test.go)
- Scope — `agents`, `providers` and the workspace tools
- Related — [configuration lifetimes](0001-harness-architecture-and-config.md), [executor outcomes](../../DESIGN.md#authority-and-failure)
- Stateless replay — The same `ModelView()` replay guarantee covers host-ledger-driven stateless runs; see [stateless replay](../../DESIGN.md#stateless-replay).

## Problem

A read-only lookup might fail because the model guessed a file name or passed
invalid JSON arguments. The executor knows the call had no effect and can offer
a useful correction. Today `ErrDenied` stops the run and any other executor
error leaves the operation unconfirmed. Reporting a successful lookup with an
error string loses the distinction between data and failure.

A large successful read can also crowd out the next decision. Truncating
the only copy of a write receipt can make reconciliation impossible.

## Implemented contract

This contract is implemented on `main`. See [DESIGN.md](../../DESIGN.md) and
the exported Go comments for ongoing behavior; this proposal body is frozen as
a record of the design decision.

```go
// In package agents.

type ToolError struct {
    Message string // Safe to show to the model.
    Cause   error  // For the caller, never serialized.
}

func (e *ToolError) Error() string { return e.Message }
func (e *ToolError) Unwrap() error { return e.Cause }

func Recoverable(message string, cause error) error {
    return &ToolError{Message: message, Cause: cause}
}

type ReceiptStatus string

const (
    ReceiptOK    ReceiptStatus = ""      // Zero value: confirmed success.
    ReceiptError ReceiptStatus = "error" // Model-correctable tool error.
)

type Receipt struct {
    Call        Call
    Output      string        // Full authoritative output, or safe error message on ReceiptError.
    Status      ReceiptStatus `json:",omitempty"`
    ModelOutput string        `json:",omitempty"` // Set only when the model saw a bounded view.
}

// ModelView returns ModelOutput when bounded, otherwise Output.
func (r Receipt) ModelView() string
```

An executor returns `Recoverable("Choose a file from the listing", err)` only
when the call had no external effect and the message is safe to disclose. This
keeps classification next to the operation. The model may choose a new call
within the remaining budget; the SDK never automatically retries it.

| Addition | Meaning |
| --- | --- |
| `Agent.MaxToolOutputBytes int` | Maximum UTF-8 byte length projected to the model for one tool result. Zero leaves it unchanged. |
| `Receipt.Status` | Explicit outcome enum (`ReceiptOK` zero value or `ReceiptError`), avoiding contradictory boolean flags. |
| `Receipt.ModelOutput` | Exact bounded representation sent to the model when `Output` exceeds `MaxToolOutputBytes`; empty when unbounded. |
| `Receipt.ModelView()` | Returns `ModelOutput` if non-empty, otherwise `Output`. |
| `ToolErrored` (`EventKind`) | Metadata-only event emitted when an executor returns a recoverable tool error, distinct from `ToolConfirmed` and `ToolDenied`. |

### Truncation and provider encoding

- Bound outputs at a valid UTF-8 rune boundary and include the truncation marker
  inside `MaxToolOutputBytes`. When `MaxToolOutputBytes` is smaller than the
  marker itself, clamp cleanly within the byte budget without splitting a UTF-8
  rune or exceeding the limit.
- Apply the same byte bound to a recoverable error's safe message when it
  exceeds `MaxToolOutputBytes`. `Output` keeps the full safe message and
  `ModelOutput` holds the bounded view; `Cause` never enters either field.
- Keep `Output` intact for host reconciliation even when `ModelOutput` is set.
- Keep native tool result pairs intact across protocols. Providers send
  `receipt.ModelView()` as the tool output: Anthropic Messages sets
  `is_error: true` when `Status == ReceiptError`, and Chat Completions and
  Responses wrap error receipts with an explicit error prefix.
- In `providers.Func`, JSON parsing, schema validation and unknown-member
  failures return `agents.Recoverable` by default before invoking the handler.
  Unknown tool names in `providers.Bind` and canceled contexts remain
  `agents.ErrDenied`.

### Handoffs and parallel reads

- A recoverable error from a handoff tool never transfers control: the SDK
  clears the pending transfer intent, records the `ReceiptError` receipt on the
  sender, emits `ToolErrored`, and skips remaining calls in the batch
  (`ToolSkipped`) so the sender's model sees the failure immediately.
- In a parallel independent read group, results stay in request order. A
  recoverable error on one read records a `ReceiptError` receipt, preserves
  successful sibling receipts, emits per-call events (`ToolConfirmed` /
  `ToolErrored`) in order, and allows the run to continue unless a sibling
  returned a hard stop (`ErrDenied`, `ErrPaused`, cancellation or an
  unconfirmed error).

## Compatibility and authority

- A refusal, a pause, cancellation or an uncertain effect must never become
  permission to try again. Hard stops take precedence even when wrapped inside
  `ToolError` (including `Recoverable(..., ErrDenied)`, `ErrPaused`, or a
  canceled context).
- Charge the original step, call and call ID. Keep `ToolError.Cause` out of
  `Output`, `ModelOutput`, journals, events, model requests and reports.
- **Journal cursor format 4**: persist cursor `Version: 4` (sticky upgrade,
  matching the v3 handoff pattern) whenever a session writes a receipt with
  `Status != ReceiptOK` or `ModelOutput != ""`. Older v1–v3 readers reject
  format 4 with `ErrSessionData` instead of treating an error receipt as a
  confirmed success. Readers continue accepting formats 1 through 4 and all
  older fixtures in [testdata](../../testdata/).
- On resume, previously persisted receipts replay their recorded `ModelOutput`
  (or `Output`) unchanged; a changed `MaxToolOutputBytes` applies only to tool
  calls executed after resume.

## Verification

- Scripted-model tests covering: recoverable lookup correction, budget
  exhaustion, denied write remaining hard-stopped, default recoverable argument
  validation in `providers.Func` (while unknown tool name and canceled context
  stay `ErrDenied`), mixed parallel reads, failed handoff skipping trailing
  calls without transferring control, and `ToolErrored` event ordering.
- Reverse-verified precedence tests for `Recoverable` wrapping `ErrDenied`,
  `ErrPaused` and `context.Canceled` (confirming removing precedence fails the
  test).
- Multibyte UTF-8 truncation tests, budgets smaller than the marker, oversized
  recoverable error messages, and full write `Output` preservation alongside
  bounded `ModelOutput`.
- Loopback HTTP fixture tests across Chat Completions, Responses and Messages
  with streaming on and off.
- Journal persistence and reopen tests confirming cursor format 4 upgrade,
  v1–v3 backward compatibility, identical `ModelView()` on resume under a
  changed `MaxToolOutputBytes`, and single external effect on write recovery.
