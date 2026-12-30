# TokenDance Agent SDK for Go

[简体中文](README.zh-CN.md) · [Design](DESIGN.md) · [Roadmap](ROADMAP.md)

Run tools, change course mid-task, and see which actions took effect.
The `agents` package uses only the Go standard library. The optional
`providers` package connects the same loop to OpenAI and Anthropic
through their official Go clients.

## Try a change of plan

Use Go 1.27.5 or newer. From the repository root, run the
[offline example](examples/steer/main.go).

```sh
go run ./examples/steer
```

The planner proposes saving a draft and publishing it. After the save, the
host sends “Keep the draft private.” The example checks the files in a
temporary directory and handles a queued request for a summary. Look for
these events in the output.

```text
1 tool_confirmed save
1 steered
1 tool_skipped publish
2 model_started
2 answered
2 followed_up
3 model_started
3 answered
3 run_finished completed
Draft saved. The draft is private.
```

This example needs no model or API key. To see what happens when a write
succeeds but its reply is lost, run the [file tests](approval_test.go).
The result preserves earlier receipts and identifies the uncertain call.

```sh
go test -v -run '^TestApprovedWrite$' .
```

## Embed a turn

Import `github.com/TokenDanceLab/agent-sdk-go` as `agents`. Your application
supplies two functions. `Model` returns text or a batch of calls. `Execute`
checks permission and performs the operation. Leave it unset to deny all
tools.

```go
a := agents.Agent{Model: model, Execute: lookup, MaxSteps: 4}
result, err := a.Run(ctx, "paper")
if err != nil {
    // Check receipts and all unconfirmed calls before retrying.
    return err
}
fmt.Println(result.Text)
```

See the [runnable examples](example_test.go) and [stock lookup](examples/lookup/main.go).
New code supplies tool requests as `Step.Calls`, including a batch of one.
`MaxSteps` limits model decisions and defaults to eight. `MaxCalls` limits
admitted calls across the run and defaults to 32.

## Control a running task

Use `RunWith` to supply input channels and an event observer per run.
The host owns the queues. Use buffered channels and keep the callback short.

```go
controls := agents.Controls{
    Steer:    corrections,
    FollowUp: nextTasks,
    OnEvent:  func(e agents.Event) { fmt.Println(e.Step, e.Kind) },
}
result, err := a.RunWith(ctx, prompt, controls)
```

- **Steer** changes the next decision and skips pending calls. A tool
  already executing can finish and return its receipt.
- **FollowUp** waits for an answer and a spare model step. Unconsumed
  requests stay in the host queue.
- **Cancel** through the run context. Check `result.Unconfirmed` before
  retrying a write. Progress stays in memory and cannot survive a restart.

[Design](DESIGN.md) covers event order, call IDs and cancellation.

## Read two sources at once

Two stock checks can overlap. A stock check followed by a reservation
should run in order. The application makes that choice.

```go
a.MaxParallelReads = 2
a.IsIndependentRead = func(c agents.Call) bool { return c.Name == "stock" }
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

## Choose a protocol

Set `providers.Config.Protocol` explicitly. The adapter sends each request
to one endpoint. It never retries a tool call on another protocol.

| Protocol | Go constant | Example flag | Endpoint |
| --- | --- | --- | --- |
| Chat Completions | `providers.ChatCompletions` | `chat` | `/v1/chat/completions` |
| OpenAI Responses | `providers.Responses` | `responses` | `/v1/responses` |
| Anthropic Messages | `providers.Messages` | `messages` | `/v1/messages` |

All three support streaming and tool calls. Set
`providers.Config.AllowMultipleCalls` to `true` to accept multiple tools
in one decision. By default each decision may contain at most one call.
The adapter setting alone keeps execution serial.
The [adapter example](providers/example_test.go) uses an HTTP test fixture.
The [live example](examples/live/main.go) sends a sample stock question,
tool schema and lookup result to a hosted model. It can incur charges.

To run it, set `AGENT_BASE_URL` to a trusted HTTPS base URL including
`/v1` and `AGENT_MODEL` to the served model name. Supply `AGENT_API_KEY`
through your secret manager. Choose **one** matching protocol.

```sh
go run ./examples/live -protocol responses -stream
```

The example reports model requests and confirmed tool calls separately.
Only a successful return confirms the final answer. Streamed fragments
are provisional.

## Development

To try a sibling checkout, run these commands inside the consuming Go
module. The local replacement resolves the placeholder version.

```sh
go mod edit -replace=github.com/TokenDanceLab/agent-sdk-go=../agent-sdk-go
go get github.com/TokenDanceLab/agent-sdk-go@v0.0.0
```

Run the following checks from this repository. Go may download dependencies
on the first run. The tests use fixtures and never contact a model provider.

```sh
go test ./...
go vet ./...
go test -race ./...
go test -run '^$' -bench BenchmarkRun -benchmem .
```

The benchmark isolates the loop from network and disk I/O. For behavior
changes, add a test using the exported interface. Keep credentials, private
prompts and customer data out of issues, logs and fixtures. Report security
concerns privately through the [organization's security policy](https://github.com/TokenDanceLab/.github/blob/main/SECURITY.md).

The interface is experimental and may change before v1. [Apache License 2.0](LICENSE).
