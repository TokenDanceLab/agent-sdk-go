---
name: write-rfc
description: Draft or close a public Go SDK RFC for a contract, persistence or authority change.
---

# Work on an RFC

1. Check the [index and lifecycle](../../../docs/rfcs/README.md) for scope,
   related proposals and the next unused number. Read the affected Go API
   and [design](../../../DESIGN.md) section.
2. Copy the [template](../../../docs/rfcs/0000-template.md). Show one concrete
   caller, the smallest proposed API and the behavior of existing callers.
   Describe how an old process reads new state and how a new process reads
   old state. Include a failure case a reviewer can reproduce offline.
3. Add the index entry and link relevant design or roadmap sections. Keep
   unresolved tradeoffs visible. Only record acceptance after a maintainer
   decision. Follow the [freeze procedure](../../../docs/rfcs/README.md#finish-an-rfc)
   for implemented changes.
4. Run `python3 scripts/check_public_hygiene.py` and review the public diff.
