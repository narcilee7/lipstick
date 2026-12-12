# Harness 能力面与 Gap 分析

- 日期：2026-12-12
- 依据：[harness 契约](../../harness/harness.go)、[Harness 协议调研](../research/2026-12-12-harness-protocols.md)、[ADR-0006](../decisions/0006-driver-everything.md)、三个 driver 的代码与真机联调记录
- 状态：待评审

## 0. 怎么读这份文档

每个能力有三个独立的问题，混在一起就会得出"支持/不支持"这种没用的话：

| 问题 | 记法 |
| --- | --- |
| 引擎本身能不能做？ | `native` / `partial` / `none` |
| 我们的契约能不能表达？ | 契约有 / 契约缺 |
| 我们的 driver 实现了吗？ | 已实现 / 未实现 / **声明了但没实现（假声明）** |

第三列最危险：上层会按声明做决策，假声明等于静默降级。ADR-0006 已把"能力诚实"定为硬门槛，本文第 3 节按这条规则审计。

## 1. 契约现状

```go
Provider    Info()                         // Name/Version/Pinned/SupportedRange/Declared
            Start(RuntimeSpec) Runtime
Runtime     Capabilities() CapabilitySet   // 契约说"启动后探测的生效值"
            NewSession(SessionSpec) BoundSession
            Close()
BoundSession Ref() SessionRef              // 不透明，per-driver 编码
             Run(Input) RunHandle
             Close()
RunHandle    Events() <-chan Event          // 只承诺 turn 级完成
             Wait() RunResult
             Cancel(ctx)                   // 协作式软取消

// 可选能力接口
Resumable         Resume(SessionRef) BoundSession
Forkable          Fork(ForkSpec{Source, At})
Steerable         Steer(Input)
Interruptible     Interrupt()
ModelSwitchable   SetModel(ModelRef)
CompactionControl Compact(instructions) CompactionResult
```

### 契约本身的缺口

| # | 缺什么 | 为什么是缺口 |
| --- | --- | --- |
| C1 | **审批不是契约的一部分**。每个 driver 各自定义（codex 有 `ApprovalHandler` Options 字段，pi 完全没有，claude 只能 observe） | 审批是产品核心（"约束后果"），不能是 per-driver 的偶然实现 |
| C2 | **没有引擎版本探测**。`Info().Version` 填的是协议名（`rpc` / `app-server` / `stream-json`），不是引擎版本；`PinnedVersion`/`SupportedRange` 全空 | 协议是 moving target，无法判断"这个二进制还兼容吗" |
| C3 | **`Capabilities()` 返回全局静态变量**，三个 driver 都是 `return capabilities` | 架构要求"启动后探测"，静态声明就是猜。codex 的 `experimentalApi` 门控、claude 的 permission mode 都会改变生效能力 |
| C4 | **没有会话级 idle / settled 查询**，只有一条 `session_state` 事件 | 两级结束语义缺一半：`Wait()` 只承诺 turn，调用方无法问"会话现在静不静" |
| C5 | **错误没有分类**（retryable / rate_limit / auth / unsupported / engine_crash） | 上层无法决定重试还是报错；现在只能匹配字符串 |
| C6 | **`Resume` 没有游标语义**：`SessionRef` 不透明是优点，但契约没说重绑后事件从哪补、能否重放 | 崩溃重绑是产品承诺（Phase 01 验收），缺语义就没法测 |
| C7 | **`Fork` 只有弱语义**（`At` 字段无人实现） | 分支会话与回滚是不同东西，契约没区分 |
| C8 | **工具注册没有生命周期**：`capability.Registry` 存在，但 driver 不消费；谁能注册、何时声明给引擎、如何撤销，没有契约 | MCP 注入现在只写进报告，没真的注入 |
| C9 | **没有 `Health()`/`Ping()`** | 宿主无法判断"进程活着但协议卡住" |
| C10 | **取消语义没有区分**：`Cancel` 同时指"停这个 turn"和"停这个会话" | pi 有 abort / clear_queue，codex 有 turn/interrupt，语义不同 |

## 2. 能力矩阵（契约 × 引擎 × 实现）

图例：✅ 有 · ◐ 部分 · ✗ 无 · ⚠️ **声明了但未实现** · — 不适用

| 能力 | pi | codex | claude | 契约现状 | driver 实现 |
| --- | --- | --- | --- | --- | --- |
| 传输：stdio + LF JSON | ✅ RPC | ✅ app-server | ✅ stream-json | ✅ `internal/transport` | ✅ 三家 |
| 版本协商 / pin | ◐ `--help` 即权威 | ✅ 二进制自描述 schema | ◐ flags 常变 | ✗ C2 | ✗ 全空 |
| Streaming | ✅ | ✅ | ✅ | ✅ | ✅ |
| 两级结束（turn / settled） | ✅ `agent_end` / `agent_settled` | ◐ 只有 turn | ◐ 只有 turn | ◐ 只有事件 | ◐ |
| Resume | ✅ session 文件 | ✅ `thread/resume` | ✅ `--resume` | ✅ `Resumable` | ✅ 三家实现了，**但宿主从不调用** |
| Fork / 分支 | ✅ fork/clone | ✅ `thread/fork` | ◐ SDK | ✅ `Forkable` | ⚠️ **三家都声明 `SessionFork: true`，无一家实现** |
| Steer（中途注入） | ✅ 队列模式 | ✅ `turn/steer` | ✗ | ✅ `Steerable` | ✅ pi/codex |
| Interrupt | ✅ | ✅ | ✅ | ✅ `Interruptible` | ✅ 三家 |
| 审批（拦截并裁决） | ◐ 需扩展 UI | ✅ 双向请求 | ◐ permission mode | ✗ C1 | ◐ codex 有，pi 无，claude 只能观察 |
| 审批决策枚举 | ◐ | ✅ 含 execpolicy 修正案 | ◐ | ✅ canonical 枚举 | ✅（codex 翻译） |
| 沙箱策略注入 | ✗ | ✅ `sandboxPolicy` | ◐ 权限模式 | ◐ `SessionSpec` 无字段 | ⚠️ codex 声明 true，**无处传** |
| 自定义 system prompt | ✗（无 RPC 机制） | ✅ `developerInstructions` | ✅ `--append-system-prompt` | ✅ `SessionSpec.SystemPrompt` | ✅ 三家（pi 走 AGENTS.md） |
| Skills 注入 | ✅ workspace 文件 | ✗（内联成文本） | ✅ 原生目录 | ✅ 资源投影 | ✅（codex 报 lossy） |
| 工具注入（MCP） | ✅ 配置 | ✅ 配置 | ✅ `.mcp.json` | `capability.Registry` 存在 | ⚠️ 三家声明 `CustomTools: true`，**注入未接线** |
| 模型切换（会话内） | ✅ `set_model` | ◐ | ◐ | ✅ `ModelSwitchable` | ⚠️ pi 声明 `ModelSwitch: true`，**无实现** |
| Compaction 控制 | ✅ `compact` | ✗ | ✗ | ✅ `CompactionControl` | ⚠️ pi 声明 `Compaction: true`，**无实现** |
| 用量 / 成本 | ✅ stats | ✅ usage | ✅ usage | ◐ `UsagePayload` | ◐ 三家部分映射 |
| 历史读取 / 回滚 | ◐ | ✅ `thread/rollback` | ◐ | ✗ | ✗ |
| 事件规范化（item 生命周期） | ◐ | ✅ 最严格 | ◐ | ✅ 核心事件 | ◐ 三家不一致 |
| transcript 一致性套件 | — | — | — | ✗ `conformance/` 无 harness 套件 | ✗ 只有各家自己的 stub 测试 |

## 3. 假声明清单（按 ADR-0006 必须立即修）

这些不是"待实现"，是"已经在骗上层"：

| # | 声明 | 实际 | 影响 |
| --- | --- | --- | --- |
| F1 | pi `SessionFork: true`、codex `SessionFork: true` | 无 `Fork` 实现 | 上层若按能力选分支会话，运行期才发现不可用 |
| F2 | pi `ModelSwitch: true` | 无 `SetModel` | 会话内切换模型静默失效 |
| F3 | pi `Compaction: true` | 无 `Compact` | 压缩请求无人处理 |
| F4 | codex `SandboxPolicyInjection: true` | `SessionSpec` 无沙箱字段 | 沙箱策略永远到不了引擎，隔离被高估 |
| F5 | 三家 `CustomTools: true` | 工具注入未接线 | 定义了 MCP 工具但引擎看不到 |
| F6 | 三家 `Capabilities()` 返回静态常量 | 未探测 | C3 的具体表现 |

修法二选一：**补齐实现**，或**降级声明并在报告里标注**。不能留。

## 4. 驱动实现缺口（非假声明，但缺）

| 引擎 | 缺口 |
| --- | --- |
| pi | 系统提示词机制未知（需查 `--help` 或协议）；审批拦截未接（当前 observe 都算不上）；resume 与 fork 的 session 文件语义未验证；contextUsage 未映射 |
| codex | 审批决策里的 `acceptWithExecpolicyAmendment` / `applyNetworkPolicyAmendment` 未翻译成沙箱修正案；`thread/rollback` 未接；重连补发（20000 字符尾巴）未实现；schema 随二进制漂移，需要 pin + conformance |
| claude | 无 steer（设计如此）；审批只能 observe，`permission callback` 未用；fork 未验证；`--bare` 与 auth 的取舍已记录（ADR-0010 修订） |

## 5. 宿主侧缺口（契约有了但没人用）

| # | 缺口 | 影响 |
| --- | --- | --- |
| H1 | **宿主从不调用 `Resume`**：`OpenSession` 永远 `NewSession` | "重绑"承诺未兑现；`--session` 只是复用了 lipstick 的 ID |
| H2 | 崩溃重绑没有策略（重启进程？重试几次？失败后怎么办） | Phase 01 验收项 |
| H3 | 没有 `Health`/心跳，无法区分"慢"和"卡死" | 长任务场景必需 |
| H4 | 事件落库与订阅之间没有"先落库再发布"的一致性测试（代码上有，测试没有） | 回放正确性靠运气 |
| H5 | MCP 工具未注入：`capability.Registry` 与 driver 之间没有桥 | C8/F5 的落地处 |
| H6 | 沙箱策略未进入 `SessionSpec` | F4 的落地处 |

## 6. 建议顺序（按依赖，不按大小）

**P0 — 契约定稿（先设计，不动引擎）**

1. 审批进契约（C1）：`Approvals() ApprovalHandler` 或 `BindApprover(h)`，统一 pi/codex/claude 三条路径。
2. 版本与探测（C2/C3）：`Info().PinnedVersion` 真实化 + `Runtime.Probe()`（或 Start 后填充 Capabilities），让 CapabilitySet 变成"实测值"。
3. 错误分类（C5）：`protocol.ErrKind` 枚举 + driver 映射，重试策略才有依据。
4. 会话级 idle（C4）：`WaitIdle(ctx)` 或 `SessionState()`，补上两级结束的另一半。
5. 取消语义拆分（C10）：`CancelTurn` / `CloseSession`。
6. 假声明收敛（F1–F6）：补实现或降声明，**不允许保留**。

**P1 — 把已有契约真正用起来**

7. 宿主接入 `Resume` + 重绑策略（H1/H2），用 transcript 录制验证"崩溃后事件可重放"。
8. 工具注入接线（H5/C8）：`capability.Registry` → 各引擎配置注入（claude `.mcp.json`、codex/pi 配置文件），未注入则报 emulated。
9. 沙箱策略进 `SessionSpec`（H6/F4），codex 先行，claude/pi 报 emulated。

**P2 — 一致性与观测**

10. `conformance/harness`：基于录制 transcript 的共享套件（版本 pin 的前提），三个 driver 跑同一套断言。
11. 事件规范化对齐（item 生命周期、tool_call upsert、usage 归一）。
12. Fork/rollback 弱语义定稿（C7）：只承诺"创建分支会话"，不承诺撤销。

## 7. 每项的验证方式

| 类型 | 手段 |
| --- | --- |
| 契约 | 编译期接口断言 + fake driver 必须实现全部可选接口（编译即测） |
| 驱动 | `conformance/harness` transcript 回放；每个能力一条断言 |
| 真机 | 三引擎跑同一份定义（已有脚本化流程），断言能力矩阵与实测一致 |
| 声明真实性 | 一个测试遍历 `Capabilities()` 与"实现了哪些可选接口"，不一致即失败 |

最后一条值得单独说：**能力声明应该能从接口实现推出来**，而不是手写常量。如果做不到，至少要有测试把两者钉在一起——否则 F1–F6 这类漂移会反复发生。
