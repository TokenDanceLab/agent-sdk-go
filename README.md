# TokenDance Agent SDK for Go

[简体中文](README.zh-CN.md) · [Design](DESIGN.md) · [Roadmap](ROADMAP.md)

Run a model and tools inside a Go application. The SDK uses only the standard
library. You supply a model and choose which actions the application can take.

**What if a tool saves a file and then loses the reply?** The run stops. The
result includes earlier receipts and identifies the call to investigate.
Your application can check the destination before it decides to retry.

## Try it offline

With Go 1.23 or later, run these commands from the repository root.

```sh
go run ./examples/lookup
go test -v -run '^TestApprovedWrite$' .
```

The [stock example](examples/lookup/main.go) prints `paper in stock: 24`
using a scripted model. The [write tests](approval_test.go) use real files
in temporary directories. They cover approval, denial, cancellation and a
lost reply. Both commands run without a network connection or an account.

## Connect a model

The [live example](examples/live/main.go) asks a model to look up a stock
count. Use a Chat Completions endpoint that supports function calls. For
a local server on port 8080, set its served model name and run either mode.

```sh
export AGENT_BASE_URL=http://127.0.0.1:8080/v1
export AGENT_MODEL=your-model
go run ./examples/live
go run ./examples/live -stream
```

For a hosted endpoint, use HTTPS and supply `AGENT_API_KEY` through your
secret manager. The example sends a sample prompt, a tool definition, and
the lookup result to the configured endpoint. Provider charges may apply.
A successful lookup normally takes two model requests and one tool call.
The example reports an error if the model skips the lookup or returns the
wrong item.

## Embed a turn

The root package is `agents`. In an application that already supplies
`model` and `lookup`, one run looks like this.

```go
a := agents.Agent{Model: model, Execute: lookup, MaxSteps: 4}
result, err := a.Run(ctx, "paper")
if err != nil {
    // Inspect result.Unconfirmed and result.Receipts before any retry.
    return err
}
fmt.Println(result.Text)
```

See the [complete Go examples](example_test.go) and the
[HTTP adapter example](chatcompletions/example_test.go). To try a local
checkout from a separate Go module, substitute the path to your copy.

```sh
go mod edit -replace=github.com/TokenDanceLab/agent-sdk-go=../agent-sdk-go
go get github.com/TokenDanceLab/agent-sdk-go@v0.0.0
```

`Model` returns text or one tool request at a time. `Execute` decides whether
to act. Omit it to deny all calls. `MaxSteps` counts model decisions,
including the answer, and defaults to eight. Cancellation is cooperative.

### Handling failures

| Observation | Next action |
| --- | --- |
| `err == nil` | Read `result.Text` and the confirmed receipts. |
| `result.Unconfirmed != nil` | Look up that operation at its destination before retrying. |
| Other error | Check earlier receipts. A cancelled run may already have completed a write. |

A run keeps its history in memory. Duplicate call IDs are rejected within
that run only. For durable writes, use a host-owned operation ID and keep
a durable record. [Design and constraints](DESIGN.md) covers the model
protocol, permissions, and cancellation.

## Development

```sh
go test ./...
go vet ./...
go test -race ./...
go test -run '^$' -bench BenchmarkRun -benchmem .
```

The benchmark measures loop overhead with scripted decisions and no I/O.
For a change in behavior, include a reproducible test using the exported
interface. Keep prompts, keys, endpoint details and customer data out of
issues, logs and test fixtures. Report vulnerabilities privately through
the repository's Security tab or the organization's
[security policy](https://github.com/TokenDanceLab/.github/blob/main/SECURITY.md).

The interface is experimental and may change before v1. Use a maintained Go
toolchain for deployment. The minimum version is a compatibility target.

[Apache License 2.0](LICENSE)
