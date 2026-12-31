---
name: self-review
description: Review a Go SDK change for behavioral evidence, compatibility and publication readiness before submitting it.
---

# Review a change

Use this skill before submitting or approving a PR in `agent-sdk-go`.

1. Inspect the complete diff against the PR base, including staged and newly
   created files. Remove unrelated edits, dead code, internal shims and
   comments that restate the code. Check for credentials, private paths and
   raw user data.
2. Focus findings on correctness, concurrency, recovery, authority and
   compatibility. Skip naming, formatting or style preferences (`gofmt` owns
   formatting). State a concrete trigger or reproduction condition for every
   issue you report.
3. Trace one success and one failure through the affected
   [package boundary](../../../AGENTS.md#package-boundaries). Whenever code is
   deleted or simplified, verify that every concurrency, recovery, permission
   or cursor-compatibility invariant it guarded is still enforced. For a write,
   check what happens when acknowledgment is lost. Compare changed public
   behavior to the Go comments, [design](../../../DESIGN.md) and caller tests.
4. For bug fixes, verify reverse reproduction: confirm the regression test
   fails without the fix and passes with it. Follow
   [local verification](../../../CONTRIBUTING.md#verify-locally), report the
   commands and outcomes, and separate skips or missing environments from
   passes. Review both languages for changed user instructions.
5. For completed proposals, check the [RFC handoff](../../../docs/rfcs/README.md#finish-an-rfc).
   Verify new entry points are reachable from the [index](../../../llms.txt).
