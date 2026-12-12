# ADR-0003：网关与 Channel 的自研边界 —— 契约自研，传输与适配复用

- 日期：2026-12-12
- 状态：accepted
- 关联：[架构 v2](../../archirecture/2026-12-12-v2.md) §3/§12/§13；[双工 Channel 调研](../../research/2026-12-12-duplex-channels.md)；[Gateway 调研](../../research/2026-12-12-gateway.md)；[ADR-0001](./0001-storage-interface.md)

## 背景

实现 Gateway 时出现了两类工作混在一起：一类是 lipstick 独有的契约与治理（canonical `Inbound`/`Outbound`、能力梯度降级、session key 推导、pairing、审批生命周期），另一类是各平台早已成熟、社区维护多年的传输与 SDK（Telegram Bot API 长轮询、飞书长连接与卡片回调、JSON-RPC 2.0、MCP）。

架构原则 "Composition over Implementation：组合成熟能力，重复建设只发生在契约层" 对两者的判定并不相同，但文档没有把它落到"哪一层允许写代码"这个粒度上。结果是容易顺手把 SDK 的工作也写掉——自研 polling 重连、自研 JSON-RPC、自研卡片回调应答——这些代码每一行都在替上游维护 bug。

## 决策

**只自研契约层与治理层；其余一律组合成熟实现。判断标准：这个东西是否是 lipstick 的产品定义？**

### 自研（保留）

| 组件 | 理由 |
| --- | --- |
| `channel` 契约（`Inbound`/`Outbound`/`Capabilities`/交互回调） | 产品定义本身。任何库都只提供单一平台视图，没有任何库提供"跨平台归一化 + 能力梯度" |
| `channel/conformance` + `channel/fake` | 降级规则必须对所有适配器一次性证明，不能每个平台重讲一遍 |
| `gateway` 路由（`SessionKey`）与出站寻址 | 地址簿语义，约 30 行；无等价物 |
| `gateway` 投递降级（`Outbox`、文本回执语法） | Rasa 的降级语义 + n8n 的超时教训，属于领域契约 |
| `gateway` 审批生命周期（超时 auto-decline、原地更新） | 跨 channel 的领域逻辑 |
| `edge` pairing / allowlist / audit 语义 | 架构 §3.3 明确治理必须长在 lipstick 内，与 PolicyEngine、credential store 同栈 |

### 复用（禁止自研）

| 能力 | 选定实现 | 说明 |
| --- | --- | --- |
| Telegram | `github.com/go-telegram/bot` v1.31.1 | 长轮询、重试、限流、`answerCallbackQuery` 全在 SDK；`WithServerURL` 使其可离线测 |
| 飞书/Lark | `github.com/larksuite/oapi-sdk-go/v3` v3.14.0 | **偏离**架构白名单：白名单里的 `chyroc/lark` 只有 REST，长连接事件订阅只有官方 SDK 的 `ws` 包提供 |
| JSON-RPC 2.0 / ACP | `sourcegraph/jsonrpc2` 或 ACP 官方 Go 实现 | 手写实现 `internal/jsonrpc` 已删除；Codex driver 需迁移到成熟实现（在办） |
| MCP ingress | `modelcontextprotocol/go-sdk` v1.9.1 | 已落地：`gateway/mcp` 只负责传输生命周期与 registry→tool 映射，协议分帧/协商/schema 全由 SDK 负责 |
| JSONL 分帧 | 保留 `internal/transport` | 60 行，且已处理 CRLF / U+2028 / 无尾 LF 的边界；换库收益小于风险 |
| HTTP 路由与中间件 | `go-chi/chi` v5 | request ID、真实 IP、panic 恢复、子路由全部来自库；不手写 mux + 中间件链 |
| CLI 框架 | `spf13/cobra` | 子命令、flag、help、shell 补全；ADR-0002 已定 |
| 需要 RPC 时 | `connect-go` | proto 生成、流式、拦截器；仅在有 proto 契约的面使用 |
| 凭据存储 | `99designs/keyring` | 白名单内 |
| 调度 | `robfig/cron` | 白名单内 |

### 关于"框架"的边界

HTTP/gRPC 框架属于**传输基础设施**，与 channel 适配器同理：一律用成熟实现，不手写。
标准库 `net/http` 仍是底层传输，但路由、中间件链、请求上下文不自己拼。

例外只有一种：**协议本身就是产品边界时**（MCP、ACP），使用该协议的官方 SDK，
因为替换的不是框架而是协议实现。

chi 的两个故意缺省（写进代码注释，避免后人"补全"成 bug）：

- 不加 `middleware.Timeout`：流式 completion 合法地超出任何固定预算，超时中间件会把回答截断。
- 不加 `middleware.Compress`：为了压缩而缓冲响应，正是 SSE 流不能做的事。

### 适配器的形态约束

适配器是**翻译层**，不做以下任何事：

- 不重连、不重试、不已读限流 —— SDK 负责。
- 不判断能力降级 —— 能力标志交给 gateway，`Send` 收到不支持的字段就剥离，永不报错（`channel/conformance` 断言）。
- 不实现审批状态机 —— 只把平台回调翻译成 `channel.Interaction{Action, Ref, Token}`。
- 不在适配器里 `if platform == X` 分支 agent 逻辑。

## 平台约束的显式记录

实现时发现的、必须写进代码注释的平台事实（否则后人会"修正"成 bug）：

- **Telegram `callback_data` 限 64 字节**：线上格式用 `action|ref` 而非 JSON；ref 超长则截断，宁可让决议被判定为过期，也不做部分匹配。
- **飞书卡片回调 3 秒内必须响应**：应答在 HTTP 响应体内完成（SDK 已发送），因此 `AckInteraction` 对飞书是 no-op，不是遗漏。
- **飞书卡片回调不携带 chat 类型**：若按 chat 类型区分 surface kind，按钮回调和消息会推导出不同 session key，评审决议将落到另一个 session。因此飞书 surface 统一一种 kind，靠 chat id 隔离会话。
- **飞书 p2p 与群聊都用 `chat_id` 寻址**：`receive_id_type=chat_id` 对两者都成立，简化了出站寻址。

## 后果

- 依赖从 0 增加到 3 个直接依赖（telegram、飞书 SDK、其传递依赖）。这是有意的：它们替代了约 1500 行本该由上游维护的代码。
- 适配器可在无凭据、无网络的情况下测试：Telegram 用 `WithServerURL` + `httptest`，飞书用注入的 `Client` 接口。真实卡片渲染与长连接仍需联调环境验证。
- 手写 JSON-RPC（`internal/jsonrpc`）已删除。`harness/codex` 曾依赖它，迁移到 `sourcegraph/jsonrpc2`（或 ACP 官方实现）是 Codex driver 的待办，不得再恢复手写版本。
- 授权规则一旦超出 allowlist（prefix 规则、资源级规则），应换用 `casbin` 而非继续扩展手写判断。
