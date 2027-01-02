# Design proposals

An RFC records a decision that affects other people's code or data. Use one
for a new public contract, a journal migration, a change in authority or a
substantial editor protocol change. Send documentation, ordinary bug fixes
and internal refactors directly to review.

For current behavior read [DESIGN.md](../../DESIGN.md) and the exported Go
comments. Use [release notes](https://github.com/TokenDanceLab/agent-sdk-go/releases)
to check which changes are available in a published module.

## Index

| RFC | Status | Question |
| --- | --- | --- |
| [0001](0001-harness-architecture-and-config.md) | Draft | Which settings belong to the model, agent, session and host? |
| [0002](0002-recoverable-tool-errors.md) | Implemented | Which tool failures can the model correct, and how should output limits work? |
| [0003](0003-lifecycle-hooks-and-middleware.md) | Implemented | Where should runtime-only tracing, metering, redaction and interception hooks attach? |
| [0004](0004-context-budget-cache-and-subtasks.md) | Draft | How should a full request be budgeted, a cache prefix kept stable and an isolated subtask share its parent budget? |
| [0005](0005-reasoning-effort.md) | Accepted | How should a host set reasoning effort across model protocols? |

## Propose a change

1. Describe the caller's problem in an [issue](https://github.com/TokenDanceLab/agent-sdk-go/issues)
   or a draft PR. Check the index for prior decisions.
2. Copy the [template](0000-template.md) to the next free four-digit number
   and a short title. Add a `Draft` row here. Link the discussion and show
   the proposed API, compatibility costs and observable failure cases.
3. Review the draft in public. Record the maintainer's decision and its link
   in the header. Update the header and index together. `Accepted` means the
   contract is ready for implementation. Merging a draft alone leaves it a
   draft. Mark a declined proposal `Rejected` and keep its rationale.

## Finish an RFC

The final implementation PR links the accepted RFC, updates Go comments,
[DESIGN.md](../../DESIGN.md), affected guides and runnable examples, and
removes the completed goal from the [roadmap](../../ROADMAP.md). Link the
implementation PR and tests in the RFC header. Document any agreed changes
from the accepted design before marking both header and index `Implemented`.
Partial work stays `Accepted` until the contract is complete on `main`.

Freeze the implemented proposal's body as a record of the decision. Maintain
current behavior in Go documentation and the design guide. For a replacement,
open a new RFC and link back. When the replacement takes effect, mark the
old header and index `Superseded` and link forward. Preserve both records.
