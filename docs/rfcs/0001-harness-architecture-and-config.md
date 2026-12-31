# RFC-0001 · Configuration lifetimes and host authority

- Status — Draft
- Scope — `agents`, `providers`, `sessionfile` and `tdagent`
- Related — [current state lifetimes](../../DESIGN.md#choose-the-lifetime-of-the-state), [roadmap](../../ROADMAP.md)

## Problem

A service can share a model client across conversations while each request
has its own permissions. On restart the service needs the remaining budget
and outstanding operations. A saved callback or an old tool selection cannot
tell it what the user may do now. Where should future options live?

## Proposed contract

Keep configuration explicit and group settings by how long they apply. Use
the existing types as the starting point for reviewing new options.

| Owner | Existing Go API | Scope of future changes |
| --- | --- | --- |
| Endpoint and tools | `providers.Config`, `Catalog.Select`, `NewAgent(cfg, key, tools...)` | Protocol encoding, stable tool declaration order and per-request media handling |
| Agent | `agents.Agent` | Model, executor, step and call limits, read concurrency and [tool output bounds](0002-recoverable-tool-errors.md) |
| Session | `agents.Session`, `SetWindow`, `agents.OpenSession(store)` | History, journal and any broader request budget |
| Run | `agents.Controls` and `agents.Host` | Input, events, approval, projection, streams and routing on each run or resume |

Keep the zero-value session usable in memory. A host that needs a journal
can use [sessionfile.Open](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go/sessionfile#Open)
or supply its own exclusive store. See the [host example](../../examples/host/main.go)
for a runnable integration.

## Compatibility and authority

- Preserve public Go API compatibility and backward reading of older journal
  cursors in [testdata](../../testdata/) (formats 1 through 3). Preserve the
  journal's consumed steps, call IDs, budget ceilings and required host
  capabilities. Supply current callbacks and permissions on resume. A new
  configuration must never widen a pending turn's budget.
- Group new options into the smallest explicit struct or state enum for their
  lifetime rather than adding scattered boolean flags. Keep provider
  credentials and application policy out of saved configuration. Preserve
  caller order in `Catalog.Select`. Any canonical ordering for cache reuse
  needs a separate compatibility decision.
- Keep the root package standard-library only. Applications choose their own
  configuration sources. For [tdagent](../../cmd/tdagent/README.md), the
  launching process selects credentials and flags. Project hints may narrow
  access but cannot grant permissions.

## Verification

Exercise two concurrent callers with different tools, endpoints and guards.
Inspect loopback requests for each affected protocol. Reopen a journal with
missing required hooks, then with lower limits, and verify that no extra
operation starts. Launch the editor against a project that asks for writes
and verify it stays read-only without the host flag.

## Alternatives and open questions

A single shared settings object makes request-specific policy easy to reuse
by accident. This proposal introduces no new exported API. A future helper
for the [recipient view](../../DESIGN.md#read-the-recipients-results) needs
to specify ownership of returned slices, offset conversion and behavior on
cancellation. Full-request budgeting and temporary media each need their own
limits and disclosure rules before implementation.
