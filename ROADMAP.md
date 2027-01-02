# Roadmap

Use this document to see open product directions rather than shipped
guarantees. The goal is to let people supervise longer tasks across services
and editors without losing track of decisions, permissions or completed work.
See [DESIGN.md](DESIGN.md) for current runtime behavior and
[Releases](https://github.com/TokenDanceLab/agent-sdk-go/releases) for upgrades.

## Execution and recovery

- Budget the entire model request, including instructions, tool definitions,
  history, current results and attachments. Explore stable cache prefixes and
  temporary media that can stay out of journals. See
  [RFC-0004](docs/rfcs/0004-context-budget-cache-and-subtasks.md).
- Relate progress, approvals and usage to the operation that produced them.
  Let an application release resources during a long wait, then verify fresh
  authority before resuming it. Runtime hooks in
  [RFC-0003](docs/rfcs/0003-lifecycle-hooks-and-middleware.md) cover tracing,
  metering and redaction around model and tool calls.
- Support isolated subtasks that return a result to the parent and share its
  budget and cancellation signal. See
  [RFC-0004](docs/rfcs/0004-context-budget-cache-and-subtasks.md).

## Editor and tools

- Bind a proposed edit to the version the user reviewed. Show a fresh diff
  after a concurrent edit. Verify an interrupted write without repeating it,
  and allow undo without overwriting later work.
- Extend browsing, search and paged reads to more languages. Give hosts a
  way to authorize bounded formatting, build and test commands.
- Evaluate corrections, long conversations, handoffs and interrupted writes
  with repeatable offline scenarios. Explore optional external tool adapters
  such as MCP when an application needs them.

This repository stays a pure, lightweight Go execution SDK (`agents`,
`providers`, `sessionfile`) independent of model protocols, storage engines and
terminal UI dependencies. The full first-party Coding CLI (`TokenDance Code`,
command `tokendance` with interactive, `run` and `acp` modes) is planned as its
own repository consuming this SDK. Until `TokenDance Code` ships its first
usable release, [`cmd/tdagent`](cmd/tdagent/README.md) remains frozen here as a
lightweight reference ACP harness for compatibility and will be retired cleanly
once the standalone CLI takes over.

Hosts own identity, billing, long-term memory and scheduling. To propose a
design, start with the [RFC process](docs/rfcs/README.md).
