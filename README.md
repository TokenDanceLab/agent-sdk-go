# TokenDance Agent SDK for Go

[简体中文](README.zh-CN.md) · [Design](DESIGN.md) · [Roadmap](ROADMAP.md)

Run a model and tools inside a Go application. The `agents` package uses
the standard library. The optional `providers` package adapts the official
OpenAI and Anthropic Go clients to the same tool loop.

**What if a tool saves a file and then loses the reply?** The run stops.
The result includes earlier receipts and identifies the call to investigate.
Your application can check the destination before deciding whether to retry.

## Start without a model

Use Go 1.27.5 or newer. From the repository root, run these commands.

```sh
go run ./examples/lookup
go test -v -run '^TestApprovedWrite$' .
```

The [stock example](examples/lookup/main.go) prints `paper in stock: 24`
using a scripted decision. The [write tests](approval_test.go) use real
files in temporary directories. Neither command loads a model or needs
provider credentials.

To see two consecutive tool calls and the final answer across all three
protocols, run the [loop test](providers/loop_test.go). It uses HTTP
fixtures and requires no API key.

```sh
go test -run '^TestTwoToolDecisions$' -v ./providers
```

## Embed a turn

Import `github.com/TokenDanceLab/agent-sdk-go` as `agents`. Your application
supplies two functions. `Model` proposes text or one tool call. `Execute`
checks permission and performs the operation. Leave it unset to deny all
tools.

```go
a := agents.Agent{Model: model, Execute: lookup, MaxSteps: 4}
result, err := a.Run(ctx, "paper")
if err != nil {
    // Check result.Unconfirmed and result.Receipts before retrying.
    return err
}
fmt.Println(result.Text)
```

See the [runnable examples](example_test.go) for complete functions.
`MaxSteps` counts model decisions, including the answer, and defaults to
eight. A run keeps its state in memory. Duplicate IDs are rejected within
that run only. [Design](DESIGN.md) explains how to handle cancellation
and uncertain writes.

## Choose a protocol

Set `providers.Config.Protocol` explicitly. The adapter sends each request
to one endpoint. It never retries a tool call on another protocol.

| Protocol | Go constant | Example flag | Endpoint |
| --- | --- | --- | --- |
| Chat Completions | `providers.ChatCompletions` | `chat` | `/v1/chat/completions` |
| OpenAI Responses | `providers.Responses` | `responses` | `/v1/responses` |
| Anthropic Messages | `providers.Messages` | `messages` | `/v1/messages` |

All three support text, streaming text, and one function call per decision.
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
