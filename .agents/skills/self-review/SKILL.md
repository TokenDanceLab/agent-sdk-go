---
name: self-review
description: Review a Go SDK change for behavioral evidence, compatibility and publication readiness before submitting it.
---

# Review a change

1. Inspect the complete diff against the PR base, including staged and newly
   created files. Remove unrelated edits, unused helpers and comments that
   restate the code. Check for credentials, private paths and raw user data.
2. Trace one success and one failure through the affected
   [package boundary](../../../AGENTS.md#package-boundaries). For a write,
   check what happens when acknowledgment is lost. Compare changed public
   behavior to the Go comments, [design](../../../DESIGN.md) and caller tests.
3. Follow [local verification](../../../CONTRIBUTING.md#verify-locally).
   Report the commands and outcomes. Separate skips and missing environments
   from passes. Review both languages for changed user instructions.
4. For completed proposals, check the [RFC handoff](../../../docs/rfcs/README.md#finish-an-rfc).
   Verify new entry points are reachable from the [index](../../../llms.txt).
