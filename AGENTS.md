# Working on the Go SDK

Read the relevant [design section](DESIGN.md), exported Go comments and
caller tests before editing. [Contributing](CONTRIBUTING.md) covers the PR
workflow and [local checks](CONTRIBUTING.md#verify-locally). Use [llms.txt](llms.txt)
to find examples. Check [RFC status](docs/rfcs/README.md) before relying on
a proposal.

## Package boundaries

- Root `agents` owns the bounded loop, handoffs, history and journal
  semantics. Keep it standard-library only. Test through the exported API.
- [providers](providers/) owns wire formats, typed tools and usage mapping.
  Check affected protocols with streaming and non-streaming loopback fixtures.
- [sessionfile](sessionfile/) implements `SessionStore`. For recovery changes,
  reopen a real journal and count external effects. Preserve the
  [older cursor fixtures](testdata/).
- [tdagent](cmd/tdagent/) runs [ACP](internal/acp/) over stdio and shares
  [source tools](internal/gotools/) with the terminal demo. Test the process
  through its protocol. Workspace files cannot grant permissions.

## Change discipline

Define the smallest data shape that captures the invariant and failure modes.
Remove redundant code in the affected path. Avoid unrelated cleanup and new
configuration for hypothetical callers. Assert observable results, including
negative cases. Never assert the wording of source files or documentation.

For contract changes use the [RFC guide](.agents/skills/write-rfc/SKILL.md).
Run the [self-review](.agents/skills/self-review/SKILL.md) before submission.
Keep all public material free of private data and use synthetic fixtures.
