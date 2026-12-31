# RFC-0002 · Recoverable tool errors and output limits

- Status — Draft
- Scope — `agents`, `providers` and the workspace tools
- Related — [configuration lifetimes](0001-harness-architecture-and-config.md), [executor outcomes](../../DESIGN.md#authority-and-failure)

## Problem

A read-only lookup might fail because the model guessed a file name. The
executor knows the read had no effect and can offer a useful correction.
Today `ErrDenied` stops the run and any other executor error leaves the
operation unconfirmed. Reporting a successful lookup with an error string
loses the distinction between data and failure.

A large successful read can also crowd out the next decision. Truncating
the only copy of a write receipt can make reconciliation impossible.

## Proposed contract

These are proposed additions. The current [Go API](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go)
retains the execution rules above.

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
```

An executor could return `Recoverable("Choose a file from the listing", err)`
for an authorized read that found no file. Only the executor knows whether
the call had no effect and the message is safe to disclose. This keeps
classification next to the operation. The model may choose a new call
within the remaining budget. The SDK would never automatically retry it.

| Proposed addition | Meaning |
| --- | --- |
| `Agent.MaxToolOutputBytes int` | Maximum size of one result projected to the model. Zero leaves it unchanged. |
| `Receipt.IsError bool` | A model-correctable failure. Only the safe message enters the receipt. |
| `Receipt.Truncated bool` | The model received a shortened representation of the output. |

Apply the limit at a UTF-8 boundary and include the marker in the byte
budget. Preserve the original successful output for reconciliation. Keep
native tool result pairs intact. Use `is_error` for Messages and an explicit
error label for Chat Completions and Responses.

## Compatibility and authority

- A refusal, a pause, cancellation or an uncertain effect must never become
  permission to try again. Preserve hard stops even for wrapped errors
  (including `Recoverable(..., ErrDenied)`, `ErrPaused`, or a canceled context).
  A failed handoff must never transfer control.
- Charge the original step, call and ID. Preserve ordering in a group of
  independent reads. Keep the underlying cause out of journals, events,
  model requests and reports.
- Keep full write outputs available for reconciliation even when the model
  receives a truncated view, and define deterministic behavior when a
  recoverable error message itself exceeds `MaxToolOutputBytes`.
- Preserve the distinction between failure and success after reopening without
  breaking older cursor fixtures in [testdata](../../testdata/). Omitting zero
  values alone cannot prevent an older reader from treating an error as a
  success. Review the cursor version and unkeyed Go literals before accepting
  new fields.

## Verification

Use a scripted model to correct an authorized lookup, exhaust the call
budget and encounter a denied write. Check mixed parallel reads, failed
transfers, a canceled call and wrapped hard-stop errors (`Recoverable` wrapping
`ErrDenied`, `ErrPaused` or `context.Canceled`, ensuring removing precedence
causes the test to fail). Exercise multibyte text and output limits smaller
than the marker. Inspect local HTTP requests for all three protocols with
streaming on and off. Reopen a journal and confirm the same bounded view, the
original write receipt and a single external effect.

## Open questions

- Should `Receipt` separate the model-facing bounded view from the full output
  used for reconciliation, and should outcome state (`ok` / `error` /
  `truncated`) use an explicit enum or separate fields so invalid boolean
  combinations are impossible?
- Should typed argument validation become recoverable by default or require
  explicit opt-in? How should providers represent very small byte budgets?
- Should a recoverable handoff error skip the rest of its batch? How should
  a partially processed group appear to existing event consumers?
- What format prevents accidental downgrade, and how should a resumed run
  handle a changed output limit?
