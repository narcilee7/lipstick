# 2026 Harness 接入协议调研：Pi RPC / Codex App Server / Claude Code / ACP

调研日期：2026-12-12
状态：初版
关联：架构文档 Harness Contract 设计（`documents/archirecture/2026-12-12.md` 第 2–5 节）的依据文档。

## 1. 调研问题

lipstick 的 Harness Contract（Provider / Runtime / Session / Run、CapabilitySet、事件模型）是凭空设计的，还是用真实协议的"最大公约数 + 能力差异"设计的？本调研逐一拆解四个主流接入协议，回答：

1. 它们在传输、会话模型、事件流、审批、能力协商上各自怎么做？
2. 哪些设计点已收敛（可进最小契约），哪些是差异（只能靠可选能力接口）？
3. lipstick 的接口设计需要为哪些"坑"预留结构？

## 2. 全景对比

| 维度 | Pi RPC | Codex App Server | Claude Code（headless / SDK） | ACP |
| --- | --- | --- | --- | --- |
| 出品 | earendil-works（badlogic），MIT | OpenAI | Anthropic | Zed + JetBrains，开放规范 |
| 传输 | stdin/stdout JSONL | stdin/stdout JSONL（WebSocket 实验性） | stdin/stdout NDJSON（stream-json） | JSON-RPC 2.0 over stdio |
| 消息框架 | 自研 type 标签记录（command/response/event） | 类 JSON-RPC 2.0（线上省略 `jsonrpc` 字段） | NDJSON 事件 + `session_id` | 标准 JSON-RPC 2.0 |
| 进程模型 | 一进程一活跃 Session，可 `switch_session` | 一进程多 Thread（线程即会话） | 一进程一会话，`--resume` 续 | Agent 通常作为 Client 的子进程 |
| 会话结构 | **追加式树**：entry 带 `id`/`parentId`，原生 fork/clone | Thread → Turn → Item 三级 | 不透明 transcript，按 `session_id` 恢复 | Session，可 `session/load` 恢复 |
| 中途注入 | `steer` / `follow_up`，队列模式可配 | `turn/steer` | SDK interrupt + 续问；stream-json 输入协议 | `session/cancel` 后重发（无 steer） |
| 审批 | Extension UI 双向记录（通用隧道） | `serverRequest/approval` 服务器→客户端请求 | SDK permission callback / 权限模式 | 权限请求（客户端方法） |
| 能力协商 | 无显式协商，文档即契约 | `initialize` 声明 capabilities + `experimentalApi` 门控 | CLI flag 面（静态） | `initialize` 广告 capabilities，版本协商 |
| 自描述 | 文档 + `rpc-types.ts` | **`generate-json-schema` / `generate-ts`**，随二进制版本生成 | flag 文档（版本间常变） | JSON Schema 规范 + TCK 兼容性测试套 |

## 3. Pi RPC（earendil-works/pi）

来源：[rpc.md](https://github.com/earendil-works/pi/blob/main/packages/coding-agent/docs/rpc.md)、[rpc-commands.md](https://github.com/earendil-works/pi/blob/main/packages/coding-agent/docs/rpc-commands.md)。Pi 仓库已从 badlogic/pi-mono 迁到 earendil-works/pi，`pi --mode rpc --no-session` 启动。

**协议结构**：四类记录——stdin command、stdout response、stdout session event、双向 extension UI 记录。command 可带 `id`，response 按 id 关联（异步处理，不能靠顺序）。

**生命周期语义（对 lipstick 极有参考价值）**：

- `prompt` 的 response 只表示**被接受**（`disposition: started | queued | handled`），不代表完成；完成要等事件流里的 `agent_end`（单次 agent run 结束）与 `agent_settled`（不会自动继续，含重试/compaction/恢复之后）。这个两级"结束"语义比单一 Run 完成更真实。
- 事件订阅要先于 prompt 发送，否则可能错过快速完成。

**中途注入三件套**：`steer`（当前 turn 的工具调用执行完后、下次 LLM 调用前送达）、`follow_up`（agent 完全停止后送达）、`abort`（等 idle 再响应）。配合 `set_steering_mode` / `set_follow_up_up_mode`（`all` vs `one-at-a-time`）。交互式 Esc 的标准实现：`clear_queue` + `abort` + 把取回的文本放回编辑器。

**会话模型**：session 文件是追加式树，entry 带稳定 `id`/`parentId`，`fork`（从历史消息分支出新 session）、`clone`（当前位置复制）是一等命令。`get_entries` 支持 `since` 游标——**entry id 即持久游标**，跨客户端重启可增量同步，`leafId` 一次往返判断活跃分支是否移动。这是对 lipstick"Session 事件追加日志 + seq 游标"设计最直接的外部验证。

**其他**：`bash` 命令（执行并把输出注入上下文，可 `excludeFromContext`，可流式）、`set_model`/`cycle_model`、`compact`（手动压缩，返回 summary + token 统计）、`set_auto_compaction`/`set_auto_retry`、`get_session_stats`（contextUsage 百分比）、`get_commands`（发现 skills/模板/扩展命令，`/skill:name` 展开）。

**坑**：JSONL 必须严格按 LF 切分——Node `readline` 会把 JSON 字符串内合法的 U+2028/U+2029 当行边界；stdout 只出协议记录，日志走 stderr；文档明确"`pi --help` 是所装版本的权威"——协议随版本演进。

## 4. Codex App Server

来源：[openai/codex app-server README](https://github.com/openai/codex/blob/main/codex-rs/app-server/README.md)（84KB，大量实验特性）、[Daniel Vaughan 协议拆解](https://codex.danielvaughan.com/2026/03/28/codex-app-server-json-rpc-protocol/)。`codex app-server --listen stdio://` 启动。

**三级模型**：Thread（持久对话，跨进程重启可 resume）→ Turn（一次用户输入 + 全部 agent 工作，是中断和回滚的单位）→ Item（turn 内的原子输出单元：消息 delta、shell 命令、文件修改、工具调用、推理笔记）。**Turn 是"可回滚单位"**——`thread/rollback` 丢弃最后 N 个 turn，这在四个协议里独一无二。

**事件流**：`turn/started` → `item/started(reasoning)` → `item/agentMessage/delta ×N` → `item/started(commandExecution)` → `outputDelta ×N` → `item/completed` → `item/started(fileChange)` → `turn/diff/updated`（全 turn 合并 diff，省得客户端自己拼）→ `turn/completed`。每个 item 严格遵循 started → deltas → completed 生命周期——这正是 lipstick 规范事件核心的形状。

**审批是反向 JSON-RPC**：服务器向客户端发 `serverRequest/approval` 请求（这是协议双向性的体现），decision 枚举丰富：`accept` / `acceptForSession` / `acceptWithExecpolicyAmendment` / `applyNetworkPolicyAmendment` / `decline` / `cancel`，之后发 `serverRequest/resolved` 通知确认。

**客户端可控性设计（对 Host 设计有直接启发）**：

- `optOutNotificationMethods`：初始化时按连接退订噪音事件（CI 场景只留 `turn/completed`）。
- 重连重放：`thread/resume` 后，对未完成 item 补发 `item/started`（含已流式文本 + 命令输出的**最近 20000 字符**尾巴）。best-effort，客户端要容忍乱序。
- v2 文件系统 RPC（`experimentalApi` 门控）：`fs/readFile` / `fs/writeFile` / `fs/watch`（目录变更通知）/ `fs/createUniqueDirectory`，与 agent 工具执行独立——客户端可直接读写 agent 的世界、做响应式 UI。

**企业特性（信号意义大于细节）**：托管 `requirements.toml` 前缀规则 + `decision = "prompt-user"` 人工检查点（session 级批准不满足，必须新鲜决策）；`thread/memory/read` 返回 thread 记忆摘要——OpenAI 在协议层暴露 memory 了。

**工程实践**：`initialize`/`initialized` 两步握手；schema 由二进制自描述（`generate-ts` / `generate-json-schema`，**随版本 pin**，升级必须重新生成）；`-32001` 过载错误要求指数退避；二进制版本与 SDK 版本必须严格匹配（Go SDK 见 [Zealbase/codex-app-server-go](https://github.com/Zealbase/codex-app-server-go)）；线上省略 `jsonrpc:"2.0"` 头，client 不能硬断言。

## 5. Claude Code（headless 与 Agent SDK）

来源：[Headless Mode 指南](https://www.buildthisnow.com/blog/guide/development/claude-code-headless-mode)、[TIMO Labs CLI 参考](https://www.timolabs.dev/certifications/developer-foundations/claude-code-operation)、[HarnessRouter：Claude Code as a Service](https://harnessrouter.ai/blog/claude-code-as-a-service)、[IT-Labs 协议调研](https://www.it-labs.in/ai-automation/research/agent-communication/)。

**三个接口层**：交互 TUI / `claude -p` headless / Agent SDK（TS `@anthropic-ai/claude-agent-sdk`、Python `claude-agent-sdk`）。SDK 本质是 spawn 捆绑 CLI、用 JSON lines 对话，支持流式输入、interrupt、session resume/fork、**custom tools 以进程内 MCP server 形式**注入、hooks、permission callback。

**headless 要点**：

- `--output-format stream-json` 出 NDJSON 事件（`--verbose` 更全，`--include-partial-messages` 出 token 级 delta）；`json` 格式返回 `result` + `session_id` + cost/usage，可配 `--json-schema` 拿结构化输出。
- `--input-format stream-json`：**双向 NDJSON 协议**，可做多轮、长生命周期会话——lipstick 驱动 Claude 应走这条而非 `-p` 一次性。
- 会话恢复：`--resume <session_id>` / `--continue`。
- 权限：`-p` 默认 Manual 模式（白名单外全拒），`--permission-mode`、`--allowedTools`/`--disallowedTools`（支持 `Bash(rm *)` 前缀模式）、`--permission-prompts none`（被拒不等待、直接继续出报告）。SDK 则支持真 permission callback（交互式审批的正道）。
- `--bare`：跳过 hooks/plugins/skills/MCP/CLAUDE.md 全部发现，官方称"未来可能成为 `-p` 的默认"——对 lipstick 是好事：绑定阶段可以精确控制注入什么。
- 已知风险：flag 行为在版本间变化（HarnessRouter 明确提醒）；headless 会话说"不会在会话间持续存在"，wrapper 多租户会串上下文。

## 6. ACP（Agent Client Protocol）

来源：[官方 Overview](https://agentclientprotocol.com/protocol/v1/overview)、[JetBrains 介绍](https://www.jetbrains.com/acp/)。定位"AI 编码 Agent 的 LSP"：编辑器/IDE 与 Agent 之间的开放标准，JSON-RPC 2.0，Agent 通常作为 Client 子进程运行。

**流程**：`initialize`（版本与能力协商）→ 需要则 `authenticate` → `session/new` 或 `session/load` → `session/prompt` → Agent 发 `session/update` 通知 + 向 Client 发文件操作/权限请求 → `session/cancel` → turn 结束带 stop reason 的 response。

**双向性设计**：Client 也实现方法——`fs/read_text_file`、`fs/write_text_file`，以及 terminal 能力组（`terminal/create` / `wait` / `kill` / `release` / `output`）。即"Agent 借用宿主的世界"：Agent 本身可以没有终端，通过协议用 Client 提供的终端。这是 ACP 与 Codex 最不同的哲学：**ACP 把环境访问做成协议方法，Codex 把环境访问做进 harness 进程内**。

**扩展性**：`_meta` 字段、下划线前缀自定义方法、initialize 广告自定义 capability；有版本协商规范和 **TCK（Test Compatibility Kit）** 兼容性测试套。

## 7. 横向结论：对 lipstick Harness Contract 的设计含义

### 7.1 已收敛（进最小契约）

1. **传输全收敛**：四个协议都是"spawn 子进程 + 换行分隔 JSON"。lipstick 以进程边界为默认假设成立。
2. **事件都有 started → deltas → completed 生命周期的 item 结构**（Codex 最严格，Pi 较松散，Claude stream-json 类似，ACP 是 session/update 大杂烩）。lipstick 的规范事件核心按这个形状定。
3. **中途干预是标配**：Pi `steer`、Codex `turn/steer`、Claude SDK interrupt——Steering 从"可选能力"升级为"准核心能力"，只是语义深浅不同（建议 CapabilitySet 里细分为 `steer` / `steer_with_queue`）。
4. **审批全是反向通道**：四个协议都用"服务器→客户端"的请求表达审批。lipstick 的 PolicyEngine + Driver 双向翻译设计正确，且 Codex 的 decision 枚举（含 `acceptForSession`、策略修正案）值得抄进 canonical ApprovalDecision。
5. **会话恢复都靠不透明引用**（Pi session 文件路径、Codex threadId、Claude session_id、ACP sessionId）——lipstick `SessionRef` 不透明 + per-driver 编码，确认正确。

### 7.2 保留为可选能力接口

- Fork/Rollback：Codex `thread/fork|rollback` 与 Pi `fork|clone` 语义不同（分支 vs 撤销），lipstick 层只能保"创建分支会话"的弱语义。
- 模型切换：Pi `set_model`、Claude SDK 支持；Codex/ACP 较弱。`ModelSwitchable` 保留可选。
- Compaction 控制：Pi 暴露 `compact` + auto 开关，其他没有——作为可选接口或事件透传。
- 宿主文件/终端 RPC（ACP、Codex v2）：这是 Client 侧能力，lipstick 的 Environment 注入不依赖它，但 Channel 层做 IDE 集成时会需要——记为 Channel 的可选后端，不进 Harness 契约。

### 7.3 必须预留结构的坑

1. **两级结束语义**：Pi 的 `agent_end` vs `agent_settled` 说明"一次 Run 结束"和"Session 归于平静"不是一回事。lipstick `RunHandle.Wait()` 是前者，应另设 session 级 settled/idle 事件——否则 Driver 会在 compaction/retry 场景误报完成。
2. **版本是moving target**：四家协议全部随版本漂移（Pi "pi --help 是权威"、Codex schema 随二进制 pin、Claude flag 常变、ACP 有版本协商）。结论：Conformance Suite 必须基于**录制 transcript 回放**而非 live 调用；Driver 必须 pin 版本并声明兼容范围。
3. **声明 ≠ 生效**：Codex 的 `experimentalApi` 门控、能力随配置变化。CapabilitySet 必须是 Runtime 启动后的生效值，且 Conformance Suite 负责验证声明真实性。
4. **换行分隔 JSON 的解析陷阱**：LF 切分、不要按 Unicode 行分隔符、stdout 与 stderr 分离——internal/transport 实现时写进测试。
5. **重连重放**：Codex 补发 item/started + 2 万字符尾巴、Pi 的 `since` 游标——lipstick 的 Session 事件日志若做全量持久化，Supervisor 重绑定后可以由 Host 层重放补齐，把"best-effort 重放"的不一致性收敛到一处。

### 7.4 对架构文档的具体修订建议

1. `CapabilitySet` 增加 `SteerQueue`（队列式 steer）、`Compaction`；`Approval` 细分为 intercept/observe（见形态调研第 3 节）。
2. `RunHandle` 之外增加 session 级 `Settled` 事件（或 `WaitIdle`）。
3. `ApprovalDecision` 枚举参考 Codex：`allow / allow_once / allow_session / deny / cancel`，修正案类决策（`acceptWithExecpolicyAmendment`）留扩展位。
4. Driver 契约增加：`PinVersion() string` 与 `SupportedRange()`，注册时声明兼容的 harness 版本。
5. SessionRef 文档明确"per-driver 不透明编码"，并给出三家的映射示例（路径 / threadId / session_id）。
6. 事件核心类型表加入"两级结束"：`turn_completed`（Run 级）与 `session_settled`（Session 级）。

## 8. 相邻协议备忘（后续调研）

- **A2A（Google）/ IBM ACP / AGNTCY Agent Connect Protocol（思科）**：agent 间通信协议，名称都与 ACP 撞车。留给 Delegation 维度调研，勿在此展开。
- **MCP**：已是 lipstick 计划内的工具协议，无需调研，按现状接入。

## 9. 来源

- [earendil-works/pi rpc.md](https://github.com/earendil-works/pi/blob/main/packages/coding-agent/docs/rpc.md)
- [earendil-works/pi rpc-commands.md](https://github.com/earendil-works/pi/blob/main/packages/coding-agent/docs/rpc-commands.md)
- [openai/codex app-server README](https://github.com/openai/codex/blob/main/codex-rs/app-server/README.md)
- [Daniel Vaughan: The Codex App-Server JSON-RPC Protocol](https://codex.danielvaughan.com/2026/03/28/codex-app-server-json-rpc-protocol/)
- [Codex app-server 协议实战（CSDN）](https://blog.csdn.net/gitblog_00758/article/details/155088375)
- [AI Native: Codex App Server 完全解説](https://www.ai-native.jp/blog/openai-codex-app-server-json-rpc-integration-guide)
- [Zealbase/codex-app-server-go](https://github.com/Zealbase/codex-app-server-go)
- [Build This Now: Claude Code Headless Mode](https://www.buildthisnow.com/blog/guide/development/claude-code-headless-mode)
- [TIMO Labs: Claude Code Operation](https://www.timolabs.dev/certifications/developer-foundations/claude-code-operation)
- [HarnessRouter: Claude Code as a Service](https://harnessrouter.ai/blog/claude-code-as-a-service)
- [IT-Labs: How Claude Code Agents Communicate](https://www.it-labs.in/ai-automation/research/agent-communication/)
- [Agent Client Protocol Overview](https://agentclientprotocol.com/protocol/v1/overview)
- [JetBrains: Agent Client Protocol](https://www.jetbrains.com/acp/)
