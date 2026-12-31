# TokenDance Agent SDK for Go

[简体中文](README.zh-CN.md) · [Quickstart](docs/quickstart.md) · [Go reference](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go) · [Editor setup](cmd/tdagent/README.md) · [Releases](https://github.com/TokenDanceLab/agent-sdk-go/releases)

Build agents that can take direction, hand work to a specialist and pick up
an interrupted task. Embed the SDK in a Go service or CLI, or launch
[`tdagent`](cmd/tdagent/README.md) from an [ACP](https://agentclientprotocol.com/)
editor. Both use the same execution loop.

Our goal is to keep people in control as tasks grow longer and move between
applications. At any point, you should be able to tell what the agent was
asked to do, which actions took effect and what needs a decision before it
continues.

## Try an interrupted write

A reservation succeeds, but the reply gets lost. This [example](examples/recovery/main.go)
reopens the session, checks the reservation at its destination and finishes
with one write. It runs locally with Go and needs no API key.

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/recovery@latest
```

## Embed an agent

Add the SDK to your Go module. The [quickstart](docs/quickstart.md) includes
a complete program with a typed Go tool.

```sh
go get github.com/TokenDanceLab/agent-sdk-go
```

- [`agents`](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go) runs a
  model and an executor within step and call limits. The root package uses
  only the Go standard library. You can [steer a run](examples/steer/main.go)
  or [hand off a task](examples/handoff/main.go) with a fresh prompt and the
  remaining budget.
- [`providers`](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go/providers)
  connects typed Go functions to OpenAI Responses, Chat Completions and
  Anthropic Messages. You can also [supply your own model](example_test.go).
- [`sessionfile`](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go/sessionfile)
  keeps a local journal. For an application database, implement
  [`SessionStore`](DESIGN.md#durable-execution). Your application authorizes
  tools and checks uncertain outcomes with the service that performed the work.

See the [embedding guide](examples/host/README.md) for approvals, streaming
and recovery of model requests.

## Explore Go code in the terminal

Watch the [terminal demo](docs/quickstart.md#explore-go-code-in-the-terminal)
locate a function, read its source and check formatting in a sample project.

## Connect an editor

```sh
go install github.com/TokenDanceLab/agent-sdk-go/cmd/tdagent@latest
```

Configure the editor to launch `tdagent acp --offline` for a local protocol
check. With a model connected, the agent can search and read Go source.
[Editor setup](cmd/tdagent/README.md) covers saved conversations and how to
review a proposed new Go file before it is created.

## Shape the SDK

Read the [design](DESIGN.md) to understand how a run works. The
[roadmap](ROADMAP.md) explains where we want to take the SDK, and the
[RFCs](docs/rfcs/README.md) are open for design review.

[Contributing](CONTRIBUTING.md) · [Repository guide for agents](AGENTS.md) · [Documentation index](llms.txt) · [Security policy](https://github.com/TokenDanceLab/.github/blob/main/SECURITY.md) · [Apache 2.0](LICENSE)
