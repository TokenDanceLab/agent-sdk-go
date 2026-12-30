# TokenDance Agent SDK for Go

[English](README.md) · [设计说明](DESIGN.md) · [路线图](ROADMAP.md)

用 Go 标准库在应用内运行模型和工具。应用提供模型，决定哪些操作可以执行。

**工具已经保存文件，回执却在途中丢失，怎么办？** SDK 会停止本轮执行，返回此前已确认的回执和这次结果未明的调用。应用可以先到目标系统核对，再决定是否重试。

## 离线试用

安装 Go 1.23 或更高版本，在仓库根目录运行下面两条命令。

```sh
go run ./examples/lookup
go test -v -run '^TestApprovedWrite$' .
```

[库存示例](examples/lookup/main.go) 使用脚本模拟模型决策，输出 `paper in stock: 24`。[写入测试](approval_test.go) 在临时目录里操作真实文件，验证批准、拒绝、取消和回执丢失四种情况。两条命令都可以离线运行，无需账号。

## 接入模型

[在线示例](examples/live/main.go) 让模型调用工具查询库存。选择支持函数调用的 Chat Completions 端点。如果本地模型服务监听 8080 端口，将 `your-model` 换成服务提供的模型名，然后选择普通或流式调用。

```sh
export AGENT_BASE_URL=http://127.0.0.1:8080/v1
export AGENT_MODEL=your-model
go run ./examples/live
go run ./examples/live -stream
```

使用托管服务时，地址应使用 HTTPS，通过密钥管理工具提供 `AGENT_API_KEY`。示例会向配置的端点发送示例问题、工具定义和查询结果，服务商可能收费。一次成功查询通常包含两次模型请求和一次工具调用。模型跳过工具或查错商品时，示例会报错。

## 嵌入应用

根包名为 `agents`。下面的片段假设应用已经提供了 `model` 和 `lookup`。

```go
a := agents.Agent{Model: model, Execute: lookup, MaxSteps: 4}
result, err := a.Run(ctx, "paper")
if err != nil {
    // 重试前检查 result.Unconfirmed 和 result.Receipts。
    return err
}
fmt.Println(result.Text)
```

查看[完整 Go 示例](example_test.go)和 [HTTP 适配器示例](chatcompletions/example_test.go)。要从另一个 Go 模块试用本地副本，可以将下方路径改为实际目录。

```sh
go mod edit -replace=github.com/TokenDanceLab/agent-sdk-go=../agent-sdk-go
go get github.com/TokenDanceLab/agent-sdk-go@v0.0.0
```

`Model` 每次返回最终文本或一个工具请求。`Execute` 决定是否执行，未提供时默认拒绝所有调用。`MaxSteps` 限制模型决策次数，包含最后一次作答，默认值为 8。模型和执行器都需要响应上下文取消。

### 根据结果决定下一步

| 观察到的结果 | 建议操作 |
| --- | --- |
| `err == nil` | 读取 `result.Text` 和已确认回执。 |
| `result.Unconfirmed != nil` | 先到目标系统核对原操作，再决定是否重试。 |
| 其他错误 | 检查此前的回执。取消前可能已经完成写入。 |

执行历史只保存在内存中。重复调用 ID 检查仅在单次运行内有效。涉及持久写入时，由应用分配操作标识并持久记录。模型协议、权限和取消语义详见[设计说明](DESIGN.md)。

## 参与开发

```sh
go test ./...
go vet ./...
go test -race ./...
go test -run '^$' -bench BenchmarkRun -benchmem .
```

基准使用脚本决策，只测执行循环开销，不包含网络和磁盘访问。修改行为时请通过公开接口补充可复现的测试。请勿在问题、日志和测试数据中放入真实提示词、密钥、私有端点或客户数据。发现安全问题请通过仓库 Security 页或[组织安全政策](https://github.com/TokenDanceLab/.github/blob/main/SECURITY.md)中的渠道私下报告。

当前接口处于实验阶段，v1 之前可能调整。部署时建议使用仍获维护的 Go 工具链。最低版本用于验证兼容性。

[Apache License 2.0](LICENSE)
