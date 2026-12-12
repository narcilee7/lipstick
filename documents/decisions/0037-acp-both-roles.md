# ADR-0037：ACP 同时作委派协议与集成协议（双角色 + 映射规则 + 落地顺序）

- 日期：2026-12-12
- 状态：accepted（原编号 0011，与「每轮上下文装配」冲突；0034、0036 相继被并发决策占用，最终编为 0037）
- 关联：[架构 v2](../archirecture/2026-12-12-v2.md) §11（委派定案 ACP）、[harness gap](../capabilities/2026-12-12-harness-gap.md)、[Agent 运行时调研](../research/2026-12-12-agent-runtimes.md)、[ADR-0003](./0003-compose-not-build.md)
- 明确排除：人类多人协作（共享会话/多主体审批/记忆分区）不做。协作轴只有 Agent ↔ Agent。

## 背景

我们结束了"协作是 agent 协作还是人协作"的讨论：**只做 agent 协作，走 ACP**。人协作（多人共享一个会话、按 principal 分权、共享/私有记忆分区）不做——它需要一整套权限模型，而收益集中在团队产品形态，不是当前阶段的目标。

同时，ACP 已经不只是"编辑器连 agent"的协议了。抓取 `agentclientprotocol/agent-client-protocol` v1 schema（2026-12）后可以看到它的方法面：

```
agent 侧（client → agent）
  session/new · prompt · cancel · load · resume · fork · list · close · delete
  session/archive · unarchive · rewind · set_mode · set_config_option · set_title
  session/status · options · auth/* · providers/* · quota/*

client 侧（agent → client，反向调用）
  session/update（通知） · session/request_permission
  fs/read_text_file · fs/write_text_file
  terminal/create · output · wait_for_exit · kill · release
  elicitation/create · complete · mcp/message · notifications/progress
```

这解释了为什么我们必须做它：**ACP 的每一块都正好落在我们已经建好的端口上**。

| ACP 概念 | 我们已有的对应物 |
| --- | --- |
| `session/new{cwd, additional_directories, mcp_servers, system_prompt}` | `harness.SessionSpec{WorkDir, Env, Args, SystemPrompt, …, Model}` + `resource/binder` 的投影结果 |
| `session/prompt` | `host.Submit(sessionID, protocol.Input)` |
| `session/update`（`SessionUpdate` 枚举） | `protocol.Event` 的 canonical 事件 |
| `session/request_permission{options: allow_once/allow_always/reject_once/reject_always}` | `gateway` 的 `approval_request` + `ApprovalDecision` |
| `fs/read_text_file`、`fs/write_text_file` | `environment.FileAccess` |
| `terminal/create|output|kill` | `environment.CommandRunner` + `sandbox` 的进程包装 |
| `session/cancel` | `harness.RunHandle.Cancel` |
| `session/fork|resume|rewind` | `harness.Forkable` / `Resumable`（已声明，未实现） |
| `session/set_mode|set_config_option` | `harness.ModelSwitchable` + 待补的 mode 概念 |

换句话说：ACP 不是"再学一个协议"，而是**我们已经有的能力的对外/对下接线口**。

## 决策

### 1. 双角色，各自的目的

**A. lipstick 作为 ACP Client（委派向下）**

- 场景：我们的 agent 把子任务交给外部 ACP agent（pi/codex/claude 之外的任意 agent），或把工具执行外包给一个更强的环境。
- 我们提供 client 侧能力：`fs/*` 与 `terminal/*` 由我们的 **Environment + Sandbox** 实现——**外部 agent 的工具调用在我们控制的边界里执行**。这是组合能力的实感：ACP agent 借用我们的沙箱与文件访问。
- 我们消费 `session/update`，写进我们的 `EventLog`：外部 agent 的会话在我们这里同样是可重放、可审计的。

**B. lipstick 作为 ACP Agent Server（集成向上）**

- 场景：编辑器（Zed 等）、或其他编排器把 lipstick 当一个 ACP agent 用；我们暴露的是**带资源投影、带审批边界、带记忆**的会话。
- 我们实现 agent 侧方法；`session/update` 由事件总线推送；`request_permission` 由我们的审批 broker 回答（无人在线时按 `approvals` 模式自动裁决，这是我们的差异化）。

### 2. 事件映射是契约，不是顺手翻译

`SessionUpdate` 比我们的 `protocol.Event` 更细，映射必须成文：

| ACP `SessionUpdate` | 我们的 canonical 事件 | 备注 |
| --- | --- | --- |
| `AgentMessageChunk` | `text_delta`（ephemeral） | 落库由 host 汇总成 `agent_message` |
| `AgentThoughtChunk` | `thought_delta` | ephemeral |
| `UserMessageChunk` | —（入站回显） | 只用于 UI 回放，不落我们的日志 |
| `ToolCall` / `ToolCallUpdate` | `tool_call`（按 `tool_call_id` upsert） | 与我们既有 upsert 语义天然一致 |
| `UsageUpdate` | `usage` | 字段归一 |
| `CurrentModeUpdate` / `ConfigOptionUpdate` | `session_state`（detail 携带 mode） | |
| `SessionRewound` | `session_state` + 待加的 `rewind` 事件 | 需要在协议里新增 |
| `SubagentUpdate` | 待加：`subagent` 事件 | ACP 自己就模型化了子 agent，正好支撑委派可见性 |
| `Notice` / `AvailableCommandsUpdate` / `PromptSuggestionsUpdate` / `CursorUpdate` | 透传（`Raw` 保留） | 不进 canonical 核心 |
| `Plan*` / `Compaction*` | 待定（透传优先） | 我们的模型暂无计划/压缩语义 |

反向（我们 → ACP）：`approval_request` → `session/request_permission`，`tool_call` → `ToolCall`，`turn_completed` → prompt 响应结束。

### 3. 权限枚举要扩

ACP 只有四档：`allow_once / allow_always / reject_once / reject_always`。我们的 `ApprovalDecision` 有 `allow / allow_once / allow_session / deny / cancel`。

结论：映射表固定下来，不要试图把两边枚举强行对齐（我们的 `cancel` 与 `allow_session` 在 ACP 里没有直接对应）：

| 我们的决策 | ACP 选项 |
| --- | --- |
| `allow_once` | `allow_once` |
| `allow_session` → 本次会话记住 | `allow_always`（作用域由我们在本地收窄） |
| `allow` | `allow_once`（ACP 无"永久允许"语义） |
| `deny` | `reject_once` |
| `cancel` | `reject_once` + 结束 turn |

**注意**：`allow_always` 在 ACP 里是"记住这个选择"，我们落地时必须把它收窄为**当前会话**——否则外部 agent 会记住一个我们没批准过的范围。

## Gap（按依赖排序）

| # | Gap | 影响 | 归属 |
| --- | --- | --- | --- |
| A1 | 没有 ACP 包：既无 client 也无 server | 一切从零 | 新增 `acp/` |
| A2 | `SessionSpec` 缺 `AdditionalDirs`；`mcp_servers` 只有投影产物、没有结构化入参 | `session/new` 无法完整映射 | harness 契约 |
| A3 | `environment` 缺 `fs/read_text_file`、`write_text_file` 的**权限化**包装（路径越界必须拒） | 作为 client 会把沙箱边界漏掉 | environment |
| A4 | `terminal/create|wait_for_exit|kill|release` 的会话级生命周期缺失（`CommandRunner` 是单次执行） | 外部 agent 的长命令无法托管 | environment + sandbox |
| A5 | 审批没有"绑定到某个外部 session"的路由（`ApprovalID` 是全局的） | 多委派时决策会串台 | gateway/host |
| A6 | 会话管理 API 缺失：`session/list|status|fork|rewind|close` | 作为 server 无法响应编辑器 | host |
| A7 | `SessionRef` 与 ACP `SessionId` 的映射未定义（跨进程重启后要能对上） | resume 语义断裂 | host + storage |
| A8 | 事件缺 `plan`、`subagent`、`rewind` 三类 | server 侧推送能力不全 | protocol |
| A9 | 无 ACP 一致性测试（录制 transcript 回放） | 无法验证映射 | conformance |
| A10 | 无认证/凭据映射（ACP `auth/*`） | 远端 agent 场景受阻 | 后置 |

## 落地顺序

**P0 — Server 先行**（成本最低、验证最快）

1. `acp/` 包：JSON-RPC 2.0 over stdio（复用成熟实现，不手写，见 ADR-0003）
2. 实现 `initialize` + `session/new` + `prompt` + `cancel` + `session/update` 推送
3. `request_permission` 接我们的审批 broker；无人在线按 `approvals` 模式自动裁决
4. 验收：Zed（或 ACP 官方 client）连上来，问一句话，看到流式输出，触发一次审批

**P1 — Client 接入**（这才是"组合"的价值）

5. `fs/*` 与 `terminal/*` 由 Environment + Sandbox 实现，路径越界/网络策略一律拒绝
6. `session/update` → 我们的 `EventLog`，外部 agent 的会话可重放
7. 验收：我们的 agent 委派一个子任务给外部 ACP agent，事件进日志，审批仍由我们裁决

**P2 — 会话管理对齐**

8. `fork/rewind/resume/list/status` 补齐，与 harness 的可选接口对齐（`Forkable`/`Resumable` 已在契约里）
9. `protocol` 新增 `plan`/`subagent`/`rewind` 事件
10. `conformance/acp`：transcript 回放，双向各一套

## 不做

| 不做 | 理由 |
| --- | --- |
| 人类多人协作（共享会话、多主体审批、记忆分区） | 决策已明确排除；需要独立权限模型 |
| ACP 的 `auth/*`、`providers/*`、`quota/*` | 属于托管/计费面，等有真实需求 |
| 自己实现 JSON-RPC 与 ACP 类型 | ADR-0003：协议实现用成熟库/官方 schema 生成 |
| 把 `Plan` 强行塞进 canonical 核心事件 | 透传优先，等真有消费方再提升 |

## 后果

- 新增 `acp/` 包与 `conformance/acp`，host/gateway 增加"外部会话"的概念（`SessionID` 与 ACP `SessionId` 双向映射）。
- `approval_request` 需要携带来源（本地 run / 外部 ACP session），否则多委派场景会串台——这条要进协议。
- 我们的差异化在 Server 侧最明显：**别的 ACP agent 没有资源投影、没有沙箱、没有审批**；我们接上就能把这三样带给任何编辑器。
