# Quickstart

[简体中文](quickstart.zh-CN.md) · [Overview](../README.md) · [Go reference](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go) · [Examples](../examples/)

Follow this guide to run your first Go tool agent, try multi-turn sessions
and test the terminal demo locally. Use the Go version in [go.mod](../go.mod) or newer. The first run downloads
modules. The [lookup example](../examples/lookup/main.go) uses a scripted
model and a real Go function. It prints `paper in stock: 24` without an API key.

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/lookup@latest
```

## Give a model a Go tool

In an empty directory, create a module and add the model adapters.
Skip the first command if you already have a module.

```sh
go mod init example.com/stock
go get github.com/TokenDanceLab/agent-sdk-go/providers
```

Save this program as `main.go`. `providers.Func` derives the tool schema
from `Product`. The handler looks up stock and rejects unknown products.
The program checks that the model called the tool before displaying its answer.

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
	if len(result.Receipts) == 0 {
		log.Fatal("model did not check stock")
	}
	fmt.Println(result.Text)
}
```

Set `AGENT_BASE_URL` to your provider's HTTPS base URL including `/v1`,
`AGENT_MODEL` to a tool-capable model and `AGENT_API_KEY` to its key. Run
`go run .` to contact the provider. Charges may apply. With 24 packs on
hand, an order of 30 is short by 6. The model chooses how to phrase that.

To try the same interaction without a provider account, run the
[local HTTP example](../providers/example_newagent_test.go) from the SDK
repository root with `go test -v -run '^ExampleNewAgent$' ./providers`.

## Choose a protocol

The [providers package](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go/providers)
uses the official OpenAI and Anthropic Go clients. Set `Config.Protocol` in
Go or pass `-protocol` to the [live example](../examples/live/main.go).

| Protocol | Go constant | Example flag | Endpoint |
| --- | --- | --- | --- |
| Chat Completions | `providers.ChatCompletions` | `chat` | `/v1/chat/completions` |
| OpenAI Responses | `providers.Responses` | `responses` | `/v1/responses` |
| Anthropic Messages | `providers.Messages` | `messages` | `/v1/messages` |

The live example uses the same environment. The `-stream` flag sets
`Config.OnText` to display provisional text as it arrives.

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/live@latest -protocol responses -stream
```

If you have a model client, supply an [`agents.Model` callback](../example_test.go).
To reuse groups of tools, register them with `Catalog.With` and pass the
functions returned by `Catalog.Select` to `NewAgent`. Selection order is
preserved. See the [catalog API](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go/providers#Catalog).

## Keep context across turns

Use a zero-value `agents.Session` for in-memory conversations. Call
`chat.Run(ctx, agent, prompt)` and save `chat.Head()` after a successful
turn. To explore another answer, call `chat.Checkout(id)` with the saved ID
and start a new turn. Finish or discard any pending turn first.
`chat.Context()` returns the selected history. `chat.Entries()` includes
all branches. [Compaction](../DESIGN.md#session-tree-and-context) summarizes
older turns while keeping the originals.

For process recovery, add `sessionfile` and open a journal in a private
directory with [`sessionfile.Open`](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go/sessionfile#Open).
Close it when done. The [recovery example](../examples/recovery/main.go)
verifies a reservation after losing the reply.

```sh
go get github.com/TokenDanceLab/agent-sdk-go/sessionfile
go run github.com/TokenDanceLab/agent-sdk-go/examples/recovery@latest
```

## Control a run

Run these examples without credentials. Each uses scripted decisions.

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/host@latest
go run github.com/TokenDanceLab/agent-sdk-go/examples/handoff@latest
go run github.com/TokenDanceLab/agent-sdk-go/examples/steer@latest
go run github.com/TokenDanceLab/agent-sdk-go/examples/parallel@latest
```

- [Host](../examples/host/README.md) pauses before a reservation, checks
  approval on resume and uses `Session.ResolveModel` to restore a verified reply.
- [Handoff](../examples/handoff/main.go) sends a reviewer an approved prompt
  and skips the pending publication. See [how to read the recipient's results](../DESIGN.md#read-the-recipients-results)
  when the full audit includes earlier agents' receipts.
- [Steer](../examples/steer/main.go) changes course before publication, then
  handles a queued follow-up.
- [Parallel](../examples/parallel/main.go) reads two local HTTP endpoints.
  `AllowMultipleCalls` lets a model request a batch. Set `MaxParallelReads`
  and `IsIndependentRead` separately to opt into concurrent execution.
  Benchmark it from the repository root with
  `go test -run '^$' -bench BenchmarkStockHTTP ./examples/parallel`.

## Explore Go code in the terminal

![The terminal agent finds canShip, reads its source and checks it with gofmt](../examples/code/demo.gif)

The [offline demo](../examples/code/) searches a sample project and checks
the source with `gofmt`. It needs no credentials.

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/code@latest
```

For an interactive session, choose a project you can share with your model
provider. Add `-session` with a private journal path outside the project to
resume across restarts. The default session lives in memory.

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/code@latest -dir . -protocol responses
```

| Command | Action |
| --- | --- |
| `/tree`, `/switch ID` | List entries and continue from a selected node |
| `/compact` | Summarize visible history on the current branch |
| `/model NAME` | Switch models on the same endpoint |
| Ctrl+C, `/resume` | Stop a request and later continue from saved progress |
| `/discard` | Close an interrupted read-only turn |
| `/clear`, `/quit` | Return to the empty root while preserving branches, or exit |

## Connect an ACP editor

Install `tdagent` and follow the [editor guide](../cmd/tdagent/README.md).

```sh
go install github.com/TokenDanceLab/agent-sdk-go/cmd/tdagent@latest
```
