# tdagent

Use this guide to run `tdagent` as an ACP stdio server from an editor, persist
conversation transcripts or enable reviewed Go file creation.

Install with the Go version in [go.mod](../../go.mod) or newer.

```sh
go install github.com/TokenDanceLab/agent-sdk-go/cmd/tdagent@latest
```

Set the executable to `tdagent` and the arguments to `acp` and `--offline` in
your [Agent Client Protocol](https://agentclientprotocol.com/protocol/v1/initialization)
client. If the editor cannot find it, use the full path in `go env GOBIN`
or, when that is empty, the `bin` directory under `go env GOPATH`.

To build and start a local copy from the repository root, run

```sh
go build -o tdagent ./cmd/tdagent
./tdagent acp --offline
```

Keep stdin open during a turn. Each line on stdin and stdout is one UTF-8
JSON-RPC 2.0 message. Diagnostics go to stderr. For a smoke test, send
these requests one at a time. Replace the example directory with an existing
absolute directory and `SESSION_ID` with the ID from the second response.

```jsonl
{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{}}}
{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/path/to/project","mcpServers":[]}}
{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"SESSION_ID","prompt":[{"type":"text","text":"hello"}]}}
```

The offline model runs through the same SDK loop and streams `Offline: `
and `hello` as two `agent_message_chunk` updates, then returns `end_turn`.
It never contacts a provider or invokes tools. To cancel, send the following
notification after the first chunk. Request 3 then returns `cancelled`.

```jsonl
{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"SESSION_ID"}}
```

## Use a provider

Run `tdagent acp` for Responses. Use `--protocol chat` for Chat Completions
or `--protocol messages` for Messages. Initialization and session creation
need no credentials. At prompt time the command reads `AGENT_BASE_URL`
(including `/v1`), `AGENT_MODEL` and `AGENT_API_KEY` (empty for an anonymous
endpoint). Choose a trusted streaming endpoint with tool support.

The provider receives the prompt, prior successful exchanges in this session
and requested tool results. Share only directories suitable for that provider.
The tools can search and read small Go files under the session directory.
They exclude dot-prefixed paths, symlinks, `vendor` and `node_modules`.
Project access is read-only by default. The command has no shell tools or
MCP servers. Resource links are passed as text references and never fetched.

## Reopen a conversation

By default, history lives in memory until the process exits. To keep a
conversation across restarts, create a private directory outside the project
and configure the client to pass its absolute path to `--session-dir`.
For a local trial on Linux or macOS, run both processes with the same path.

```sh
sessions="$(mktemp -d)"
tdagent acp --offline --session-dir "$sessions"
```

On Windows, use a directory in your private user profile with access
restricted to your account. On Unix, the directory must belong to the
current user and grant no group or other access. Use a local filesystem
that supplies stable file IDs and creation times.

1. Send the three requests above. Save the session ID and wait for
   `end_turn`. Close stdin to release the file.
2. Restart the command with the same options and send `initialize`.
3. Use one of the following [ACP requests](https://agentclientprotocol.com/protocol/v1/session-setup)
   with the original project directory and ID. Wait for the response before
   sending a new prompt.

**Rebuild the editor transcript** with `session/load`. The agent sends the
completed questions, answers and tool status updates before it replies.

```jsonl
{"jsonrpc":"2.0","id":2,"method":"session/load","params":{"sessionId":"SESSION_ID","cwd":"/path/to/project","mcpServers":[]}}
```

**Keep an existing transcript** with `session/resume`. The agent restores
the same context without sending old messages to the client.

```jsonl
{"jsonrpc":"2.0","id":2,"method":"session/resume","params":{"sessionId":"SESSION_ID","cwd":"/path/to/project","mcpServers":[]}}
```

Neither operation contacts a model. Each enabled process advertises
`loadSession` and `sessionCapabilities.resume`. Each session accepts one
prompt at a time and stays locked until the process exits. Closing stdin
cancels active work. An interrupted or failed turn is excluded from history.

### What stays on disk

Each file contains the completed conversation and tool status information in
plaintext. A question or answer may itself include sensitive code. The adapter
does not save separate copies of tool arguments, file results, endpoint URLs
or credentials. Keep these files private, outside version control.

Reopening requires the same local user, storage path, project path and
directory identity. Use the same offline or online mode. Online sessions also require
the same protocol, endpoint and model. A moved or replaced project requires a
new session. Use separate directories for different accounts on one service.
The API key is never used as a session identifier.

From the repository root, run `go test -count=1 ./cmd/tdagent` for the subprocess
and local HTTP tests.

## Review a new Go file

To let the model propose a file, supply a [private session directory](#reopen-a-conversation)
and enable creation explicitly. Use a client that supports
[ACP permission requests and diffs](https://agentclientprotocol.com/protocol/v1/tool-calls).

```sh
tdagent acp --session-dir "$sessions" --allow-create
```

Ask for a new file such as `sample.go`. The client receives the resolved
absolute path and the complete proposed source. It may grant or reject this
specific operation according to its permission settings. Each request needs
a new decision. The agent waits at most two minutes.

The `create_go_file` tool accepts up to 32 KiB of UTF-8 source. Use an ASCII
letter followed by letters, numbers or underscores and the suffix `.go`.
Only a new file in the project root is allowed. Existing files and subdirectories
are outside the tool's scope. Creation is unavailable with `--offline`.

After approval, the command stages the proposed bytes in the project and
publishes the new name with a hard link. Use a local filesystem with hard-link
support. Cancellation stops a pending approval. It cannot undo a completed
write. A process crash can leave a hidden `.tdagent-*` staging file.

A separate receipt in the private database records the last operation's ID,
file name, identity and content digest. On `session/load` or `session/resume`,
inspect `_meta["tokendancelab.com/lastCreate"]` when present. A matching
destination can confirm a write even if the process exited before reporting
success. `unknown` blocks additional writes in that session. Inspect the
destination before deciding how to continue. Reopening never retries a write.

To try the approval flows with a local HTTP fixture, run
`go test -v -run TestCreatePermission ./cmd/tdagent` from the repository root.
