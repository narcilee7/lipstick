# ADR-0005：模型网关独立成 module，不复用 lipstick 进程

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0004](./0004-gateway-has-no-model-layer.md)（gateway 无模型层）、[ADR-0003](./0003-compose-not-build.md)（不自研传输与协议）、[架构 v2](../../archirecture/2026-12-12-v2.md) §3.3

## 背景

ADR-0004 确定 lipstick 的 gateway 不含模型层，只记录"这个会话用哪个模型"的偏好。但模型网关本身是真实需求（多 provider、key 池、配额、成本可见性），需要落地在某处。

把两者放进同一个进程是常见的顺手方案，代价是三个不可逆的耦合：

1. **流量形态冲突**：会话面是低频、有状态、带审批的长连接；模型面是高频、无状态、动辄数 MB 的流式响应。同一个连接池、同一个 GC 压力、同一套超时预算无法同时满足。
2. **扩缩容单位冲突**：会话面跟随用户数，模型面跟随 QPS 与带宽。合并后只能按更大的那个扩容。
3. **失败域冲突**：模型网关故障不该让人收不到 agent 的审批请求；会话面重启也不该中断正在跑的推理。

## 决策

模型网关是**独立 Go module、独立 binary、独立部署**，位于本仓 `modelgw/` 目录：

```
lipstick/                # module github.com/lipstick-dev/lipstick
└── modelgw/             # module github.com/lipstick-dev/lipstick/modelgw
    ├── config.go        # 运维配置形状
    ├── account.go       # 静态 provider/key 账户
    ├── server.go        # OpenAI 兼容 HTTP 面
    ├── convert.go       # 请求/响应翻译
    └── cmd/modelgw/     # 独立 binary
```

Go 的嵌套 module 天然互相不可 import，`go build ./...` 与 `go test ./...` 也不会下钻——边界由工具链强制，而非靠自觉。

### 与 lipstick 的唯一接触面

```yaml
model_endpoint: http://modelgw.internal:8787/v1   # OpenAI 兼容
model_key: ${MODELGW_TOKEN}
```

lipstick 侧零代码改动：Binding 的 Configuration 机制本来就是把 `model_endpoint` 翻译进 harness 配置。

### 网关逻辑不自研

provider 归一化、key 池与加权选择、重试与退避、流式重组全部来自 `github.com/maximhq/bifrost/core`（ADR-0003）。本模块只承担：配置形状、OpenAI 兼容 HTTP 面、以及未支持能力的**显式报错**。

## 已记录的实现陷阱

- **`replace` 不继承**：`bifrost/core` 的 `go.mod` 用 `replace` 指向自家 mcp-go fork。下游 module 必须复制该指令，否则编译失败发生在库内部，错误信息完全不指向根因。升级 bifrost 时必须同步。
- **未翻译能力必须 501**：`tools`、`response_format`、`n>1`、非文本 content part 一律拒绝。静默丢弃 `tools` 会让模型"忽略"工具调用，表现为模型质量问题，实际上从未发送。
- **无鉴权不得监听公网**：`auth_token` 为空时配置校验只接受回环地址。
- **不做语义缓存**：一旦缓存命中，`system_init` 里声明的模型就不再是唯一真相，与 ADR-0004 冲突。

## 后果

- 多一个部署单元、多一份配置。换来的是两条流量各自独立扩缩容与故障隔离。
- `make ci` 额外跑 `make modelgw`（测试 + 编译），防止嵌套 module 腐烂。
- **工具链分叉**：`bifrost/core` 要求 Go 1.27.4，根 module 是 Go 1.26。嵌套 module 让这个分叉局限在 `modelgw/`，但 CI 会为它额外下载工具链，且 lint 需要同版本重建的 golangci-lint。
- 若将来模型网关需要 UI、配额、预算等重功能，正确做法是换用/叠加 `bifrost-http` 或类似产品，而不是在这一层继续长功能。
