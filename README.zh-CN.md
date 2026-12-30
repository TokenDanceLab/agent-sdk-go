# TokenDance Agent SDK for Go

[English](README.md) · [设计说明](DESIGN.md) · [路线图](ROADMAP.md)

在 Go 应用里运行模型和工具。核心包 `agents` 只使用标准库。需要连接模型时，可选用 `providers` 包，通过 OpenAI 和 Anthropic 官方 Go 客户端接入同一套工具循环。

**工具已保存文件，回执却在途中丢失，怎么办？** SDK 会停止本轮执行，返回此前已确认的回执和结果未明的调用。应用可以先到目标系统核对，再决定是否重试。

## 无需模型即可试用

使用 Go 1.27.5 或更高版本，在仓库根目录运行以下命令。

```sh
go run ./examples/lookup
go test -v -run '^TestApprovedWrite$' .
```

[库存示例](examples/lookup/main.go) 按预设步骤查询库存，输出 `paper in stock: 24`。[写入测试](approval_test.go) 在临时目录中操作真实文件。两条命令都无需加载模型或提供密钥。

想看三种协议如何连续调用两次工具并生成最终答案，可以运行[多轮测试](providers/loop_test.go)。它使用预设的 HTTP 响应，无需 API 密钥。

```sh
go test -run '^TestTwoToolDecisions$' -v ./providers
```

## 嵌入应用

导入 `github.com/TokenDanceLab/agent-sdk-go`，包名为 `agents`。应用提供两个函数。`Model` 返回文本或提出一次工具调用，`Execute` 核对权限并决定是否执行。未提供执行器时，所有工具调用默认拒绝。

```go
a := agents.Agent{Model: model, Execute: lookup, MaxSteps: 4}
result, err := a.Run(ctx, "paper")
if err != nil {
    // 重试前检查 result.Unconfirmed 和 result.Receipts。
    return err
}
fmt.Println(result.Text)
```

完整函数见[可执行示例](example_test.go)。`MaxSteps` 限制模型决策次数，包含最后一次作答，默认为 8。每次运行的状态仅保存在内存中，重复调用 ID 检查也仅在该次运行内有效。取消和结果未明的处理方式见[设计说明](DESIGN.md)。

## 选择协议

通过 `providers.Config.Protocol` 明确指定协议。适配器只向指定端点发送请求，不会切换到另一种协议重试工具操作。

| 协议 | Go 常量 | 示例参数 | 端点 |
| --- | --- | --- | --- |
| Chat Completions | `providers.ChatCompletions` | `chat` | `/v1/chat/completions` |
| OpenAI Responses | `providers.Responses` | `responses` | `/v1/responses` |
| Anthropic Messages | `providers.Messages` | `messages` | `/v1/messages` |

三种协议都支持文本、流式文本和每步一次函数调用。[适配器示例](providers/example_test.go) 使用固定的 HTTP 测试响应。[在线示例](examples/live/main.go) 会把示例问题、工具定义和查询结果发给远端模型，可能产生费用。

运行前，将 `AGENT_BASE_URL` 设为可信的 HTTPS 地址，包含 `/v1` 前缀。将 `AGENT_MODEL` 设为服务提供的模型名，通过密钥管理工具提供 `AGENT_API_KEY`。根据端点选择一种协议。

```sh
go run ./examples/live -protocol responses -stream
```

示例分别统计模型请求和已确认的工具调用。流式文本仅供预览，最终答案以成功返回的结果为准。

## 参与开发

要试用同级目录中的 SDK 副本，在调用方的 Go 模块里运行以下命令。这里的占位版本由本地路径解析。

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

目前接口处于实验阶段，v1 之前可能调整。[Apache License 2.0](LICENSE)。
