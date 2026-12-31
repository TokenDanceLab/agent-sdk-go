# Contributing to TokenDance Agent SDK

Use this guide to scope a change, run local checks and submit a pull request to `agent-sdk-go`.
Start with a concrete task or failure. Check [open issues](https://github.com/TokenDanceLab/agent-sdk-go/issues)
and [design proposals](docs/rfcs/README.md) for related work. Follow the
[community guidelines](https://github.com/TokenDanceLab/.github/blob/main/CONTRIBUTING.md).
Report vulnerabilities [privately](https://github.com/TokenDanceLab/.github/blob/main/SECURITY.md).

## Find the contract

- For a released version, use the version selector on the Go reference for
  [agents](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go),
  [providers](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go/providers)
  or [sessionfile](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go/sessionfile).
  [Release notes](https://github.com/TokenDanceLab/agent-sdk-go/releases) cover upgrades.
- For the branch you are changing, read the relevant section of
  [DESIGN.md](DESIGN.md), run `go doc` on the affected symbol and check
  its callers. For example, try `go doc Result` and `go test -v -run '^ExampleResult$' .`.
- The [roadmap](ROADMAP.md) lists open product goals. Discuss changes to
  public contracts, journal compatibility or authority in an [RFC](docs/rfcs/README.md).
  Send focused fixes, tests and documentation directly as pull requests to `main`.

## Make a change

Keep one problem per PR. Describe the inputs, expected outcome and failure
path before changing control flow. Prefer minimal data shapes and explicit
state enums over scattered boolean flags. For bug fixes, add a regression test
that fails without the fix and passes with it. Remove dead code, internal
compatibility shims and obsolete docs in the affected path, while preserving
exported Go API compatibility and older journal cursors in [testdata](testdata/).
Keep the root package usable with the Go standard library alone.

Update exported Go comments, examples and the relevant design section in the
same PR as the behavior. Keep the English and Chinese guides aligned. When
implementing an RFC, follow the [completion steps](docs/rfcs/README.md#finish-an-rfc).

## Verify locally

Use the Go toolchain in [go.mod](go.mod) and Python 3. Run from the repository
root. Dependency downloads need network access on a fresh machine. Use
scripted models, temporary directories and local HTTP servers for execution.
Never point the tests at a live model service.

```sh
gofmt -l .
go mod tidy -diff
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
root=$(go env GOROOT)
cache=$(mktemp -d)
GOROOT="$root" GOPROXY=off GOMODCACHE="$cache" "$root/bin/go" test -mod=readonly -count=1 .
rmdir "$cache"
python3 scripts/check_examples.py
python3 scripts/check_public_hygiene.py
```

`gofmt` should list no files and `go mod tidy -diff` should show no diff.
The empty module cache isolates the core test. Use a POSIX shell for that
command. The example check runs the two quickstart programs
in separate Go modules against a loopback Responses endpoint. The hygiene
check covers relative links, guide version pins, RFC header and index status
alignment, duplicate agent instruction files and common local paths.
Review the full diff for private data before publishing. See the
[Go workflow](.github/workflows/go.yml) for platform and dependency checks.

## Submit a pull request

Explain how a reviewer can observe the change. Include the commands you ran,
what passed, and any failures, skipped checks or missing platforms. Link the
relevant issue or RFC and describe compatibility effects where applicable.

If you use an AI assistant, give it [AGENTS.md](AGENTS.md) and the relevant
contract. The [documentation index](llms.txt) points to executable examples.
Describe what the assistant contributed and what you verified independently.
You are responsible for the submitted code, tests and factual claims.
Keep credentials, private infrastructure, local paths and raw logs out of
commits and PRs.

## Check a release

Before tagging, match the candidate commit to the platform checks and
review migration notes for API or journal changes. After publication, run
`python3 scripts/check_examples.py --release TAG` with the exact published
tag. It checks the resolved module without a local replacement, runs both
guides and the offline examples, and verifies the installed `tdagent` build
metadata. Record the tag, commit and results with the release. Keep release
numbers and upgrade notes in [Releases](https://github.com/TokenDanceLab/agent-sdk-go/releases).
