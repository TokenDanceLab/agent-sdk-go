# RFC-0005 · Reasoning effort across model protocols

- Status — Accepted
- Scope — `providers` and callers that build `providers.Config`
- Related — [configuration lifetimes](0001-harness-architecture-and-config.md), [lifecycle hooks](0003-lifecycle-hooks-and-middleware.md), [protocol adapters](../../DESIGN.md#protocol-adapters)
- Discussion — [PR #11](https://github.com/TokenDanceLab/agent-sdk-go/pull/11)
- Implementation — [PR #13](https://github.com/TokenDanceLab/agent-sdk-go/pull/13)
- Decision — Accepted on 2027-01-02: Shape A, one `Effort` level with `none`, `low`, `medium`, `high`, `xhigh`, `max` and a zero value that leaves the choice to the provider. The budget value object stays out until a consumer needs it.

## Problem

A coding CLI lets the user choose how hard the model thinks: a quick rename
should not wait for a long chain of thought, a risky migration should. It
builds one `providers.Config` and expects one field to carry that choice to
whichever protocol the workspace selected. A workbench that drives the same
CLI over ACP needs the same choice as a session selector.

Every protocol names it differently. OpenAI Responses and Chat Completions
take `reasoning.effort` (`none`, `minimal`, `low`, `medium`, `high`, `xhigh`,
`max`; not every model accepts every value). Anthropic Messages takes
`output_config.effort` (`low`, `medium`, `high`, `xhigh`, `max`) next to a
separate `thinking` configuration. `providers.Config` today sets
`MaxOutputTokens` and nothing else, so a caller either accepts the provider
default or patches request bodies behind the typed SDK. Runtime
[hooks](0003-lifecycle-hooks-and-middleware.md) cannot help: they wrap the
loop, not the wire request.

## Design it twice

### Shape A: one semantic level

Add one field with a closed set of levels. Each protocol builder maps the
level to its own request field, and `providers.New` validates it once.

```go
type Effort string

const (
	EffortNone   Effort = "none"
	EffortLow    Effort = "low"
	EffortMedium Effort = "medium"
	EffortHigh   Effort = "high"
	EffortXHigh  Effort = "xhigh"
	EffortMax    Effort = "max"
)

type Config struct {
	// ... existing fields unchanged ...
	// Effort sets the reasoning effort level. The zero value leaves the
	// choice to the model provider.
	Effort Effort
}
```

| Criterion | Assessment |
| --- | --- |
| Depth | Deep. One field carries the choice; the wire field, the disabled-thinking case and the rejection of unknown values stay inside `providers`. |
| Locality | One validation point and one mapping per protocol builder, beside the fields each builder already owns. |
| Seam | At the wire boundary. A caller names a level and never sees a request body. |
| Expressiveness | The six levels both upstreams accept today. `minimal`, which exists only on OpenAI, and a token budget are not expressible. |

### Shape B: a narrow value object with an optional budget

```go
type Reasoning struct {
	// Effort is the semantic level, as in Shape A.
	Effort Effort
	// BudgetTokens enables Anthropic extended thinking with an explicit
	// budget. It has no meaning for the OpenAI protocols.
	BudgetTokens int64
}

type Config struct {
	// ... existing fields unchanged ...
	Reasoning Reasoning
}
```

The Messages builder would send `thinking: {type: "enabled", budget_tokens: N}`
and keep `max_tokens > budget_tokens` true, because Anthropic counts thinking
tokens toward `max_tokens`: it would either add the budget to `MaxOutputTokens`
or reject a configured `MaxOutputTokens` that is not larger than the budget.
The OpenAI builders would reject a non-zero budget.

| Criterion | Assessment |
| --- | --- |
| Depth | Shallower per field. The caller must know that a budget exists for one protocol only, and how it relates to `MaxOutputTokens`. |
| Locality | Validation splits into a rule for the level, a rule for the budget and a precedence rule when both are set. |
| Seam | Leaks a provider-specific mechanism into the shared config. |
| Expressiveness | Adds the older budget mechanism and the invariants that come with it. |

Shape A is the smaller contract and covers both real consumers, which need a
level and nothing else. Shape B's extra expressiveness has no consumer today,
and its budget path targets the older Anthropic mechanism: the current upstream
SDK exposes a native effort level, and `thinking` has since gained `adaptive`
and `between_tools` variants, so a budget table would encode a moving target.
If a consumer on a model without effort support appears, a follow-up proposal
can add it.

## Proposed contract

```go
// In package providers.

// Effort is a cross-protocol reasoning effort level. The zero value leaves
// the choice to the model provider. Levels are passed through: a model that
// does not accept a level rejects the request, and the SDK surfaces that as a
// provider error before any effect.
type Effort string
```

`providers.New` rejects an unknown level with an error wrapping `ErrConfig`
and builds no request. Each protocol builder maps a set level as follows.

| Protocol | Request field | Levels |
| --- | --- | --- |
| Responses | `reasoning.effort` | `none`, `low`, `medium`, `high`, `xhigh`, `max` |
| Chat Completions | `reasoning_effort` | `none`, `low`, `medium`, `high`, `xhigh`, `max` |
| Messages | `output_config.effort` | `low`, `medium`, `high`, `xhigh`, `max` |
| Messages | `thinking: {type: "disabled"}` | `none` |

- An unset level sends nothing. Every other request field, including
  `MaxOutputTokens`, `store`, `include` and the tool list, is unchanged.
- The Messages mapping sends `output_config.effort` only. It does not enable
  `adaptive` thinking, because a model that does not recognize it would reject
  the request.
- The SDK does not know which levels a model accepts. It keeps no model
  catalog and never translates one protocol's vocabulary into another's.
- Streaming, tool calls, reasoning-item continuation, thinking-block
  preservation and usage mapping are unchanged. The loop (`Agent.RunWith`,
  `Session`) and the root `agents` package are untouched.

### Consumers

- **TokenDance Code** adds `--reasoning-effort`, the environment variable
  `TOKENDANCE_REASONING_EFFORT` with `AGENT_REASONING_EFFORT` as fallback, and
  a `reasoning_effort` user-config field. Each accepts the six levels and the
  empty value; an unknown value is a configuration error before any request.
- **ACP**: `tokendance acp` advertises the level as a session configuration
  option of category `thought_level` in the `session/new`, `session/load` and
  `session/resume` results, and applies `session/set_config_option` to later
  prompts in that session. The option id is `reasoning_effort`; the values are
  the six levels plus `default`, which means unset. The value lives in the
  process and is not written to the session journal.

## Compatibility and authority

- Additive. Existing callers compile unchanged, and the zero value leaves
  request bodies identical to today.
- No journal field, cursor version or persisted state changes. An old process
  and a new process read the same journals.
- Effort is a cost and latency knob. It grants no authority: it cannot enable
  a tool, widen a permission or change an approval. Workspace files still
  cannot grant permissions.
- No new module dependency. `providers` keeps using the upstream typed SDKs
  it already imports.

## Verification

All cases run offline against loopback fixtures, streaming and
non-streaming.

- Mapping table: for every level and every protocol, the captured request body
  carries exactly the documented field and value. `none` on Messages sends
  `thinking: {type: "disabled"}` and no `output_config`.
- Unset regression: with `Effort` unset, captured request bodies are identical
  to the fixtures that pass today, and the existing protocol tests are not
  edited.
- Negative: an unknown level fails in `providers.New` with `ErrConfig` and
  zero HTTP requests. A mapping that sends the OpenAI field on Messages, or
  the reverse, fails the table.
- No test points at a live model endpoint. Whether a given model accepts a
  level is outside offline verification; a consumer confirms that against the
  models it offers before release.

## Alternatives and open questions

- A raw pass-through, such as a `json.RawMessage` merged into the request,
  would express everything, but it is untyped, unvalidated and bypasses the
  upstream typed SDKs. Rejected.
- `minimal` exists only on OpenAI. It stays out until a consumer needs it;
  adding it later requires a documented mapping for Messages.
- Should `none` on Messages omit `thinking` instead of sending `disabled`?
  Sending `disabled` is explicit and matters for models that think by default.
- A model catalog could let `providers.New` reject levels a model does not
  accept. Out of scope here.
- The first-party gateway forwards `output_config` on its Claude-compatible
  channels; its source and unit tests were checked on 2027-01-02. A request
  against a live model is still outside offline verification.
