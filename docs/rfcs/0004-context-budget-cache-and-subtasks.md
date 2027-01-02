# RFC-0004 · Context budget, cache prefixes and isolated subtasks

- Status — Draft
- Scope — `agents`, `providers`, `sessionfile` and callers embedding a `Session`
- Related — [configuration lifetimes](0001-harness-architecture-and-config.md), [recoverable tool errors](0002-recoverable-tool-errors.md), [session tree and context](../../DESIGN.md), [roadmap](../../ROADMAP.md)
- Decision — pending review

## Problem

Two open goals remain in the roadmap's execution and recovery section.

1. **The whole request is not budgeted.** `Session.SetWindow` limits
   `Conversation.Bytes()`: the selected branch's summary and prior exchange
   text. It does not count `providers.Config.Instructions`, tool declarations,
   projected `Turn.Messages` and attachment references, the current prompt or
   corrections, or the `Turn.Receipts` that grow within a run. A caller can
   fit the history window and still send an oversized request. Prompt caching
   also depends on a stable prefix, while `Catalog.Select` must keep returning
   tools in caller order; a host that iterates a map into `Select` currently
   gets unstable declaration order.
2. **Subtasks need a smaller seam than handoff.** `Host.Handoffs` transfers
   control: the receiver becomes the current agent, the original view stops at
   a `Transfer`, and the rest of the batch is skipped. A parent that wants to
   delegate one scoped prompt with a tool subset, keep its own history and
   control, share the run's step and call budgets and cancellation, and get
   one bounded receipt back has to run another agent inside a tool executor.
   The SDK does not define that nested run's budget accounting, cancellation
   or journal boundary.

## Design it twice

### Part 1: full-request budgeting and cache stability

#### Shape A: automatic accounting and ordering

Let the provider enforce a request ceiling and sort or mark requests itself.
The host sets one or two knobs and the SDK guesses the rest.

```go
// Rejected automatic shape.

type Window struct {
	MaxBytes  int
	Keep      int
	Summarize Summarizer
	Estimate  func(Turn) int // inferred static parts from the opaque Agent
}

type providers.Config struct {
	// ...
	MaxRequestBytes int  // provider rejects after building the request
	CanonicalTools  bool // provider sorts declarations automatically
	AutoCache       bool // provider places breakpoints by heuristic
}
```

| Criterion | Assessment |
| --- | --- |
| Depth | Appears deep, but the guess is shallow: `agents` cannot see provider instructions or tool schemas because `Model` is a function value, so it either duplicates provider configuration or estimates the wrong bytes. |
| Locality | Split. The provider discovers an oversized request after the session has already chosen not to compact; the host has to catch the error and retry compaction itself. |
| Seam | Wrong side of the boundary. Sorting changes existing wire order without an opt-in, and automatic breakpoints spend cache writes on provider-specific boundaries that the host cannot control. |

#### Shape B: explicit `ContextPolicy` and opt-in provider stability

`agents` owns history compaction and raw request inspection. The host supplies
the static request parts it configured and a pluggable estimator. `providers`
owns declaration order and wire cache markers through explicit options.

| Criterion | Assessment |
| --- | --- |
| Depth | High. One policy handles the complete request at both compaction time and every model dispatch; callers do not reserve bytes by hand. |
| Locality | Policies live on the `Session`; estimator and static parts remain explicit host inputs; wire order and cache markers stay in `providers.Config`. |
| Seam | At the session/run boundary before a model request exists, plus an opt-in provider seam for declaration order and cache markers. Defaults preserve today's bytes and `Catalog.Select` order. |

Shape B is chosen. It keeps the provider usable without a session, keeps the
root package standard-library only and makes the unit of budgeting the same
request the model actually receives.

### Part 2: isolated subtask

#### Shape A: `SubtaskPolicy` on `Host`

Add a special tool policy alongside `Handoffs`, integrated into the loop.

```go
type SubtaskPolicy struct {
	Tool    string
	Plan    func(context.Context, Call) (Subtask, error)
	Resolve func(context.Context, string) (Agent, error)
}

type Subtask struct {
	Target string
	Prompt string
	Tools  []string
}

type Host struct {
	// ...
	Subtasks *SubtaskPolicy
}
```

| Criterion | Assessment |
| --- | --- |
| Depth | Deep, but the loop must now run a second loop inside tool dispatch, define child event and guard semantics, serialize the call against parallel reads and decide how child progress is journaled. |
| Locality | Spreads across `Host`, dispatch, checkpoint validation and cursor encoding. Resuming in the middle of a child needs new persisted state; old readers would misread visibility and budgets unless the cursor moves to a new sticky version. |
| Seam | A second control-transfer-like seam in the loop, overlapping `Host.Handoffs` and `Host.Before` while still needing a tool executor for every child call. |

#### Shape B: `RunSubtask` helper with an explicit shared `Budget`

Keep the existing `Execute` callback as the seam. A parent executor obtains the
enclosing run's budget handle from `ctx` and calls a helper that runs an
isolated child loop, charges the shared budget and returns the child
`Result`. The parent's tool receipt remains the only thing the parent loop
sees.

| Criterion | Assessment |
| --- | --- |
| Depth | High. One helper hides nested loop setup, child isolation, budget borrowing, cancellation and OperationID scoping; the parent loop barely changes. |
| Locality | The budget lives in one runtime handle; child state is private to the helper; the parent journal only records its own tool call and receipt. |
| Seam | The existing `Execute` boundary. Parent authority already approved the subtask call through `Host.Before`; child tools still go through the child executor and its own optional `Host` policy. |

Shape B is chosen. Handoff already owns control transfer with journaled
visibility; a subtask that keeps control is naturally a tool execution whose
implementation is another agent. It also avoids a new cursor format.

## Proposed contract

### Full-request context policy

```go
// In package agents.

// ToolDecl mirrors a model-facing tool declaration for estimation.
type ToolDecl struct {
	Name        string
	Description string
	Parameters  []byte // JSON schema
}

// RequestBase holds static request parts the session does not own.
// Reserve is expressed in estimator units for output and protocol overhead.
type RequestBase struct {
	Instructions string
	Tools        []ToolDecl
	Reserve      int
}

// Request is the complete model-facing input for one decision.
// Receipts are the turn receipts; estimators should count ModelView().
type Request struct {
	Instructions string
	Tools        []ToolDecl
	History      Conversation
	Prompt       string
	Inputs       []Input
	Receipts     []Receipt
	Messages     []Message // includes attachment references
	Reserve      int
}

// Estimator returns the estimated cost of one complete request in any unit
// the host chooses. Nil selects the built-in deterministic UTF-8 byte
// estimator, which counts every field above and Receipt.ModelView().
type Estimator func(Request) (int, error)

// ContextPolicy bounds one full model request. Like Window, it is runtime-only
// and never persisted.
type ContextPolicy struct {
	// Limit is the maximum allowed Estimate value. Zero disables automatic
	// full-request enforcement.
	Limit int
	// Keep is the number of recent complete turns kept before summarizing.
	Keep int
	// Estimate measures a complete request. Nil uses the byte estimator.
	Estimate Estimator
	// Summarize compacts older turns when the initial request does not fit.
	// Required when Limit is greater than zero.
	Summarize Summarizer
	// Base supplies Instructions, Tools and Reserve. Nil leaves them zero.
	// It is called before compaction and before each model dispatch and must
	// be pure and must not call Session methods.
	Base func(context.Context) (RequestBase, error)
}

// SetContextPolicy installs a full-request policy for future turns. It
// replaces any Window set by SetWindow; SetWindow replaces it in turn.
// Policies are never persisted.
func (s *Session) SetContextPolicy(p ContextPolicy) error
```

- **At the start of a new turn**, `fit` evaluates the complete initial request
  (`Base` + `History` + `Prompt`) before creating the pending turn. If it
  exceeds `Limit`, automatic compaction uses `Keep` and `Summarize` and
  re-evaluates the summary and retained turns with the same static parts and
  prompt. If the retained turns alone or the summary still exceed `Limit`, it
  returns `ErrWindow`; no turn runs and nothing is clipped.
- **Before every model dispatch**, after projection and `Host.Before` have
  produced the `Turn`, the SDK evaluates the actual request including
  `Turn.Messages` (with attachment references), `Turn.Inputs`, `Turn.Receipts`
  and `Turn.Prompt`. If it exceeds `Limit`, the run returns `ErrWindow` before
  creating an attempt or emitting `ModelStarted`. No model request is sent and
  no input, block or receipt is truncated. A pending turn has no in-run
  compaction; raising the limit or changing the projection on resume lets the
  same step continue.
- `Base`, `Estimate` or a custom `Summarizer` error stops the operation before
  dispatch and is returned to the caller. Over-limit conditions use `ErrWindow`.
- `SetWindow` keeps its exact history-only byte semantics. Calling
  `SetWindow` and `SetContextPolicy` installs one active policy; the most
  recent call wins. Both reject a positive limit without a `Summarize`
  function with `ErrConfig`.
- `Request.Messages` is the ephemeral projection for the decision. The policy
  counts attachment references; it does not open, fetch or persist media.
- Child structures created by a handoff use the same session policy and the
  same `Base` callback; a transferred turn no longer sees the source history
  or prompt in its request.

### Opt-in stable tool order and cache markers

```go
// In package providers.

// ToolOrder controls declaration order sent to the model.
type ToolOrder string

const (
	ToolOrderCaller  ToolOrder = ""      // zero value: caller/registration order
	ToolOrderLexical ToolOrder = "name"  // ascending Tool.Name
)

// CachePoint names a stable prefix boundary.
type CachePoint string

const (
	CacheInstructions CachePoint = "instructions" // end of system instructions
	CacheTools        CachePoint = "tools"        // end of tool declarations
	CacheContext      CachePoint = "context"      // end of projected messages and prior history, before the current prompt
)

// CachePolicy opts into explicit prompt-cache markers. The zero value leaves
// request bytes unchanged.
type CachePolicy struct {
	Breakpoints []CachePoint
}

type Config struct {
	// ... existing fields unchanged ...
	ToolOrder ToolOrder
	Cache     CachePolicy
}
```

- `ToolOrderCaller` preserves today's order: `Catalog.Select` returns the
  caller's selection order, `Bind` and `NewAgent` preserve function order, and
  `Config.Tools` preserves configuration order. With `ToolOrderLexical`,
  `providers.New` and `providers.NewAgent` sort their validated snapshot by
  `Tool.Name` before building any protocol request. The executor still binds
  by name; `Catalog.Select`, `Catalog.With` and `Catalog.Names` are unchanged.
  An unknown `ToolOrder` value returns `ErrConfig`.
- `CachePolicy` marks only stable prefix boundaries. `CacheInstructions` marks
  the last system instruction block, `CacheTools` the last tool declaration
  and `CacheContext` the last block of projected messages plus prior history
  before the current prompt, corrections or receipts. An empty part omits its
  marker. The current prompt and any content that changes per step are never
  marked.
- Explicit markers are currently defined for the Messages protocol, which
  supports cache control on system, tool and content blocks. Other protocols
  use their implicit prefix caching; a non-empty `Breakpoints` with another
  protocol returns `ErrConfig` rather than silently dropping markers. The
  adapter validates the provider's breakpoint limit before sending and places
  markers deterministically in request order.
- Existing `Attempt.Report.Usage` (`CacheReadTokens`, `CacheWriteTokens`)
  already reports cache outcomes; this RFC adds no pricing or telemetry.

### Isolated subtasks

```go
// In package agents.

// Budget is an opaque handle to the enclosing run's remaining step and call
// allowances. It is runtime-only and safe for concurrent use.
type Budget struct { /* ... */ }

// BudgetFrom returns the enclosing run's shared budget inside an Execute
// callback, including executors of nested subtasks. It returns nil outside a
// run or in a model callback.
func BudgetFrom(ctx context.Context) *Budget

// RunSubtask runs an isolated in-memory child loop using a fresh history and
// prompt, charging every model decision and admitted tool call to budget and
// to the child Agent's own limits. It derives cancellation from ctx. The
// returned Result belongs to the caller and is never merged into the parent
// Result, events or journal.
func RunSubtask(ctx context.Context, budget *Budget, a Agent, prompt string, c Controls) (Result, error)
```

`RunSubtask` behaves as follows.

- **Control stays with the parent.** It is called from a parent executor, not
  from a reserved tool. The parent loop records the subtask call as one
  ordinary `Call` and, when the executor returns a string, one ordinary
  `Receipt`. `Result.Transfers` is unchanged and the parent's next decision
  sees only that receipt. The executor should return a bounded summary such as
  `res.Text`; the parent `Agent.MaxToolOutputBytes` still bounds
  `Receipt.ModelOutput`, while `Receipt.Output` keeps the returned text.
- **Child isolation.** The child starts with `Prompt` only: empty `History`,
  `Messages`, `Inputs` and `Receipts`, and no parent `Continuation`. Child
  history, receipts, attempts, transfers and private continuation stay in the
  child `Result`; none enter the parent's `Result`, events, journal, model
  requests or checkpoint. Child `Controls` are independent: the parent's
  `Host`, `Hooks` and `OnEvent` are not inherited, and `Steer` and `FollowUp`
  must be nil (`ErrConfig` otherwise). Child `Host` and `Hooks` apply only to
  the child run. The host scopes tools by giving the child `Agent` only the
  selected executor/model declarations, for example from `Catalog.Select`.
- **Shared step and call budgets.** Every child model decision increments the
  parent's consumed step count (`Result.Steps`) before the child model call and
  persists the checkpoint when the run has a session. Every admitted child
  call reduces the parent's remaining call allowance before its executor
  starts, persisting the same way. The parent loop continues its next decision
  at `Result.Steps+1`; parent-like gaps in the parent `Result.Attempts` step
  numbers are valid. A child cannot exceed the shared remaining allowance or
  the child `Agent`'s own `MaxSteps` / `MaxCalls`; it returns `ErrStepLimit` or
  `ErrCallLimit` before the over-budget dispatch. Child attempts and receipts
  stay in the child `Result`; the host may meter them from there.
- **Cancellation.** The child context derives from `ctx`. Canceling the parent
  cancels child model calls, guards and executors. If cancellation happens
  before any child dispatch, no step or call budget is charged and `ctx.Err()`
  is returned. Once a child executor may have had an effect, the parent
  executor must return an error to the parent loop; existing rules then keep
  that call uncertain and require reconciliation. Cancellation is never
  swallowed.
- **Operation IDs.** In a session, a child executor's `OperationID(ctx)` is
  `parentOperationID + "/" + childCallID` (recursively for nested subtasks).
  The parent `OperationID` stays `runID/parentCallID`. The derived string is
  deterministic for a given parent call and child call ID, so a destination
  can group, deduplicate or reconcile child effects under the parent operation.
  Outside a session both remain empty.
- **No child journal.** `RunSubtask` uses an in-memory child run. A host that
  needs durable child recovery can still use a child `Session` with its own
  store inside the executor; that is outside this helper and its budget is not
  shared automatically. `RunSubtask` returns `ErrConfig` for a nil budget, a
  missing child model/executor error, or non-nil child steer/follow-up
  channels.

## Compatibility and authority

- `SetWindow`, `Window`, `OperationID`, `Conversation.Bytes`, `Catalog.Select`
  and all existing provider defaults keep their current behavior. New fields
  default to the zero value: no full-request limit, caller tool order, no
  cache markers, no subtasks.
- `ContextPolicy`, `Window`, `Base`, `Estimator`, `ToolOrder`, `CachePolicy`
  and `Budget` are runtime-only and never serialized. `Window` and
  `ContextPolicy` are not persisted; changing them on resume is allowed and
  cannot widen a pending turn's remaining step or call limits.
- Full-request rejection returns `ErrWindow` before a model attempt exists, so
  it neither consumes a step nor creates an unconfirmed operation. A guard
  that stops before attempt creation follows the same rule; process recovery
  is unaffected.
- **No new cursor version for either part.** `testdata/` fixtures 1 through 4
  remain readable and writable under their existing formats. A completed
  subtask is stored as an ordinary parent `Receipt` for the subtask call;
  `ReceiptOK`, `ReceiptError`, `ModelOutput` and `ModelView()` already cover
  it, so format 4 remains sufficient. Spent subtask steps are already part of
  `Result.Steps`; spent child calls reduce the existing checkpoint call
  ceiling conservatively before execution, so older readers 1 through 4 see a
  valid, tighter pending turn instead of an over-budget one. No child
  receipts, attempts, continuations or namespaced call IDs are persisted in
  the parent journal.
- **Crash boundary.** If the process stops while a subtask is running, the
  parent checkpoint has the subtask call in flight, exactly like any other
  executor call. Recovery reports it in `Pending().Unresolved()`; spent step
  and call budget stays spent. The host verifies child effects at their
  destinations (using derived `OperationID`s where applicable), then calls
  `Resolve` with a receipt for the parent subtask call or `Discard` after
  proving no effect. Resuming never replays the child automatically. If a
  future change persists child-level state or a subtask receipt namespace,
  readers 1 through 4 could misread visibility and budgets, so that change
  would require a sticky cursor format 5 rejected by older readers with
  `ErrSessionData`.
- The root `agents` package remains standard-library only. `providers` keeps
  its existing HTTP adapters and explicit credential handling; cache markers
  are wire JSON fields only.

## Verification

All cases run offline with scripted models, executors, temporary directories
and loopback HTTP servers.

### Context policy and cache fixtures

- Full-request accounting: configure a base with instructions and tools,
  history prompts, an attachment projection and a reserve. Show that a legacy
  `Window` would allow the history while `ContextPolicy` returns `ErrWindow`
  before dispatch when instructions, tools, reserve, attachment block or a
  growing receipt crosses the limit. Assert model call count, attempt count
  and `Result.Steps` stay unchanged and no input or receipt text is clipped.
- Compaction to fit: use a scripted summarizer that returns a shorter summary.
  Verify the session compacts older complete turns using the full request
  estimate, keeps `Keep` recent turns, counts the summary inside the limit and
  leaves the branch unchanged when the summary does not fit.
- Custom estimator: supply a token estimator that returns a different unit
  than bytes and an error for one request; verify the session uses it for both
  compaction and pre-dispatch checks, returns the estimator error before
  dispatch, and never calls `Model` on rejection. Verify resume with a raised
  limit continues the pending step, while the persisted turn and `testdata/`
  formats 1 through 4 are unchanged.
- Negative compatibility: verify `SetWindow` behaves byte-for-byte as before,
  `SetContextPolicy` and `SetWindow` replace each other, and zero-valued
  policies add no model calls, journal fields or cursor changes.
- Cache prefix stability across Chat Completions, Responses and Messages:
  record raw loopback HTTP request bodies with streaming on and off. With
  `ToolOrderLexical`, select the same tools in different caller orders and
  assert the tools JSON bytes are identical and sorted by name; with the
  default, assert `Catalog.Select` and the wire body preserve caller order and
  existing fixtures. Between two steps with the same stable prefix, assert
  bytes up to the volatile prompt and tool result are identical.
- Cache markers on Messages: configure `CacheInstructions`, `CacheTools` and
  `CacheContext`; decode the request body and assert `cache_control` appears
  only on the configured stable blocks, repeats at the same prefix positions
  on the next step, omits empty parts and stays within the provider limit.
  Assert explicit breakpoints return `ErrConfig` for the other protocols and
  the zero `CachePolicy` request body matches today's fixture byte for byte.
- Resume with a v1–v4 fixture and no policy: no `ErrWindow`, no
  `ErrHostRequired`, and no new fields in the re-encoded cursor.

### Subtasks

- Isolation and parent control: a parent model requests a normal tool; its
  executor calls `RunSubtask` with a child model that returns a private
  continuation and executes one child tool. Assert the child first request has
  the scoped prompt with empty history, messages, inputs and receipts; the
  parent next request contains exactly one subtask receipt with bounded
  `ModelOutput`; `Result.Transfers` is empty; the parent event stream contains
  no child events; and serialized parent checkpoint, journal and result contain
  no child continuation, child receipt or child call ID.
- Shared budget: set parent `MaxSteps` and `MaxCalls` tight. Verify a child
  model decision charges `Result.Steps`, a child call reduces the remaining
  call allowance, exceeding either returns `ErrStepLimit` or `ErrCallLimit`
  before the child dispatch, and parent later model decisions resume at the
  next unconsumed step number. Reverse-check that dropping the charge would
  let the parent or child dispatch one extra step or call and fail the test.
- Budget persistence and crash: use a `sessionfile` journal and cancel or panic
  after the child has consumed one step and one admitted call but before the
  parent records its receipt. Reopen the file and assert `Pending().Unresolved`
  lists the parent subtask call, `Result.Steps` and remaining call allowance
  retain the spent budget, `Resolve` plus `Resume` starts no extra model or
  child call, and the destination observes one external effect for the child
  write. Verify the file's cursor version stays within 1 through 4.
- Cancellation propagation: cancel the parent context while the child model or
  executor is blocked. Assert the child context is canceled, the child stops
  without further steps or calls, the parent returns the cancellation error,
  and a child effect already acknowledged stays represented by the parent's
  existing unconfirmed or confirmed rules rather than being erased.
- Operation ID scoping: in a session, record `OperationID(ctx)` in parent and
  nested child executors. Assert child IDs equal
  `parentOperationID + "/" + childCallID`, are stable for the same call, and
  remain empty for plain `Agent.RunWith`.
- Negative configuration: nil budget, child steer or follow-up channels, and
  invalid child agents return `ErrConfig` without calling the child model or
  executor; child tool calls outside its scoped catalog are denied by its
  executor without a parent receipt other than the subtask call's outcome.

## Alternatives and open questions

- The built-in byte estimator is a deterministic lower-bound proxy, not a
  model tokenizer. Hosts that need token-accurate budgets supply `Estimate`
  and express `Reserve` in the same units. Whether `providers` should export a
  helper that builds `RequestBase` from `providers.Config` (including protocol
  overhead) is left for implementation review; duplicating `Instructions` and
  `Tools` in host code is currently the caller's responsibility.
- Mid-run compaction for a pending turn is excluded. A request that grows past
  `Limit` after receipts are recorded returns `ErrWindow` with no model call;
  the host can raise the limit on resume, keep outputs smaller with
  `MaxToolOutputBytes`, or complete the turn with fewer steps. Temporary
  out-of-journal media handles remain a separate open design and are only
  counted as attachment references here.
- Cache markers are defined for Messages first because its wire format has
  explicit cache control and a breakpoint limit. Responses and Chat
  Completions use implicit prefix caching, so they receive only stable tool
  order. Adding explicit markers for another protocol, cache TTL, or
  multi-breakpoint policy needs its own protocol review.
- `SubtaskPolicy` on `Host` would let the SDK own durable nested checkpoints
  and child event forwarding. It was rejected for this draft because it
  duplicates the executor seam and would require a new cursor format. If a
  concrete consumer needs journaled child resume, that can be designed as an
  additive policy later, possibly using cursor format 5; it does not change
  the `RunSubtask` helper's runtime contract.
- A child run has no journal of its own. If the host needs durable child
  recovery, it can run a child `Session` in its executor and account the
  budget itself, or wait for a future durable subtask policy. Nested
  `RunSubtask` calls are allowed and share the same `Budget`; an open question
  is whether a maximum nesting depth or child event surfacing should be added
  after real consumers exercise it.
