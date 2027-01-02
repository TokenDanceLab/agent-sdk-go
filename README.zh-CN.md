# TokenDance Agent SDK for Go

[English](README.md) · [快速上手](docs/quickstart.zh-CN.md) · [Go API 参考](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go) · [设计说明](DESIGN.md) · [RFC](docs/rfcs/README.md) · [贡献指南](CONTRIBUTING.md) · [发行说明](https://github.com/TokenDanceLab/agent-sdk-go/releases)

用 Go 构建能在中断后继续工作的智能体。你可以在执行途中调整方向，也可以把任务转交给其他智能体。后端服务和命令行工具可以直接嵌入 SDK，也可以使用基于本 SDK 构建的独立编码 CLI 与 [ACP](https://agentclientprotocol.com/) 服务端 [TokenDance Code](https://github.com/TokenDanceLab/tokendance-code)。

我们希望，即使一项工作持续几天、跨越多个应用，你也能随时接手。打开任务，就能看清最初的要求、哪些操作已经生效，以及接下来还有哪些决定需要你做。

## 分层定位

| 层级 | 项目 | 定位 |
| --- | --- | --- |
| L0 | TokenDance Agent SDK（本仓库） | 可嵌入 Go 服务、CLI 与编码智能体的有界、可恢复执行循环 SDK。 |
| L1 | [TokenDance Code](https://github.com/TokenDanceLab/tokendance-code) | 官方第一方独立 Coding CLI 与 ACP 服务端（命令 `tokendance`），基于本 SDK 构建。 |
| L2 | [AgentHub](https://github.com/TokenDanceLab/agenthub) | 开源多 Agent 编排工作台，通过 `tokendance acp` 接入第一方编码引擎，并与 Claude Code、Codex、DeepSeek、Antigravity、Pi 并列协作。 |

## 试一次中断恢复

预订成功后，客户端没收到回复。这个[恢复示例](examples/recovery/main.go)会重新打开会话，到写入位置核对原始记录，再完成任务。整个过程只写入一次。装好 Go 就能在本地运行，无需 API 密钥。

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/recovery@latest
```

## 在应用里使用智能体

在 Go 模块中添加 SDK。[快速上手](docs/quickstart.zh-CN.md)提供完整程序，演示如何把 Go 函数注册为工具。

```sh
go get github.com/TokenDanceLab/agent-sdk-go
```

- [`agents`](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go) 只依赖 Go 标准库，在指定的步数和调用次数内驱动模型和工具。你可以[中途纠正指令](examples/steer/main.go)，也可以[转交任务](examples/handoff/main.go)，让接手方用获准的提示词和剩余额度继续工作。
- [`providers`](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go/providers) 把带类型的 Go 函数接入 OpenAI Responses、Chat Completions 和 Anthropic Messages。你也可以[接入自己的模型](example_test.go)。
- [`sessionfile`](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go/sessionfile) 在本地保存会话日志。要使用应用自己的数据库，可以实现 [`SessionStore`](DESIGN.md#durable-execution)。应用负责工具授权，操作结果不明时向实际执行的服务核对。

审批、流式输出和模型请求恢复的接入方法见[应用集成指南](examples/host/README.md)。

## 在终端里读代码

[终端演示](docs/quickstart.zh-CN.md#在终端里读代码)展示了智能体如何在示例项目中找到函数、阅读源码并检查格式。

## 在编辑器中使用

推荐使用基于本 SDK 构建的官方第一方独立 CLI 与 ACP 服务端 [TokenDance Code](https://github.com/TokenDanceLab/tokendance-code)（`tokendance acp`）。

轻量参考实现 [`cmd/tdagent`](cmd/tdagent/README.md) 在本仓保持冻结，以兼容现有接入，直至 TokenDance Code 发布首个正式版本：

```sh
go install github.com/TokenDanceLab/agent-sdk-go/cmd/tdagent@latest
```

让编辑器启动 `tdagent acp --offline`，即可在本地检查协议通信。接入模型后，智能体可以搜索和阅读 Go 源码。[编辑器接入指南](cmd/tdagent/README.md)介绍了如何保存对话，以及如何在新建 Go 文件前审阅源代码。

## 参与设计

[设计说明](DESIGN.md)记录一次任务如何执行。[路线图](ROADMAP.md)列出后续方向，具体方案可以在 [RFC](docs/rfcs/README.md) 中讨论。

[贡献指南](CONTRIBUTING.md) · [智能体协作指南](AGENTS.md) · [文档索引](llms.txt) · [安全报告](https://github.com/TokenDanceLab/.github/blob/main/SECURITY.md) · [Apache 2.0](LICENSE)
