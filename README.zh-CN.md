# TokenDance Agent SDK for Go

[English](README.md) · [Go API 文档](https://pkg.go.dev/github.com/TokenDanceLab/agent-sdk-go@v0.1.0) · [示例](examples/) · [设计说明](DESIGN.md) · [路线图](ROADMAP.md)

用 Go 构建 AI 智能体，让它调用你已有的函数。接入 OpenAI、Anthropic 或自己的模型客户端，调用一次 `Run` 就能完成多轮工具调用。

```go
agent := agents.Agent{Model: model, Execute: lookup}
result, err := agent.Run(context.Background(), "现在能发出 30 包打印纸吗？")
if err != nil {
    log.Fatal(err)
}
fmt.Println(result.Text)
```

模型根据问题选择要查的商品。SDK 调用 `lookup` 查询库存，把数量交给模型来判断能否发货。

> **工具调用** `stock({"item":"paper"})` → `24`
>
> **回答示例** 现在能发 24 包，还差 6 包。

## 写一个库存助手

使用 Go 1.27.5 或更高版本。在空目录中创建 Go 模块，安装 [SDK](https://github.com/TokenDanceLab/agent-sdk-go/releases/tag/v0.1.0) 和模型适配器。已有项目可以跳过第一行。

```sh
go mod init example.com/stock
go get github.com/TokenDanceLab/agent-sdk-go/providers@v0.1.0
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
	"encoding/json"
	"fmt"
	"log"
	"os"

	"github.com/TokenDanceLab/agent-sdk-go"
	"github.com/TokenDanceLab/agent-sdk-go/providers"
)

func main() {
	model, err := providers.New(providers.Config{
		Protocol:     providers.Responses,
		BaseURL:      os.Getenv("AGENT_BASE_URL"),
		Model:        os.Getenv("AGENT_MODEL"),
		Instructions: "回答前先查询库存。如果库存不足，告诉用户还差多少。",
		Tools: []providers.Tool{{
			Name:        "stock",
			Description: "查询商品的可用库存，单位为包。paper 表示打印纸，ink 表示墨水。",
			Parameters: json.RawMessage(`{
				"type": "object",
				"properties": {"item": {"type": "string", "enum": ["paper", "ink"]}},
				"required": ["item"],
				"additionalProperties": false
			}`),
		}},
	}, os.Getenv("AGENT_API_KEY"))
	if err != nil {
		log.Fatal(err)
	}

	agent := agents.Agent{Model: model, Execute: lookup}
	result, err := agent.Run(context.Background(), "现在能发出 30 包打印纸吗？")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(result.Text)
}

func lookup(_ context.Context, call agents.Call) (string, error) {
	var args map[string]string
	if call.Name != "stock" || json.Unmarshal([]byte(call.Input), &args) != nil || len(args) != 1 {
		return "", agents.ErrDenied
	}
	stock := map[string]string{"paper": "24", "ink": "6"}
	count, ok := stock[args["item"]]
	if !ok {
		return "", agents.ErrDenied
	}
	return count, nil
}
```

</details>

把代码保存为 `main.go`，执行 `go run .`。试着把 `lookup` 里的打印纸库存从 24 改成 36，再问一次。接入自己的库存服务时，只需改动 `lookup` 里读取库存的部分。

**没有密钥也可以试。** [离线查询示例](examples/lookup/main.go)用预设流程模拟模型的选择，运行后会输出 `paper in stock: 24`。

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/lookup@v0.1.0
```

## 接入模型

`providers` 包使用 OpenAI 和 Anthropic 官方 Go 客户端。根据服务端支持的协议选择适配器。三种协议都支持流式输出和工具调用。

| 协议 | Go 常量 | 示例参数 | 端点 |
| --- | --- | --- | --- |
| Chat Completions | `providers.ChatCompletions` | `chat` | `/v1/chat/completions` |
| OpenAI Responses | `providers.Responses` | `responses` | `/v1/responses` |
| Anthropic Messages | `providers.Messages` | `messages` | `/v1/messages` |

设置 `providers.Config.OnText` 就能逐段显示模型返回的文字。[流式示例](examples/live/main.go)使用上面的环境变量查询打印纸库存。

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/live@v0.1.0 -protocol responses -stream
```

如果项目里已经有模型客户端，可以单独安装只依赖 Go 标准库的[核心包](example_test.go)。实现一个 `agents.Model` 函数，让它返回回答或一组工具请求。

```sh
go get github.com/TokenDanceLab/agent-sdk-go@v0.1.0
```

## 运行中改变计划

用户让助手保存并发布草稿，保存后又说“先别发布”。应用可以通过 `RunWith` 在两次工具调用之间传入新要求。助手会保留草稿，跳过发布。

```sh
go run github.com/TokenDanceLab/agent-sdk-go/examples/steer@v0.1.0
```

这个[离线示例](examples/steer/main.go)用 `Steer` 修改当前任务，用 `FollowUp` 在回答后追加一条总结请求。应用可以通过 `OnEvent` 显示进度，也可以取消本次运行的上下文来停止任务。

## 同时查询两项库存

此示例需要包含并发读取功能的源码。已发布的 `v0.1.0` 只支持串行执行。

纸张和墨水的库存可以同时查。如果同一批里还有预留库存的操作，就应该按顺序执行。应用可以这样声明哪些查询相互独立。

```go
agent.MaxParallelReads = 2
agent.IsIndependentRead = func(c agents.Call) bool { return c.Name == "stock" }
```

默认串行执行。只有同一批里的所有调用都符合条件，SDK 才会并发读取。执行器必须支持并发，并在每次调用时检查权限。即使第二个查询先完成，回执也会按请求顺序排列。

多项读取同时失败时，成功的回执仍会保留。请检查 `result.Unconfirmed` 和 `result.AdditionalUnconfirmed` 中列出的所有未确认调用。

[HTTP 示例](examples/parallel/main.go)向本机测试服务发起两次请求。基准测试给每次请求额外加了 10 毫秒的模拟延迟。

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
