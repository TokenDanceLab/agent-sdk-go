# Working on the Go SDK

Start with the [quickstart](README.md) and the [turn lifecycle](DESIGN.md).
The [roadmap](ROADMAP.md) lists open product work. The [module](go.mod) sets
the minimum Go version.

## Where a change belongs

- The root package, `agents`, owns one bounded loop for runs and resumptions.
  Keep it usable with just the Go standard library. Test it as a caller
  through `Agent`, `Session`, and `Controls`.
- [providers](providers/) owns wire formats, tool schemas and usage mapping.
  Check each affected protocol with local HTTP fixtures, including streaming.
- [sessionfile](sessionfile/) implements `SessionStore`. The root package owns
  journal semantics. For recovery changes, reopen a real journal and count
  external effects. Preserve the [older cursor fixtures](testdata/).
- The [editor command](cmd/tdagent/) uses [ACP](internal/acp/) and the
  [source tools](internal/gotools/) shared with the terminal example.
  Keep client-specific policy out of the core.

## Verification

Run `go test -count=1 ./...` and `go vet ./...` from the root. For dispatch or
session changes, also run `go test -race ./...`. Use synthetic data and local
fixtures. The [workflow](.github/workflows/go.yml) lists all platform checks.

Keep the [English](README.md) and [Chinese](README.zh-CN.md) quickstarts in
sync. Run `python3 scripts/check_examples.py` to build them in fresh modules.
Use the same tag in all installation commands. After publishing, run
`python3 scripts/check_examples.py --release TAG` to test the public module,
offline examples and command installation without a local replacement.
