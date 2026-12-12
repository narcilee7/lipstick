# modelgw

lipstick 的模型网关，**独立 artifact、独立进程、独立部署**（ADR-0005）。

与 lipstick 是两个完全不同的流量方向：

| | lipstick | modelgw |
| --- | --- | --- |
| 流量 | 人 ↔ agent | agent ↔ 模型 provider |
| 状态 | 有状态会话、审批 | 无状态、流式大 payload |
| 失败域 | 网关挂了没人能说话 | 挂了 agent 跑不动 |
| 扩缩容 | 跟随用户数 | 跟随 QPS 与带宽 |

二者唯一的接触面是配置：lipstick 的 `model_endpoint` 指向这里，`model_key` 是这里的 `auth_token`。

## 这不是自研代理

provider 归一化、key 池与加权选择、重试、流式重组全部来自
[`github.com/maximhq/bifrost/core`](https://github.com/maximhq/bifrost)。本模块只负责三件事：

1. **配置形状** —— 运维写的那份 JSON；
2. **OpenAI 兼容 HTTP 面** —— harness 期待的那几个端点；
3. **诚实的错误** —— 还没翻译的能力（tools、多模态、`response_format`）直接 501，绝不静默丢弃。

## 运行

```bash
go build -o modelgw ./cmd/modelgw
MODELGW_TOKEN=... OPENAI_API_KEY=... ./modelgw -config config.example.json
```

```bash
curl http://127.0.0.1:8787/v1/chat/completions \
  -H "Authorization: Bearer $MODELGW_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}]}'
```

## 端点

| 端点 | 说明 |
| --- | --- |
| `POST /v1/chat/completions` | 非流式与 SSE 流式（`"stream": true`） |
| `GET /v1/models` | 配置里声明的模型，形如 `provider/model` |
| `GET /healthz` | 存活与已配置 provider 列表（不需要鉴权，供探针使用） |

## 模型寻址

- `"model": "openai/gpt-4o-mini"` —— 显式指定 provider
- `"model": "gpt-4o-mini"` —— 用 `default_provider`

这一层只做字符串拆分，真正的 provider 路由与 key 选择在库里。

## 安全底线

`auth_token` 为空时只允许绑定回环地址——配置校验会直接拒绝 `0.0.0.0`。无鉴权的公网模型端点等于一张没人看的账单。

密钥用 `env.NAME` / `vault.path` 引用形式，配置文件里不出现明文。

## 尚未翻译（显式 501）

`tools` / `tool_choice`、`response_format`、`n > 1`、非文本 content part（图片等）。
每一条都是"要么正确翻译，要么明确报错"，不存在"悄悄降级"。补齐顺序按真实需求来。

## 依赖陷阱

`bifrost/core` 的 `go.mod` 里有一条 `replace github.com/mark3labs/mcp-go => github.com/maximhq/mcp-go ...`。
**`replace` 不会被下游继承**，所以本模块的 `go.mod` 复制了同一条，否则会在库内部编译失败。升级 bifrost 时必须同步这条。

## 工具链

`bifrost/core` 目前要求 **Go 1.27.4**，而仓库根 module 仍是 Go 1.26。因此本 module 会在 `GOTOOLCHAIN=auto` 下自动拉取新工具链——`make modelgw` 能直接跑，但 `golangci-lint` 需要同版本重建后才能 lint 本 module。

## 测试

```bash
go test ./...
```

全部离线：上游用 `httptest` 冒充 OpenAI，走真实 HTTP 路径（含流式分块与鉴权）。
