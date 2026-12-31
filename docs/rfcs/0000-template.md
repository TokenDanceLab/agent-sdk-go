# RFC-NNNN · Short title

- Status — Draft
- Scope — affected packages and callers
- Discussion — issue or PR
- Decision — maintainer review when available
- Implementation — PR and verification links when complete
- Replaces or superseded by — related RFC if applicable

## Problem

Show one caller, its expected result and what the [current contract](../../DESIGN.md) does.

## Proposed contract

Show the smallest public Go signatures, data or protocol changes. Prefer
explicit state enums over scattered boolean flags when states are mutually
exclusive or constrained. Describe what a caller observes on success, failure,
cancellation and recovery.

## Compatibility and authority

Explain defaults, permissions, persisted data, upgrade and downgrade behavior.
Identify what existing callers must change and who authorizes effects.

## Verification

Give an offline success case and a negative case with measurable outcomes.
For persisted state include a reopen test and a count of external effects.
For bug fixes or guard changes, state the regression case that fails without
the invariant.

## Alternatives and open questions

Record tradeoffs, excluded work and any decisions still needed.
