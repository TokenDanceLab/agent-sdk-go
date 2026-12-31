# Embed the loop in an application

Use this guide when embedding `agents.Session` in a host service with approval
guards, streaming previews, projected attachments and model-attempt recovery.

A reservation needs approval. After the write, the model service finishes
the answer but the client loses its connection. The application uses the
request ID to recover the original answer without paying for another call.

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/host@latest
```

The [example](main.go) uses an in-memory store and a simulated service.
It executes two model callbacks, one tool call and one final commit.
The [process tests](../../sessionfile/host_test.go) also terminate a real
process on either side of the local acknowledgement.

For multi-agent runs, see [handoff and receipt boundaries](../../DESIGN.md#consult-or-hand-off).
The [Go reference](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go#Host)
lists callback signatures.

## Where the application has control

Supply `agents.Controls{Host: &agents.Host{...}}` to `Session.RunWith`
and reattach the policy to `Session.Resume`. Pass an empty Host to opt into
strict model recovery without callbacks. Use a durable SessionStore for
process recovery. Plain `Agent.RunWith` has no journal to reopen.

| Callback | Application responsibility |
| --- | --- |
| `Host.Project` | Select the messages and attachments allowed for this step. |
| `Host.Before` at `BeforeModel` | Inspect the projected turn and the stable attempt ID. |
| `Host.Before` at `BeforeTools` | Check the proposed group of calls against current permissions. |
| `Host.Before` at `BeforeCommit` | Recheck ownership before accepting an answer, including a restored answer. |
| `Host.Stream` | Display a preview, observe an accepted decision or deliver a committed answer. |

Return `agents.ErrPaused` from a guard to wait for the user. Pausing before
a model dispatch consumes no attempt. The guard runs again on resume.
Return a correction with a stable ID to change the request. Reusing an ID
with different text is an error. A new correction at a tool or commit
guard supersedes the pending action. The SDK checks a revised model
projection again and yields if the host keeps changing it.

Checks in the SDK cannot guarantee that an external lease remains valid
through an HTTP send or database write. Use the application's transport to
reserve capacity, check current authorization at the point of dispatch
and settle the actual outcome. In a multi-writer service, enforce lease
ownership inside the transaction implementing `SessionStore.Commit`.
A failed store commit requires closing and reopening the handle.

## Model attempts and reconciliation

A custom `agents.Model` can use `agents.AttemptID(ctx)` to index a remote
receipt. It is stable for this attempt across recovery. The service's own
identifier lives in `Attempt.Report.RequestID`. Keep an independent ledger
when the service cannot look up an idempotency key.

- Call `agents.ReportModel(ctx, report)` with cumulative snapshots. The latest
  non-nil usage replaces the previous count. Preserve errors from this call.
- Return `agents.ErrNotSent` only if no request was sent. Such an attempt has
  known zero usage. Use `agents.ErrModelFailed` for a verified terminal failure.
  A response can fail and still cost tokens.
- Other errors or a crash during dispatch can leave `Pending().OpenAttempt`
  unresolved. Check the remote ledger. A lookup failure leaves the outcome
  unknown. The SDK blocks resumption and discard while it is unknown.
- Submit the verified outcome using `Session.ResolveModel`, then call
  `Resume`. For `ModelConfirmed`, supply the original step and optional report.
  For `ModelNotSent` or `ModelFailed`, supply no step. A later model dispatch
  gets a new attempt ID within the original budget. A request ID, finish
  reason, streamed preview, nonzero counts or partial usage rule out
  `ModelNotSent`. A conflicting resolution leaves the original record open.

Each `Result.Attempts` entry records the step, delivery status, last stage,
cancellation and report. Nil usage means unknown. A partial snapshot may be
incomplete. Input includes cache reads and cache writes. Output includes
reasoning. Adding those subsets again would overcount. The Messages
adapter adds separately reported cache counts to input. Pricing and
settlement belong to the application.

## Streaming

For a custom model, send provisional text through `agents.EmitText` and
return immediately on error. For built-in adapters, setting `Config.OnText`
enables streaming. It runs before the host receives a delta. Choose one
of these callbacks to display text. On cancellation, report any available
final counters while still inside the model callback.

`Delta` is provisional. `Accepted` means the SDK has recorded the model
decision. `Committed` comes after the completed turn is stored. The first
two events are never replayed during recovery. An error on `Committed`
returns `ErrAfterCommit`. Recover delivery from the saved entry rather than
rerunning the model. `Controls.OnEvent` remains a metadata-only observer.

## Projected messages

`Host.Project` returns ordered `agents.Message` values. Each has a role,
optional ID and source, and typed content blocks. Projected context precedes
the conversation and prompt. It is ephemeral. Rebuild it on resume. If it
changes during a run, the adapters rebuild context with prior receipts
instead of retaining a stale native continuation.

| Reference | Chat Completions | Responses | Messages |
| --- | --- | --- | --- |
| HTTPS image | Yes | Yes | Yes |
| Image file ID | No | Yes | Yes |
| HTTPS document | No | Supported document types | PDF |
| Document file ID | PDF | Supported document types | PDF and plain text |

Use complete assistant call and tool result pairs. Map unsupported file
types explicitly before dispatch. Host IDs, source labels and attachment
names stay local. Only provide references the destination may access.
The provider may download a supplied URL. The SDK never opens it.
Credentials, private reasoning, native continuations and raw deltas do not
belong in model reports or ordinary application logs.
