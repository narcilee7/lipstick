# 能力优先：定义、测试、由 gap 反推实现

- 日期：2026-12-12
- 状态：提议（待评审）
- 关联：[Harness gap 分析](./2026-12-12-harness-gap.md)、[ADR-0006](../decisions/0006-driver-everything.md)、[愿景](../vision/vision-first.md)

## 0. 这份文档要解决什么

我们过去的做法是"发现缺一个功能 → 直接实现它"。结果是：

- 能力声明靠手写常量，和实现脱节（六条假声明就是这么来的）；
- 每个 driver 各写各的测试，没有一条断言跨引擎可比；
- gap 只存在于人的脑子和聊天记录里。

改成反过来：**先定义能力与它的验收测试，再让"没通过/没实现/声明不实"自动变成待办。**

一句话原则：

> **能力 = 契约钩子 + 声明规则 + 一条可执行的验收测试。** 三者缺一，这个能力就还没定义。

## 1. 能力的四元组

每一项能力（capability）由四部分组成：

```go
type Capability struct {
    Name     string   // "session.fork"
    Hook     string   // 契约钩子：可选接口 / 字段 / 调用点
    Declare  func(impl any) Support   // 声明规则：从实现推导，而非手写
    Tests    []string // 验收测试名（conformance 用例）
}

type Support int
const (
    Native Support = iota  // 引擎原生支持且已实现
    Emulated               // 通过别的机制近似实现，需在有损报告里声明
    Unsupported            // 引擎不支持（跳过测试，且声明必须为 false）
)
```

关键：**`Declare` 从实现推导**。例如 `session.fork` 的声明规则就是"实现了 `harness.Forkable`"。手写 `SessionFork: true` 从此不可能写错，因为它不再手写。

## 2. 三层验证

| 层 | 手段 | 证明什么 | 成本 |
| --- | --- | --- | --- |
| L1 契约 | fake driver 必须实现全部可选接口（编译期 + 一条测试） | "契约能表达这个能力" | 零 |
| L2 驱动 | `conformance/harness` 用录制 transcript 回放（无真二进制） | "driver 正确翻译了这个能力" | 中 |
| L3 真机 | 三引擎跑同一份定义（已有脚本化流程） | "引擎真的这么做" | 高，只在发布前 |

日常开发只跑 L1+L2；L3 作为发布门禁。**没有 L2 的能力不算已实现**——因为 L3 不可重复、不可 CI。

## 3. 能力清单（定义清单，按组）

图例：`钩子` = 契约里对应的接口/字段；`声明` = 可从什么推导；`测试` = conformance 用例名。

### A. 传输与进程

| 能力 | 钩子 | 声明 | 测试 |
| --- | --- | --- | --- |
| `transport.spawn` | `Provider.Start(RuntimeSpec{WorkDir,Env,Args,Model})` | 恒真（基础） | `driver/spawn/applies-env-cwd-args` |
| `transport.framing` | `internal/transport` | 恒真 | `framing/lf-only`、`framing/unicode-separators`、`framing/no-trailing-lf` |
| `transport.stderr` | `Proc.StderrTail()` | 恒真 | `driver/spawn/stderr-captured` |
| `transport.handshake` | `Start` 内握手 | 恒真 | `driver/init/handshake-ok`、`driver/init/handshake-timeout` |
| `transport.shutdown` | `Runtime.Close` | 恒真 | `driver/close/graceful-then-kill` |
| `version.detect` | `ProviderInfo.PinnedVersion/SupportedRange` | 二进制实际版本 | `driver/version/reported`（L3 才有意义） |

### B. 会话生命周期

| 能力 | 钩子 | 声明 | 测试 |
| --- | --- | --- | --- |
| `session.open` | `Runtime.NewSession(SessionSpec)` | 恒真 | `driver/session/open-applies-world` |
| `session.ref` | `BoundSession.Ref()` | 恒真 | `driver/session/ref-roundtrip` |
| `session.resume` | `harness.Resumable` | 实现该接口 | `driver/session/resume-continues` |
| `session.close` | `BoundSession.Close()` | 恒真 | `driver/session/close-idempotent` |
| `session.settled` | `WaitIdle`（**待加**）| 实现该接口 | `driver/session/settled-after-turn` |
| `session.fork` | `harness.Forkable` | 实现该接口 | `driver/session/fork-branches` |
| `session.rollback` | `Rollbacker`（**待加**）| 实现该接口 | `driver/session/rollback-undoes-turn` |
| `session.history` | `Historiable`（**待加**）| 实现该接口 | `driver/session/history-reads` |

### C. Run 与事件

| 能力 | 钩子 | 声明 | 测试 |
| --- | --- | --- | --- |
| `run.submit` | `BoundSession.Run(Input)` | 恒真 | `driver/run/submit-returns-handle` |
| `run.system_init` | 事件 | 恒真 | `driver/run/first-event-is-init` |
| `run.item_lifecycle` | 事件 | 恒真 | `driver/run/item-started-delta-completed` |
| `run.turn_completed` | `RunHandle.Wait()` | 恒真 | `driver/run/wait-resolves-at-turn-end` |
| `run.usage` | `UsagePayload` | 引擎是否上报 | `driver/run/usage-normalized` |
| `run.tool_upsert` | `ToolCallPayload` | 恒真 | `driver/run/tool-call-upsert-by-id` |
| `run.error_classified` | 错误分类（**待加**）| 恒真 | `driver/run/error-kind` |
| `run.backpressure` | `eventbus` 策略 | 恒真 | `driver/run/ephemeral-drops-durable-blocks` |
| `run.cancel_turn` | `RunHandle.Cancel` | 恒真 | `driver/run/cancel-turn` |

### D. 干预

| 能力 | 钩子 | 声明 | 测试 |
| --- | --- | --- | --- |
| `steer.single` | `harness.Steerable` + `Steering=="single"` | 接口 + 声明一致 | `driver/steer/inject-midturn` |
| `steer.queued` | 同上 + `"queued"` | 接口 + 声明一致 | `driver/steer/queued-behind-turn` |
| `interrupt` | `harness.Interruptible` | 实现该接口 | `driver/interrupt/stops-stream` |
| `model.switch` | `harness.ModelSwitchable` | 实现该接口 | `driver/model/switch-midsession` |
| `compaction.control` | `harness.CompactionControl` | 实现该接口 | `driver/compact/returns-summary` |

### E. 审批

| 能力 | 钩子 | 声明 | 测试 |
| --- | --- | --- | --- |
| `approval.bind` | `Approvals() ApprovalBinder`（**待加**）| 实现该接口 | `driver/approval/handler-consulted` |
| `approval.decisions` | `ApprovalDecision` 枚举 | 恒真 | `driver/approval/decision-roundtrip` |
| `approval.amendments` | `SandboxAmendment`（**待加**）| 实现该接口 | `driver/approval/amendment-applied` |
| `approval.observe` | 事件透传 | 恒真 | `driver/approval/outcome-observable` |

### F. 注入（资源投影的落点）

| 能力 | 钩子 | 声明 | 测试 |
| --- | --- | --- | --- |
| `inject.system_prompt` | `SessionSpec.SystemPrompt` | profile `SystemPromptNative` | `driver/inject/persona-applied`（L3 断言输出） |
| `inject.skills` | `SessionSpec.Args`/workspace | profile `Skills` 模式 | `driver/inject/skill-readable` |
| `inject.knowledge` | workspace 文件 | 恒真 | `driver/inject/knowledge-present` |
| `inject.memory` | workspace 文件 | memory 层产出 | `driver/inject/memory-materialized` |
| `inject.tools` | `capability.Registry`（**待接线**）| 接口 | `driver/inject/mcp-registered` |
| `inject.env` | `RuntimeSpec.Env` | 恒真 | `driver/inject/env-visible-to-child` |
| `inject.sandbox` | `SessionSpec.Sandbox`（**待加**）| 实现该接口 | `driver/inject/sandbox-policy-reaches-engine` |
| `inject.model` | `RuntimeSpec.Model`/`SessionSpec.Model` | 恒真 | `driver/inject/model-applied` |

### G. 宿主与持久化

| 能力 | 钩子 | 声明 | 测试 |
| --- | --- | --- | --- |
| `host.persist_before_publish` | `Host.publish` | 恒真 | `host/event-durable-before-fanout` |
| `host.replay` | `EventLog.Read(from)` | 恒真 | `host/replay-from-cursor` |
| `host.rebind` | `Resumable` + supervisor（**待加**）| 实现该接口 | `host/rebind-after-crash` |
| `host.approval_idempotent` | `Broker` | 恒真 | `host/early-decision-applied-once` |
| `host.resource_digest` | `SessionRecord` | 恒真 | `host/session-records-digest` |

### H. 组合（后续）

| 能力 | 钩子 | 声明 | 测试 |
| --- | --- | --- | --- |
| `delegate.acp_client` | ACP client（**待设计**）| 实现该接口 | `delegate/outbound-session` |
| `delegate.acp_server` | ACP ingress（**待设计**）| 实现该接口 | `delegate/inbound-request` |

## 4. 三条不变量测试（让 gap 自动出现）

这三条测试是整套机制的骨架，代价很小：

```go
// 1. 声明必须能从实现推导出来：谁写了常量却没实现接口，这里红。
func TestDeclarationsMatchImplementations(t *testing.T)
//   capabilities.SessionFork == (impl implements Forkable)
//   capabilities.Compaction  == (impl implements CompactionControl)
//   ...对每个可选接口

// 2. 每个能力都必须有一条验收测试：写了 Capability 却没写测试，这里红。
func TestEveryCapabilityHasTest(t *testing.T)

// 3. fake driver 必须实现全部契约：契约新增能力而 fake 没跟上，这里红。
func TestFakeDriverImplementsContract(t *testing.T)
```

由此得到的产物是一张矩阵：

```
capability                pi    codex  claude  test
session.resume            pass  pass   skip    ok
session.fork              FALSE-CLAIM         ok
steer.queued              pass  skip   skip    ok
approval.bind             missing      pass    ok
inject.tools              FALSE-CLAIM*3        ok
```

**矩阵里每一格非 pass 就是一个待办**，`FALSE-CLAIM` 优先级最高（它在骗人），`missing` 次之（契约有、实现无），`skip` 最低（引擎确实不支持，只需在报告里声明）。

## 5. 工作流（怎么用这套东西）

新增或修复一个能力时，顺序固定：

1. **定义**：在 `conformance/harness/caps.go` 里加一条 `Capability`（名字、钩子、声明规则、测试名）。
2. **写测试**：先让它红——用 fake driver 跑，证明契约能表达。
3. **补契约**：如果 fake 都表达不了，说明缺钩子，先改 `harness/harness.go`（而不是往某个 driver 里塞特例）。
4. **实现 driver**：让 L2 transcript 测试变绿。
5. **收敛声明**：`Declare` 自动推导，不需要手改常量。
6. **L3 真机**：发布前跑一次，确认矩阵与实测一致。

注意第 2 步：**测试先红**。这是"用 gap 反推"的具体含义——不是先写实现再补测试。

## 6. 与现有代码的落点

```
conformance/
└── harness/
    ├── caps.go          # 能力定义（数据）
    ├── suite.go         # runner：对每个 (driver, capability) 产出 pass/skip/missing/false-claim
    ├── transport_test.go
    ├── session_test.go
    ├── run_test.go
    ├── intervention_test.go
    ├── approval_test.go
    ├── inject_test.go
    └── matrix_test.go   # 三条不变量 + 矩阵输出
```

驱动的入口统一成一个工厂，沿用 storage/channel 的既有模式：

```go
type Factory func(t *testing.T) (harness.Provider, DriverHarness)
// DriverHarness 提供录制回放（transcript）、桩二进制、真机开关
```

## 7. 不建议现在做的

- **不要为"可能的引擎"预留接口**：ACP/PTY 等有真实需求再进契约，否则又是一批假声明。
- **不要把所有能力都做成必需**：Fork、Rollback、Compaction 是真·可选，缺了不影响主体，用 `skip` 表达。
- **不要把 L3 真机测纳入 CI**：它要凭据、要网络、要特定版本，适合发布前手动跑。

## 8. 下一步（三选一，建议 1）

1. 先落 `conformance/harness` 骨架 + 三条不变量测试（**零引擎改动**，立刻能产出真实矩阵）。
2. 先补契约缺口（审批进契约、`WaitIdle`、错误分类），再补测试。
3. 先修六条假声明（降声明或补实现），把矩阵里的 `FALSE-CLAIM` 清零。

建议 1：它不动任何引擎代码，却能立刻把我们现在的位置如实画出来；而且后面两个选项的验收都由它提供。
