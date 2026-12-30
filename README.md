# TokenDance Agent SDK for Go

[简体中文](README.zh-CN.md) · [Go reference](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go@v0.6.0) · [Examples](examples/) · [Design](DESIGN.md) · [Roadmap](ROADMAP.md)

Build AI agents in Go. Register a Go function as a tool. The SDK derives
its schema, checks the arguments and returns the result to the model.

```go
checkStock := providers.Func("stock", "Look up available packs.", stock)
agent, err := providers.NewAgent(cfg, apiKey, checkStock)
if err != nil {
    log.Fatal(err)
}

result, err := agent.Run(ctx, "Can we ship 30 packs of paper?")
if err != nil {
    log.Fatal(err)
}
fmt.Println(result.Text)
```

> **Tool call** `stock({"item":"paper"})` → `24`
>
> **Example answer** We can ship 24 packs now. We need 6 more to fill the order.

**Try the stock check.** With Go 1.27.5 or newer, run this in an empty
directory. The [example](examples/lookup/main.go) uses a scripted model
and a real Go tool. It prints `paper in stock: 24` and needs no API key.

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/lookup@v0.6.0
```

## Build the inventory agent

In a new directory, initialize a module and install
[the SDK](https://github.com/TokenDanceLab/agent-sdk-go/releases/tag/v0.6.0)
with its model adapters. In an existing module, skip the first line.

```sh
go mod init example.com/stock
go get github.com/TokenDanceLab/agent-sdk-go/providers@v0.6.0
```

This example uses the Responses API. Standard provider charges may apply.
Set these environment variables before running it.

| Variable | Value |
| --- | --- |
| `AGENT_BASE_URL` | Provider's HTTPS base URL, including `/v1` |
| `AGENT_MODEL` | Model with tool calling support |
| `AGENT_API_KEY` | API key for that provider |

<details>
<summary><strong>Copy the complete main.go</strong></summary>

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

type Product struct {
	Item string `json:"item" jsonschema:"Product code, either paper or ink"`
}

func stock(_ context.Context, p Product) (int, error) {
	count, ok := map[string]int{"paper": 24, "ink": 6}[p.Item]
	if !ok {
		return 0, agents.ErrDenied
	}
	return count, nil
}

func main() {
	ctx := context.Background()
	cfg := providers.Config{
		Protocol:     providers.Responses,
		BaseURL:      os.Getenv("AGENT_BASE_URL"),
		Model:        os.Getenv("AGENT_MODEL"),
		Instructions: "Check stock before answering. Report any shortage.",
	}
	apiKey := os.Getenv("AGENT_API_KEY")
	checkStock := providers.Func("stock", "Look up available packs.", stock)
	agent, err := providers.NewAgent(cfg, apiKey, checkStock)
	if err != nil {
		log.Fatal(err)
	}

	result, err := agent.Run(ctx, "Can we ship 30 packs of paper?")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(result.Text)
}
```

</details>

Save the program as `main.go` and run `go run .`. Try changing the paper
count from 24 to 36 and running it again. To connect your inventory
service, replace the map in `stock` with a query.

## Connect a model

The `providers` package uses the official OpenAI and Anthropic Go clients.
Choose the protocol your endpoint supports. All three support streaming
and tool calls.

| Protocol | Go constant | Example flag | Endpoint |
| --- | --- | --- | --- |
| Chat Completions | `providers.ChatCompletions` | `chat` | `/v1/chat/completions` |
| OpenAI Responses | `providers.Responses` | `responses` | `/v1/responses` |
| Anthropic Messages | `providers.Messages` | `messages` | `/v1/messages` |

Use `providers.Config.OnText` to show text as it arrives. The [streaming example](examples/live/main.go)
uses the same environment variables to check the order.

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/live@v0.6.0 -protocol responses -stream
```

Already have a model client? The [core package](example_test.go) uses
only the Go standard library. Supply an `agents.Model` function that
returns an answer or a list of tool calls.

```sh
go get github.com/TokenDanceLab/agent-sdk-go@v0.6.0
```

## Keep context across turns

Each `agents.Session` holds a conversation tree. Start with the stock check,
then ask two independent follow-ups from the same point.

```go
var chat agents.Session
if _, err := chat.Run(ctx, agent, "Check the paper inventory."); err != nil {
    return err
}
base := chat.Head()
if _, err := chat.Run(ctx, agent, "How many packs can ship today?"); err != nil {
    return err
}
if err := chat.Checkout(base); err != nil {
    return err
}
result, err := chat.Run(ctx, agent, "How many more do we need for an order of 30?")
```

`chat.Context()` returns the history for the current branch. `chat.Entries()`
returns the original records. Use `Compact` with a summarizer, or set a byte
budget and a summarizer with `SetWindow`. Compaction changes future requests
while preserving the originals.

For persistence, install `go get github.com/TokenDanceLab/agent-sdk-go/sessionfile@v0.6.0`.
Open a private journal with `sessionfile.Open(path)` and call `Close()` when
finished. It stores conversation text, tool arguments and results. Choose a
separate protected file for each user and project.

The [offline recovery demo](examples/recovery/main.go) saves a reservation,
loses its acknowledgement and reopens the session. The application checks
the original operation before continuing. Only one reservation is written.

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/recovery@v0.6.0
```

## Embed the loop in your application

An order needs approval, then the client loses the model's reply. The
[offline example](examples/host/README.md) recovers the original answer
and verifies the order was placed once.

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/host@v0.6.0
```

Supply `Controls.Host` to `Session.RunWith` and `Resume` to check permission
before model requests, tool calls and final commits. An unknown model
outcome pauses the session for reconciliation by request ID. Inspect
`Result.Attempts` for delivery status and usage.

Use `Host.Project` for per-step text, images, file references and paired
tool results. The projection stays out of the journal.

## Hand a task to another agent

An order checker consults inventory, then passes the order to a reviewer.
Only the reviewer should finish the task. The SDK skips the queued publish
action and gives the reviewer just the approved input.

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/handoff@v0.6.0
```

The [example](examples/handoff/main.go) uses `Host.Handoffs` to select a
target and bind its tools. Both agents share one budget and audit trail.
See [how to recover an interrupted handoff](DESIGN.md#consult-or-hand-off).

## Choose tools for a task

Each extension can supply a group of typed functions. Combine the groups
with `Catalog.With`, then select the subset for this agent.

```go
catalog, err := (providers.Catalog{}).With(inventoryTools, projectTools)
if err != nil {
    return err
}
active, err := catalog.Select("stock", "search")
if err != nil {
    return err
}
agent, err := providers.NewAgent(cfg, apiKey, active...)
```

The model and executor share the selected tool list. An empty selection
enables no tools. Each handler still checks business permissions.

## Change course during a run

A user asks to save and publish a draft, then decides to keep it private.
With `RunWith`, the application can send a correction between tool calls.
The agent keeps the saved draft and skips publication.

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/steer@v0.6.0
```

The [offline example](examples/steer/main.go) uses `Steer` to change the
current task and `FollowUp` to request a summary after the answer.
`OnEvent` reports progress. Cancel the run through its context.

## Read two sources at once

Set `cfg.AllowMultipleCalls = true` before calling `providers.NewAgent`
to let the model request several tools in a single decision.

Two stock checks can overlap. A stock check followed by a reservation
should run in order. The application makes that choice.

```go
agent.MaxParallelReads = 2
agent.IsIndependentRead = func(c agents.Call) bool { return c.Name == "stock" }
```

Every call in the decision must qualify. Otherwise the whole batch runs
serially, the default. Use a concurrency-safe executor and check permission
inside it on every call. Receipts follow request order even if the second
read finishes first. If several reads fail, inspect `result.Unconfirmed`
and `result.AdditionalUnconfirmed` alongside the successful receipts.

From the repository root, try the [HTTP example](examples/parallel/main.go). It makes
two requests to a loopback server. The benchmark adds 10 ms of simulated latency per request.

```sh
go run ./examples/parallel
go test -run '^$' -bench BenchmarkStockHTTP ./examples/parallel
```

## Explore Go code in the terminal

![The terminal agent finds canShip, reads its source and checks it with gofmt](examples/code/demo.gif)

The [offline demo](examples/code/) searches a temporary Go project, reads
a source file and checks its formatting with `gofmt`.

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/code@v0.6.0
```

**Use it in an editor.** Install [tdagent](cmd/tdagent/README.md) and
configure your ACP client to run `tdagent acp`. Try `tdagent acp --offline`
to test the handshake, streaming and cancellation without credentials.

```sh
go install github.com/TokenDanceLab/agent-sdk-go/cmd/tdagent@v0.6.0
```

Editor sessions stay in memory by default. To pick up a conversation
after a restart, pass `--session-dir` with a private directory outside the
project. [Choose whether to replay history](cmd/tdagent/README.md#reopen-a-conversation)
based on what your editor already displays.

Project access is read-only by default. With a persistent session and
`--allow-create`, an editor can [review one new Go file](cmd/tdagent/README.md#review-a-new-go-file)
before it is created. Existing files are never replaced.

### Ask about your project

With the same environment variables set, run the terminal agent in a Go
project you can share. It sends your questions and retrieved source code
to the configured model.

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/code@v0.6.0 -dir . -protocol responses
```

Ask “Where is the shipping rule?” and then “Check that file's formatting.”
The agent can search, read Go files and check formatting without editing
the project. Type during a response to steer it.

Use `-session PATH` to save and reopen a conversation. The default is
in memory. Restrict tools with `-tools search,read`. Above 32 KiB of
history text, the assistant asks the current model to summarize older
turns and keeps the last two. Both automatic and manual summaries make
an additional model request.

| Command | Action |
| --- | --- |
| `/tree`, `/switch ID` | List entries and continue from a selected node |
| `/compact` | Summarize all visible history on this branch |
| `/model NAME` | Switch models on the same endpoint |
| Ctrl+C, `/resume` | Stop a request and later continue from saved progress |
| `/discard` | Close an interrupted read-only turn |
| `/clear`, `/quit` | Return to the empty root while preserving branches, or exit |

## Further reading

- [How the loop works](DESIGN.md) covers tool permissions, step limits and cancellation.
- [Typed stock lookup](providers/example_newagent_test.go) runs the full exchange
  against a local HTTP fixture. Try `go test -v ./providers -run '^ExampleNewAgent$'` in a checkout.
- [File tests](approval_test.go) show how to handle a write that lost its acknowledgement.

## Development

From a checkout, run `go test ./...` and `go vet ./...`. Tests use scripted
models and local HTTP fixtures. See the [CI checks](.github/workflows/go.yml)
for the platform matrix and the [contribution guide](https://github.com/TokenDanceLab/.github/blob/main/CONTRIBUTING.md)
for submitting changes. Report security issues [privately](https://github.com/TokenDanceLab/.github/blob/main/SECURITY.md).

## License

[Apache License 2.0](LICENSE)
