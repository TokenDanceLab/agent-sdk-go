# TokenDance Agent SDK for Go

Run a model and tools in one Go process. Supply two functions, one to choose
the next step and one to execute an approved call. The package keeps the
receipts in order and returns them even if a later step fails.

Consider a tool that saves a file and then loses its connection. Repeating
the call might overwrite a newer edit. `Agent.Run` stops and returns the
unconfirmed call so the host can check what happened.

## Try it offline

From a checkout with Go 1.23 or later, run the [stock lookup](examples/lookup/main.go).

```sh
go run ./examples/lookup
```

```text
paper in stock: 24
```

The example uses a scripted model and an in-memory catalog. It needs no
account, network access, or credentials. The SDK uses only the Go standard
library.

## Embed a turn

Import `github.com/TokenDanceLab/agent-sdk-go` as `agents`. Supply a model
function and, if the host permits tools, an executor. This excerpt assumes
the functions and context already exist.

```go
a := agents.Agent{Model: plan, Execute: lookup, MaxSteps: 4}
result, err := a.Run(ctx, "paper")
if err != nil {
    // Check result.Unconfirmed before deciding whether another run is safe.
    return err
}
fmt.Println(result.Text)
```

- `Model` sees the prompt and a copy of the confirmed receipts. It returns
  either final text or one tool request.
- `Execute` validates the request and checks permission before acting.
  Leave it unset to deny tool use. Return `agents.ErrDenied` if the host
  refused the request before any effect.
- `MaxSteps` limits model decisions, including the final answer. The default
  is eight. Pass a context with a deadline to limit elapsed time.

Treat model input, tool output, and callback errors as potentially sensitive.
The host controls which data reaches the model and which data it logs.

## Verify failure handling

```sh
go test -v -run '^TestApprovedWrite$' .
go test ./...
go vet ./...
```

The [write tests](approval_test.go) use a temporary directory. In the
lost-reply case, the executor saves the file and then returns an error.
The test checks the file contents, the call ID, and the number of attempts.

Run state lives in memory and disappears on process exit.
The [design](DESIGN.md) explains what the caller owns and how failures are
reported. The [roadmap](ROADMAP.md) lists proposed extensions.

## License

[Apache License 2.0](LICENSE).
