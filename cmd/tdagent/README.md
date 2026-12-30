# tdagent

Install with Go 1.27.5 or newer.

```sh
go install github.com/TokenDanceLab/agent-sdk-go/cmd/tdagent@v0.4.0
```

Alternatively, build from the repository root and configure an [Agent Client Protocol](https://agentclientprotocol.com/protocol/initialization)
client to launch the executable with arguments `acp` and `--offline`.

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
There are no writes, shell commands or MCP servers. Resource links are
passed as text references and never fetched.

Sessions live in memory and accept one prompt at a time per session.
Closing stdin cancels active work and ends the process. `loadSession` is
false. To run the subprocess and loopback tests, use `go test ./cmd/tdagent`.
