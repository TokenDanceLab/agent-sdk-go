# TokenDance Agent SDK for Go

[English](README.md) · [Go API 文档](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go@v0.4.0) · [示例](examples/) · [设计说明](DESIGN.md) · [路线图](ROADMAP.md)

用 Go 构建 AI 智能体。把一个 Go 函数注册为工具，SDK 会从参数类型生成工具定义，检查模型传入的参数，并把执行结果交回模型。

```go
checkStock := providers.Func("stock", "查询库存，单位为包。", stock)
agent, err := providers.NewAgent(cfg, apiKey, checkStock)
if err != nil {
    log.Fatal(err)
}

result, err := agent.Run(ctx, "现在能发出 30 包打印纸吗？")
if err != nil {
    log.Fatal(err)
}
fmt.Println(result.Text)
```

> **工具调用** `stock({"item":"paper"})` → `24`
>
> **回答示例** 现在能发 24 包，还差 6 包。

## 在终端里读代码

![在终端里找到 canShip，查看 Go 源码并运行 gofmt 检查](examples/code/demo.gif)

使用 Go 1.27.5 或更高版本运行[终端助手](examples/code/)。默认演示会创建临时 Go 文件，按预设步骤搜索、读取源码并运行 `gofmt`。无需模型或密钥。

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/code@v0.4.0
```

**在编辑器里使用。** 安装 [tdagent](cmd/tdagent/README.md)，将客户端的启动命令设为 `tdagent acp`。用 `tdagent acp --offline` 可以离线验证握手、分帧响应和取消。

```sh
go install github.com/TokenDanceLab/agent-sdk-go/cmd/tdagent@v0.4.0
```

## 写一个库存助手

在空目录中创建 Go 模块，安装 [SDK](https://github.com/TokenDanceLab/agent-sdk-go/releases/tag/v0.4.0) 和模型适配器。已有项目可以跳过第一行。

```sh
go mod init example.com/stock
go get github.com/TokenDanceLab/agent-sdk-go/providers@v0.4.0
```

示例使用 Responses API，可能产生模型调用费用。运行前请设置以下环境变量。

| 环境变量 | 填写内容 |
| --- | --- |
| `AGENT_BASE_URL` | 服务商提供的 HTTPS 地址，包含 `/v1` |
| `AGENT_MODEL` | 支持工具调用的模型名称 |
| `AGENT_API_KEY` | 服务商提供的 API 密钥 |

<details>
<summary><strong>展开完整的 main.go</strong></summary>

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

type Product struct {
	Item string `json:"item" jsonschema:"商品代码，paper 表示打印纸，ink 表示墨水"`
}

func stock(_ context.Context, p Product) (int, error) {
	count, ok := map[string]int{"paper": 24, "ink": 6}[p.Item]
	if !ok {
		return 0, agents.ErrDenied
	}
	return count, nil
}

func main() {
	ctx := context.Background()
	cfg := providers.Config{
		Protocol:     providers.Responses,
		BaseURL:      os.Getenv("AGENT_BASE_URL"),
		Model:        os.Getenv("AGENT_MODEL"),
		Instructions: "回答前先查询库存。如果库存不足，告诉用户还差多少。",
	}
	apiKey := os.Getenv("AGENT_API_KEY")
	checkStock := providers.Func("stock", "查询库存，单位为包。", stock)
	agent, err := providers.NewAgent(cfg, apiKey, checkStock)
	if err != nil {
		log.Fatal(err)
	}

	result, err := agent.Run(ctx, "现在能发出 30 包打印纸吗？")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(result.Text)
}
```

</details>

把代码保存为 `main.go`，执行 `go run .`。试着把 `stock` 里的打印纸库存从 24 改成 36，再问一次。接入自己的库存服务时，只需改动 `stock` 里读取库存的部分。

**没有密钥也可以试。** [离线查询示例](examples/lookup/main.go)用预设流程模拟模型的选择，运行后会输出 `paper in stock: 24`。

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/lookup@v0.4.0
```

## 接入模型

`providers` 包使用 OpenAI 和 Anthropic 官方 Go 客户端。根据服务端支持的协议选择适配器。三种协议都支持流式输出和工具调用。

| 协议 | Go 常量 | 示例参数 | 端点 |
| --- | --- | --- | --- |
| Chat Completions | `providers.ChatCompletions` | `chat` | `/v1/chat/completions` |
| OpenAI Responses | `providers.Responses` | `responses` | `/v1/responses` |
| Anthropic Messages | `providers.Messages` | `messages` | `/v1/messages` |

设置 `providers.Config.OnText` 就能逐段显示模型返回的文字。[流式示例](examples/live/main.go)使用上面的环境变量检查这笔订单。

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/live@v0.4.0 -protocol responses -stream
```

如果项目里已经有模型客户端，可以单独安装只依赖 Go 标准库的[核心包](example_test.go)。实现一个 `agents.Model` 函数，让它返回回答或一组工具请求。

```sh
go get github.com/TokenDanceLab/agent-sdk-go@v0.4.0
```

## 在多个问题之间保留上下文

一个 `agents.Session` 对应一棵会话树。下面两条追问从同一次库存查询分开，各自保留答案。

```go
var chat agents.Session
if _, err := chat.Run(ctx, agent, "检查打印纸库存。"); err != nil {
    return err
}
base := chat.Head()
if _, err := chat.Run(ctx, agent, "今天能发出多少包？"); err != nil {
    return err
}
if err := chat.Checkout(base); err != nil {
    return err
}
result, err := chat.Run(ctx, agent, "还要补多少货才能凑齐 30 包？")
```

`chat.Context()` 返回当前分支发给模型的历史，`chat.Entries()` 可以查看原始记录。用 `Compact` 手动压缩历史，或用 `SetWindow` 设定字节预算和摘要函数。压缩只改变后续请求，原始记录仍可查看。

需要跨进程恢复时，安装 `go get github.com/TokenDanceLab/agent-sdk-go/sessionfile@v0.4.0`，用 `sessionfile.Open(path)` 打开私有文件，用完调用 `Close()`。文件包含原始对话、工具参数和结果，请为每个项目和用户选择独立的受保护路径。

[离线恢复示例](examples/recovery/main.go)会写入一笔预留记录，模拟回执丢失，再重新打开会话。应用核对原始操作后才继续，最终只有一笔写入。

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/recovery@v0.4.0
```

## 在应用里接管执行

一笔订单需要审批，写入后又遇到模型响应丢失。应用怎样拿到原来的回答，同时避免重复下单？这个[离线示例](examples/host/README.md)演示了完整过程。

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/host@v0.4.0
```

为 `Session.RunWith` 和 `Resume` 提供 `Controls.Host`，应用就能在请求模型、调用工具和提交回答前检查权限。遇到无法确认的模型请求，SDK 会停下来，等待应用用原请求 ID 核对。每次请求的状态和用量见 `Result.Attempts`。

`Host.Project` 可以按轮提供文本、图片、文件引用和配对的工具结果。投影内容只用于当前运行。

## 按需启用工具

每个扩展可以贡献一组 `providers.Function`。用 `Catalog.With` 合并，再把本次任务需要的子集传给 `NewAgent`。

```go
catalog, err := (providers.Catalog{}).With(inventoryTools, projectTools)
if err != nil {
    return err
}
active, err := catalog.Select("stock", "search")
if err != nil {
    return err
}
agent, err := providers.NewAgent(cfg, apiKey, active...)
```

模型和执行器使用同一份工具列表。空选择不会开启任何工具。业务权限仍由工具函数检查。

## 在项目中使用终端助手

配置好模型后，在允许分享的 Go 项目中运行以下命令。助手会把问题和查到的源代码发给配置的模型。

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/code@v0.4.0 -dir . -protocol responses
```

试着问“哪个函数决定能否发货？”，再问“检查这个文件的格式”。助手能搜索、读取 Go 文件和检查格式，不会写入项目。回答过程中直接输入新要求就能调整方向。

用 `-session 路径` 保存和重开会话。默认只保存在内存中。用 `-tools search,read` 限制工具。历史正文超过 32 KiB 时，助手会请当前模型总结旧对话，保留最近两轮。自动和手动摘要都会额外请求模型。

| 命令 | 作用 |
| --- | --- |
| `/tree`、`/switch ID` | 查看记录，选中任一节点继续对话 |
| `/compact` | 总结当前分支的全部可见历史 |
| `/model 名称` | 切换同一服务的模型 |
| Ctrl+C、`/resume` | 停止请求，随后从保存的进度继续 |
| `/discard` | 结束未完成的只读任务 |
| `/clear`、`/quit` | 回到空白根节点（保留历史），或退出 |

## 运行中改变计划

用户让助手保存并发布草稿，保存后又说“先别发布”。应用可以通过 `RunWith` 在两次工具调用之间传入新要求。助手会保留草稿，跳过发布。

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/steer@v0.4.0
```

这个[离线示例](examples/steer/main.go)用 `Steer` 修改当前任务，用 `FollowUp` 在回答后追加一条总结请求。应用可以通过 `OnEvent` 显示进度，也可以取消本次运行的上下文来停止任务。

## 同时查询两项库存

在调用 `providers.NewAgent` 前设置 `cfg.AllowMultipleCalls = true`，模型就能一次请求多个工具。

纸张和墨水的库存可以同时查。如果同一批里还有预留库存的操作，就应该按顺序执行。应用可以这样声明哪些查询相互独立。

```go
agent.MaxParallelReads = 2
agent.IsIndependentRead = func(c agents.Call) bool { return c.Name == "stock" }
```

默认串行执行。只有同一批里的所有调用都符合条件，SDK 才会并发读取。执行器必须支持并发，并在每次调用时检查权限。即使第二个查询先完成，回执也会按请求顺序排列。

多项读取同时失败时，成功的回执仍会保留。请检查 `result.Unconfirmed` 和 `result.AdditionalUnconfirmed` 中列出的所有未确认调用。

在仓库根目录运行 [HTTP 示例](examples/parallel/main.go)，它会向本机测试服务发起两次请求。基准测试给每次请求额外加了 10 毫秒的模拟延迟。

```sh
go run ./examples/parallel
go test -run '^$' -bench BenchmarkStockHTTP ./examples/parallel
```

## 深入了解

- [执行循环](DESIGN.md)介绍工具权限、步数限制和取消机制。
- [模型适配器示例](providers/example_test.go)演示如何用本机 HTTP 测试服务验证接入。
- [文件操作示例](approval_test.go)演示写入后丢失回执时，重试前需要核对哪些操作。

<details>
<summary>参与开发与本地调试</summary>

在仓库根目录运行以下检查。测试使用预设数据，不调用模型服务。

```sh
go test ./...
go vet ./...
go test -race ./...
go test -run '^$' -bench BenchmarkRun -benchmem .
```

如果要在同级目录的 Go 项目里试用本地 SDK 源码，在该项目中运行以下命令。

```sh
go mod edit -replace=github.com/TokenDanceLab/agent-sdk-go=../agent-sdk-go
go get github.com/TokenDanceLab/agent-sdk-go@v0.0.0
```

请通过公开接口测试新增行为。提交问题或测试样例时请用模拟数据。发现安全问题请通过[组织安全政策](https://github.com/TokenDanceLab/.github/blob/main/SECURITY.md)中的渠道私下报告。

</details>

## 许可

本项目采用 [Apache License 2.0](LICENSE)。
