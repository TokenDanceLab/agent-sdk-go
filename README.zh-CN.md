# TokenDance Agent SDK for Go

[English](README.md) · [设计说明](DESIGN.md) · [路线图](ROADMAP.md)

用 Go 构建能调用工具的智能体。用户中途改口时，可以跳过还没开始的步骤，已完成的操作都有回执可查。

核心包 `agents` 只依赖 Go 标准库。可选的 `providers` 包通过官方 Go 客户端接入 OpenAI 和 Anthropic。

## 试试中途改变计划

用 Go 1.27.5 或更高版本，在空目录里试用 [v0.1.0](https://github.com/TokenDanceLab/agent-sdk-go/releases/tag/v0.1.0)。首次运行时 Go 会下载 SDK。示例使用预设流程，无需模型或 API 密钥。

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/steer@v0.1.0
```

在这个[示例](examples/steer/main.go)里，用户先让智能体保存并发布草稿，保存后又说“草稿先别发布”。程序会检查临时目录，确认只留下草稿，再处理排队的总结请求。输出中的 `tool_skipped publish` 表示发布操作已跳过。

```text
1 model_started
1 tool_requested save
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

## 在项目里安装

在已有 Go 模块中运行以下命令。如果从空目录开始，先执行 `go mod init example.com/stock`。

```sh
go get github.com/TokenDanceLab/agent-sdk-go@v0.1.0
go run github.com/TokenDanceLab/agent-sdk-go/examples/lookup
```

[库存查询](examples/lookup/main.go)会输出 `paper in stock: 24`。上面的命令使用 [v0.1.0 的公开接口](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go@v0.1.0)。该版本按请求顺序逐个执行工具调用。仓库里的源码示例随 `main` 更新。

## 嵌入应用

导入 `github.com/TokenDanceLab/agent-sdk-go`，包名为 `agents`。应用提供两个函数。`Model` 返回文本或一批工具请求，`Execute` 核对权限并决定是否执行。未提供执行器时，所有工具调用默认拒绝。

```go
a := agents.Agent{Model: model, Execute: lookup, MaxSteps: 4}
result, err := a.Run(ctx, "paper")
if err != nil {
    // 重试前检查已确认的回执和所有未确认的调用。
    return err
}
fmt.Println(result.Text)
```

完整用法见[可执行示例](example_test.go)。所有工具请求都通过 `Step.Calls` 提交，单个调用也放入列表。`MaxSteps` 限制模型决策次数，默认为 8。`MaxCalls` 限制整次运行接纳的工具请求总数，默认为 32。

## 控制正在执行的任务

用 `RunWith` 为本次运行提供输入通道和事件回调。队列由应用持有。建议使用带缓冲的通道，回调应尽快返回。

```go
controls := agents.Controls{
    Steer:    corrections,
    FollowUp: nextTasks,
    OnEvent:  func(e agents.Event) { fmt.Println(e.Step, e.Kind) },
}
result, err := a.RunWith(ctx, prompt, controls)
```

- **纠正方向**时，向 `Steer` 发送新要求。尚未开始的调用会跳过，已经执行的工具仍可完成并留下回执。
- **追加任务**时，向 `FollowUp` 发送请求。当前任务自然作答且还有模型步数时才会取出，未消费的请求留在应用队列里。
- **取消**时，取消本次运行的上下文。重试写入前检查 `result.Unconfirmed`。执行状态只保存在内存里，进程退出后无法恢复。

事件顺序、调用 ID 和取消语义见[设计说明](DESIGN.md)。

## 同时查询两项库存

此示例需要包含并发读取功能的源码。已发布的 `v0.1.0` 只支持串行执行。

纸张和墨水的库存可以同时查。如果同一批里还有预留库存的操作，就应该按顺序执行。应用可以这样声明哪些查询相互独立。

```go
a.MaxParallelReads = 2
a.IsIndependentRead = func(c agents.Call) bool { return c.Name == "stock" }
```

默认串行执行。只有同一批里的所有调用都符合条件，SDK 才会并发读取。执行器必须支持并发，并在每次调用时检查权限。即使第二个查询先完成，回执也会按请求顺序排列。

多项读取同时失败时，成功的回执仍会保留。请检查 `result.Unconfirmed` 和 `result.AdditionalUnconfirmed` 中列出的所有未确认调用。

[HTTP 示例](examples/parallel/main.go)向本机测试服务发起两次请求。基准测试给每次请求额外加了 10 毫秒的模拟延迟。

```sh
go run ./examples/parallel
go test -run '^$' -bench BenchmarkStockHTTP ./examples/parallel
```

## 选择协议

通过 `providers.Config.Protocol` 明确指定协议。适配器只向指定端点发送请求，不会切换到另一种协议重试工具操作。

| 协议 | Go 常量 | 示例参数 | 端点 |
| --- | --- | --- | --- |
| Chat Completions | `providers.ChatCompletions` | `chat` | `/v1/chat/completions` |
| OpenAI Responses | `providers.Responses` | `responses` | `/v1/responses` |
| Anthropic Messages | `providers.Messages` | `messages` | `/v1/messages` |

三种协议都支持流式文本和工具调用。默认每步最多接受一个工具请求。将 `providers.Config.AllowMultipleCalls` 设为 `true` 后，模型可以在同一步提出多个请求，是否并发由应用单独决定。

[适配器示例](providers/example_test.go) 使用固定的 HTTP 测试响应。[在线示例](examples/live/main.go) 会把示例问题、工具定义和查询结果发给远端模型，可能产生费用。

运行前，将 `AGENT_BASE_URL` 设为可信的 HTTPS 地址，包含 `/v1` 前缀。将 `AGENT_MODEL` 设为服务提供的模型名，通过密钥管理工具提供 `AGENT_API_KEY`。选择与端点匹配的协议，在仓库根目录运行示例。

```sh
go run ./examples/live -protocol responses -stream
```

示例分别统计模型请求和已确认的工具调用。流式文本仅供预览，最终答案以成功返回的结果为准。

## 参与开发

在仓库根目录运行草稿示例和[文件测试](approval_test.go)。测试演示了写入后丢失回执的情况，以及重试前该核对哪次操作。

```sh
go run ./examples/steer
go test -v -run '^TestApprovedWrite$' .
```

如果正在开发 SDK，想让另一个项目试用同级目录中的源码，可以在该项目的 Go 模块里设置本地替换。这里的占位版本由本地路径解析。

```sh
go mod edit -replace=github.com/TokenDanceLab/agent-sdk-go=../agent-sdk-go
go get github.com/TokenDanceLab/agent-sdk-go@v0.0.0
```

在本仓库根目录运行以下检查。首次运行时 Go 可能需要下载依赖。所有测试都使用预设数据，不调用模型服务。

```sh
go test ./...
go vet ./...
go test -race ./...
go test -run '^$' -bench BenchmarkRun -benchmem .
```

基准只测执行循环开销，不包含网络和磁盘访问。修改行为时，请通过公开接口补充测试。请勿在问题、日志和测试数据中放入密钥、私人对话或客户数据。发现安全问题请通过[组织安全政策](https://github.com/TokenDanceLab/.github/blob/main/SECURITY.md)中的渠道私下报告。

目前接口处于实验阶段，v1 之前可能调整。

## 许可

本项目采用 [Apache License 2.0](LICENSE)。
