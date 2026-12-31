# 快速上手

[English](quickstart.md) · [项目总览](../README.zh-CN.md) · [Go API 参考](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go) · [示例代码](../examples/)

本指南用于在本地跑通第一个 Go 工具智能体、体验多轮会话与终端演示。请使用 [go.mod](../go.mod) 声明的 Go 版本或更高版本。首次运行会下载模块。[库存查询示例](../examples/lookup/main.go)用预设的模型决策调用真实的 Go 函数，输出 `paper in stock: 24`，无需 API 密钥。

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/lookup@latest
```

## 把 Go 函数交给模型调用

在空目录中创建模块并添加模型适配器。已有模块可以跳过第一条命令。

```sh
go mod init example.com/stock
go get github.com/TokenDanceLab/agent-sdk-go/providers
```

把以下程序保存为 `main.go`。`providers.Func` 根据 `Product` 推导工具参数，`stock` 查询库存并拒绝未知商品。程序会先检查模型是否调用了工具，再显示答案。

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
	if len(result.Receipts) == 0 {
		log.Fatal("model did not check stock")
	}
	fmt.Println(result.Text)
}
```

将 `AGENT_BASE_URL` 设为模型服务的 HTTPS 地址，末尾包含 `/v1`。用 `AGENT_MODEL` 指定支持工具调用的模型，用 `AGENT_API_KEY` 提供密钥。执行 `go run .` 会访问该服务，可能产生费用。库存 24 包，订单需要 30 包，还差 6 包，具体措辞由模型决定。

没有模型账号也可以在 SDK 仓库根目录执行 `go test -v -run '^ExampleNewAgent$' ./providers`，用[本地 HTTP 示例](../providers/example_newagent_test.go)体验同一过程。

## 选择协议

[providers 包](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go/providers)使用官方 OpenAI 和 Anthropic Go 客户端。在代码中设置 `Config.Protocol`，运行[在线示例](../examples/live/main.go)时使用 `-protocol`。

| 协议 | Go 常量 | 示例参数 | 端点 |
| --- | --- | --- | --- |
| Chat Completions | `providers.ChatCompletions` | `chat` | `/v1/chat/completions` |
| OpenAI Responses | `providers.Responses` | `responses` | `/v1/responses` |
| Anthropic Messages | `providers.Messages` | `messages` | `/v1/messages` |

在线示例沿用上面的环境变量。`-stream` 通过 `Config.OnText` 显示模型陆续返回的文本，最终答案以运行结果为准。

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/live@latest -protocol responses -stream
```

已有模型客户端可以直接提供 [`agents.Model` 回调](../example_test.go)。要复用多组工具，用 `Catalog.With` 注册，再把 `Catalog.Select` 按选取顺序返回的函数传给 `NewAgent`。用法见 [Catalog 参考](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go/providers#Catalog)。

## 在多轮对话中保留上下文

零值 `agents.Session` 在内存里维护对话。调用 `chat.Run(ctx, agent, prompt)` 成功后，用 `chat.Head()` 记下节点 ID。要尝试另一种回答，可以在处理完未完成的任务后，调用 `chat.Checkout(id)` 回到该节点，再开始新一轮。`chat.Context()` 返回当前分支可见的历史，`chat.Entries()` 保留所有分支。[压缩历史](../DESIGN.md#session-tree-and-context)会生成摘要并保留原始记录。

要在进程重启后继续，安装 `sessionfile`，用 [`sessionfile.Open`](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go/sessionfile#Open) 打开私有目录里的日志，用完后关闭。[恢复示例](../examples/recovery/main.go)演示如何在预订回复丢失后核对原始记录。

```sh
go get github.com/TokenDanceLab/agent-sdk-go/sessionfile
go run github.com/TokenDanceLab/agent-sdk-go/examples/recovery@latest
```

## 控制执行过程

下面四个示例都使用预设决策，无需密钥。

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/host@latest
go run github.com/TokenDanceLab/agent-sdk-go/examples/handoff@latest
go run github.com/TokenDanceLab/agent-sdk-go/examples/steer@latest
go run github.com/TokenDanceLab/agent-sdk-go/examples/parallel@latest
```

- [应用集成](../examples/host/README.md)在预订前暂停，继续时检查授权，再用 `Session.ResolveModel` 恢复核实过的模型回复。
- [任务转交](../examples/handoff/main.go)把获准的提示词交给审阅者，并跳过原本排队的发布操作。处理回执时要区分[接手者可见记录和完整运行记录](../DESIGN.md#read-the-recipients-results)。
- [中途调整](../examples/steer/main.go)在发布前变更指令，再处理排队的追问。
- [并行读取](../examples/parallel/main.go)访问两个本地 HTTP 端点。`AllowMultipleCalls` 允许模型一次请求多个工具。要并发执行，还需设置 `MaxParallelReads` 和 `IsIndependentRead`。在仓库根目录运行 `go test -run '^$' -bench BenchmarkStockHTTP ./examples/parallel` 可测量耗时。

## 在终端里读代码

![在终端里找到 canShip，查看 Go 源码并运行 gofmt 检查](../examples/code/demo.gif)

[离线演示](../examples/code/)会在示例项目里查找函数并用 `gofmt` 检查源码，无需密钥。

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/code@latest
```

交互模式会把项目内容发给模型服务，请选择可以分享的项目。默认会话保存在内存中。要在重启后继续，可以用 `-session` 指定项目目录外的私有日志路径。

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/code@latest -dir . -protocol responses
```

| 命令 | 作用 |
| --- | --- |
| `/tree`、`/switch ID` | 查看分支记录并切换到指定节点 |
| `/compact` | 总结当前分支可见历史 |
| `/model 名称` | 切换同一端点的模型 |
| Ctrl+C、`/resume` | 中断请求并从保存的进度继续 |
| `/discard` | 关闭中断的只读轮次 |
| `/clear`、`/quit` | 回到空白根节点（保留历史）或退出 |

## 接入 ACP 编辑器

安装 `tdagent` 并按[编辑器接入指南](../cmd/tdagent/README.md)配置。

```sh
go install github.com/TokenDanceLab/agent-sdk-go/cmd/tdagent@latest
```
