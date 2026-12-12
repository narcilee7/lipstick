# 2026 事件模型优秀设计调研

调研日期：2026-12-12
状态：初版
关联：架构文档 Unified Event Model 设计；缺口 #1 的出站事件路由。

## 1. 调研问题

lipstick 需要一套跨 harness 的规范事件模型。本调研从生产级系统（agent SDK、协议规范、事件流基础设施）中提取被验证过的设计决策，回答：

1. 事件信封与分类怎么设计（哪些事件该持久化、哪些是纯流式）？
2. 排序、游标、重放、背压的成熟模式是什么？
3. 订阅与过滤（多客户端、不同消费能力）怎么处理？

## 2.  agent 层的事件分类学

### 2.1 Claude Agent SDK：数据面 / 控制面分离

SDK 流式产出固定消息类型（来源：[SDK overview](https://www.mintlify.com/vineetagarwal-code/claude-code/sdk/overview)）：

| 类型 | 出现时机 |
| --- | --- |
| `system`（subtype `init`） | 每个流的第一条：model、tools、MCP server 清单 |
| `assistant` | 每个 assistant turn，content 数组含 text / tool_use / thinking 块 |
| `user` | 工具结果回给模型 |
| `tool_progress` | 长工具执行的进度心跳 |
| `result` | 结束（subtype success / error，含 cost/usage） |
| `status` / `partial` / `rate_limit` | 状态变化、部分消息、限流 |

设计点：**数据面（assistant/user/tool 事件）与控制面（system/status/rate_limit）在同一条流但类型正交**，客户端可以只渲染数据面。`system init` 把会话配置（模型、工具清单）作为第一条事件暴露，使消费者无需额外 RPC 就能渲染状态——值得抄。

### 2.2 ACP session/update：upsert 而非纯追加

ACP 的 `session/update` 通知种类：`agent_message_chunk` / `agent_thought_chunk` / `tool_call` / `tool_call_update` / `plan` / `current_mode_change` / `usage_update`（社区正在推动标准化）。关键演进：[v2 RFC 把 tool_call 与 tool_call_update 合并为单个 upsert](https://agentclientprotocol.com/rfds/v2/tool-call-updates)，以 tool call id 为键——同一对象的多次更新是一条逻辑记录的状态演进，不是不可变历史。来源：[Spring AI ACP 教程](https://springaicommunity.mintlify.app/acp-java-sdk/tutorial/06-update-types)、[acpbox 的 API 映射](https://github.com/EvilFreelancer/acpbox/blob/main/docs/api-mapping.md)。

### 2.3 Codex item 生命周期与退订

`item/started → deltas → item/completed` 严格三段式；`optOutNotificationMethods` 允许客户端按连接退订事件类型（CI 只留 `turn/completed`）；重连后补发未完成 item 的快照 + 2 万字符输出尾巴。（详见 harness 协议调研第 4 节。）

### 2.4 Pi 的两级结束与持久游标

`agent_end`（单次 run 结束）vs `agent_settled`（session 不再自动继续）；`get_entries(since)` 的 entry id 是跨重启的持久游标，`leafId` 一次往返判断分支是否移动。（详见 harness 协议调研第 3 节。）

## 3. 基础设施层的成熟模式

### 3.1 持久 vs  ephemeral 分裂（最锋利的一个设计决策）

[Everruns canonical events](https://docs.everruns.com/framework/canonical-events/) 的表述可以直接引用：

> canonical `sequence` 字段是重放位置，不是实时投递计数：持久的 durable 事件带 `Some(sequence)`，纯流式的 ephemeral 事件（streaming deltas）不带 sequence。持久序号 per session 单调递增且**允许有空洞**；ephemeral 事件不消耗重放位置。

这解决了"文本 delta 每秒几十条全写库"和"断线重放不能丢工具调用"之间的矛盾。durable/ephemeral 的划分标准：消费者断线后**业务上是否需要补发**（工具调用、审批、turn 边界、错误、usage——需要；text_delta/thinking delta——不需要，重放时从 durable 事件重建即可）。

### 3.2 追加日志 + 游标：排序、重放、扇出

- **KreamEdge 的 SSE 生产复盘**（[链接](https://kreamedge.com/sse-signal-feed-event-streaming/)）：基于关系库的 append-only 事件流，难的部分全在投递保证——commit 排序、gap 检测、背压、poison 隔离、消费者失败谱系。模式总结："不可变行 + 无洞计数器 + 游标重放"。
- **kairo-be 的 Redis 取舍**（[链接](https://github.com/anhminhnguyen3110/kairo-be/blob/main/README.md)）：Pub/Sub 被否——订阅者必须先于发布者连接否则事件永久丢失、断线无重放；改用 Redis Streams（append-only + 游标）。对 lipstick 的推论：**进程内广播不能裸用无缓冲 channel 扇出**，慢消费者会丢事件；要么 per-subscriber 缓冲队列，要么允许 ephemeral 丢弃 + durable 永远落库后重放。
- **事件溯源进入 agent 领域**（[developersdigest](https://www.developersdigest.tech/blog/log-is-the-agent-event-sourced-ai)）：append-only log 作为 agent 状态的唯一事实源，重放 = 把事件喂回去。lipstick 的 Session 事件日志天然就是这个。
- **meCatl SDK 的游标日志抽象**（[Stacklok issue #821](https://github.com/stacklok/mecatl/issues/821)）：`WatchSessionEvents` 返回 `{event, cursor, phase}` 信封；`CursorEventLog` 作为可替换后端端口（JSONL / Redis / 内存 / 远程 gRPC），**所有后端跑同一套共享 conformance 测试**——这正是 lipstick Session 日志 + Conformance Suite 想要的形状。

### 3.3 订阅与过滤

- 按订阅者消费能力分级：渲染端要高吞吐 ephemeral（允许丢 delta，快照续传）；审计/记忆端只要 durable；CI 只留完成事件（Codex 退订模式）。
- 背压政策分化：**ephemeral 满了丢最旧的**（UI 降级为快照），**durable 绝不能丢**（落库是发布的前提，广播是尽力而为）。
- 重连协议：客户端上报 last seen cursor → 服务端从日志补 durable 空洞 → 切换 live 流。Codex 的"补发快照 + 尾巴"和 Pi 的 `since` 游标各是此模式的一半。

## 4. 对 lipstick 事件模型的设计含义

1. **信封**：`{seq *int64, session_id, run_id, type, payload, raw}`。`seq` 仅 durable 事件持有、允许空洞、per-session 单调（SQLite 序列生成）。`raw` 保留 harness 原始负载透传（架构文档已定，保留）。
2. **类型核心按 durable/ephemeral 分两类**：
   - durable：`tool_call / tool_result / approval_request / approval_resolved / turn_boundary / error / usage / session_state`（重绑定、settled）；
   - ephemeral：`text_delta / thought_delta / progress`。
   断线重放只补 durable；渲染端靠 turn 边界 + 最后 assistant 文本快照恢复现场。
3. **upsert 语义**：tool_call 类事件以 `tool_call_id` 为键演进状态（started → running → completed），ApprovalRequest 由 `approval_resolved` 关闭——存储层是"逻辑记录 + 状态"，append-only 只用于审计投影，不强迫消费端处理重复更新。抄 ACP v2。
4. **两级结束**：Run 级 `turn_completed` + Session 级 `session_settled`（Pi 验证）；`RunHandle.Wait()` 只承诺前者。
5. **system init 事件**：每次 Run 的第一条事件带 model/harness 版本/生效能力集快照——消费者（Channel、审计、调试器）无需额外查询。
6. **订阅接口**：`Subscribe(sessionID, fromCursor, filter) → (durable replay, live stream, gap)`；filter 支持类型白名单（Codex optOut 模式）。Channel 出站只订阅 durable 里的通知类事件 + approval。
7. **Conformance**：CursorEventLog 模式——事件日志后端做成可替换端口 + 共享 conformance 测试；Driver 的 transcript 录制回放落在同一套设施上。
8. **CloudEvents 参考**：跨进程边界（HTTP Channel、未来 remote driver）时信封向 [CloudEvents](https://cloudevents.io/) 对齐（id/source/type/time），进程内保持简单结构，序列化时再映射。

## 5. 来源

- [Claude Agent SDK overview（消息类型）](https://www.mintlify.com/vineetagarwal-code/claude-code/sdk/overview)
- [Claude Agent SDK 流式输出指南](https://heyclau.de/entry/guides/streaming-output-from-claude-agent-sdk-agents)
- [ACP v2 RFC：tool_call_update upsert](https://agentclientprotocol.com/rfds/v2/tool-call-updates)
- [Spring AI Community：ACP update types](https://springaicommunity.mintlify.app/acp-java-sdk/tutorial/06-update-types)
- [acpbox：ACP 与 Chat Completions 的 API 映射](https://github.com/EvilFreelancer/acpbox/blob/main/docs/api-mapping.md)
- [Everruns：Canonical Framework events（durable/ephemeral 分裂）](https://docs.everruns.com/framework/canonical-events/)
- [KreamEdge：SSE in Production（投递保证的难点清单）](https://kreamedge.com/sse-signal-feed-event-streaming/)
- [kairo-be：Why Redis Streams not Pub/Sub](https://github.com/anhminhnguyen3110/kairo-be/blob/main/README.md)
- [developersdigest：The Log Is the Agent（事件溯源进入 agent）](https://www.developersdigest.tech/blog/log-is-the-agent-event-sourced-ai)
- [Stacklok meCatl #821：CursorEventLog 抽象](https://github.com/stacklok/mecatl/issues/821)
- [CloudEvents 规范](https://cloudevents.io/)
