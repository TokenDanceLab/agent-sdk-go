# TokenDance Agent SDK for Go

[简体中文](README.zh-CN.md) · [Go reference](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go@v0.1.0) · [Examples](examples/) · [Design](DESIGN.md) · [Roadmap](ROADMAP.md)

Build AI agents in Go with OpenAI, Anthropic, or your own model client.
Give an agent access to your Go functions and a single call to `Run`
can handle several rounds of tool use.

```go
agent := agents.Agent{Model: model, Execute: lookup}
result, err := agent.Run(context.Background(), "Can we ship 30 packs of paper?")
if err != nil {
    log.Fatal(err)
}
fmt.Println(result.Text)
```

The model picks the item to check. The SDK calls `lookup` and sends
the inventory count back to the model so it can answer the question.

> **Tool call** `stock({"item":"paper"})` → `24`
>
> **Example answer** We can ship 24 packs now. We need 6 more to fill the order.

## Build the inventory agent

Use Go 1.27.5 or newer. In a new directory, initialize a module and install
[the SDK](https://github.com/TokenDanceLab/agent-sdk-go/releases/tag/v0.1.0)
with its model adapters. In an existing module, skip the first line.

```sh
go mod init example.com/stock
go get github.com/TokenDanceLab/agent-sdk-go/providers@v0.1.0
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
	"encoding/json"
	"fmt"
	"log"
	"os"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

func main() {
	model, err := providers.New(providers.Config{
		Protocol:     providers.Responses,
		BaseURL:      os.Getenv("AGENT_BASE_URL"),
		Model:        os.Getenv("AGENT_MODEL"),
		Instructions: "Check stock before answering. Report any shortage.",
		Tools: []providers.Tool{{
			Name:        "stock",
			Description: "Look up the number of packs available for an item.",
			Parameters: json.RawMessage(`{
				"type": "object",
				"properties": {"item": {"type": "string", "enum": ["paper", "ink"]}},
				"required": ["item"],
				"additionalProperties": false
			}`),
		}},
	}, os.Getenv("AGENT_API_KEY"))
	if err != nil {
		log.Fatal(err)
	}

	agent := agents.Agent{Model: model, Execute: lookup}
	result, err := agent.Run(context.Background(), "Can we ship 30 packs of paper?")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(result.Text)
}

func lookup(_ context.Context, call agents.Call) (string, error) {
	var args map[string]string
	if call.Name != "stock" || json.Unmarshal([]byte(call.Input), &args) != nil || len(args) != 1 {
		return "", agents.ErrDenied
	}
	stock := map[string]string{"paper": "24", "ink": "6"}
	count, ok := stock[args["item"]]
	if !ok {
		return "", agents.ErrDenied
	}
	return count, nil
}
```

</details>

Save the program as `main.go` and run `go run .`. Try changing the paper
count from 24 to 36 and running it again. To connect your inventory
service, replace the map in `lookup` with a query.

**Try it without a key.** The [offline lookup](examples/lookup/main.go)
uses a scripted model and prints `paper in stock: 24`.

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/lookup@v0.1.0
```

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
uses the environment variables above to ask for the paper count.

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/live@v0.1.0 -protocol responses -stream
```

Already have a model client? The [core package](example_test.go) uses
only the Go standard library. Supply an `agents.Model` function that
returns an answer or a list of tool calls.

```sh
go get github.com/TokenDanceLab/agent-sdk-go@v0.1.0
```

## Change course during a run

A user asks to save and publish a draft, then decides to keep it private.
With `RunWith`, the application can send a correction between tool calls.
The agent keeps the saved draft and skips publication.

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/steer@v0.1.0
```

The [offline example](examples/steer/main.go) uses `Steer` to change the
current task and `FollowUp` to request a summary after the answer.
`OnEvent` reports progress. Cancel the run through its context.

## Read two sources at once

This example requires a source checkout with parallel reads. The published
`v0.1.0` API runs calls serially.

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

The [HTTP example](examples/parallel/main.go) makes two requests to a
loopback server. The benchmark adds 10 ms of simulated latency per request.

```sh
go run ./examples/parallel
go test -run '^$' -bench BenchmarkStockHTTP ./examples/parallel
```

## Further reading

- [How the loop works](DESIGN.md) covers tool permissions, step limits and cancellation.
- [Provider example](providers/example_test.go) shows how to test with a local HTTP fixture.
- [File tests](approval_test.go) show how to handle a write that lost its acknowledgement.

<details>
<summary>Contributing and local development</summary>

Run the following checks from the repository root. The tests use fixtures and do not call model providers.

```sh
go test ./...
go vet ./...
go test -race ./...
go test -run '^$' -bench BenchmarkRun -benchmem .
```

To try a local SDK checkout in a sibling Go module, run these commands in the consuming project.

```sh
go mod edit -replace=github.com/TokenDanceLab/agent-sdk-go=../agent-sdk-go
go get github.com/TokenDanceLab/agent-sdk-go@v0.0.0
```

Test new behavior through the exported API. Use synthetic data in issues and fixtures. Report security concerns privately through the [organization's security policy](https://github.com/TokenDanceLab/.github/blob/main/SECURITY.md).

</details>

## License

[Apache License 2.0](LICENSE)
