# ADR-0014：能力声明只写"已接线"，版本只报"在跑的"

- 日期：2026-12-12
- 状态：accepted
- 关联：[架构 v2](../../archirecture/2026-12-12-v2.md) §5、[ADR-0006](./0006-driver-everything.md)、[ADR-0010](./0010-resource-projection.md)、[ADR-0012](./0012-tool-plane.md)、[ADR-0013](./0013-sandbox-enforcement.md)

## 背景

ADR-0010 批判过"driver 声明了 `SkillInjection: true` 但没有任何注入代码"。审查发现同一问题仍在，只是换了位置：

| 引擎 | 声明的能力 | 实际 |
| --- | --- | --- |
| Pi | `SessionFork` | 没有 `Forkable` 实现 |
| Pi | `ModelSwitch` | 没有 `ModelSwitchable` 实现 |
| Pi | `Compaction` | 没有 `CompactionControl` 实现 |
| Pi | `Approval: observe` | 事件转换器不产出 approval 帧 |
| Pi/Codex | `CustomTools` | 没有任何 MCP 配置写入路径（工具面在 loss report 里是 lossy） |
| Codex | `SessionFork` | 没有 `Forkable` 实现 |
| Codex | `SandboxPolicyInjection` | `turn/start` 不带 `sandboxPolicy`（ADR-0013 明确未接） |
| Claude | `Approval: observe` | 不产出 approval 帧 |
| 三者 | `Info().Version` / system_init | 硬编码 `"rpc"` / `"app-server"` / 空，不是引擎版本 |

能力集不是文档，是 host 与用户据以做决定的承诺：声称 fork 就会有人去 fork，声称 approval 就会有人等审批。声明比能力更强，是**静默失效**。

## 决策

### 1. 一个能力 = 一个已接线的实现

声明必须由 driver 侧的实现或接线支撑：

- `SessionResume` → `Resumable`；
- `SessionFork` → `Forkable`；
- `Steering` → `Steerable`；
- `ModelSwitch` → `ModelSwitchable`；
- `Compaction` → `CompactionControl`；
- `Approval` → 真实会上报 `approval_request` 的转换路径；
- `CustomTools` → 真的写入了引擎可读的 MCP 配置（ADR-0012）；
- `SandboxPolicyInjection` → 真的把策略塞进了原生参数（ADR-0013 未接则为 false）。

宁少不多：少声明是可见的（loss report、host 走降级路径），多声明是不可见的。

### 2. 版本必须探测

`internal/probe.EngineVersion` 执行 `<binary> --version`（5s 超时，stdout/stderr 都读，取首个非空行）。三个 driver 在 `Start` 时探测，结果进入：

- `system_init` 的 `HarnessVersion`（每轮第一条事件）；
- `Info().Version` 保持 driver 协议名，`PinnedVersion`/`SupportedRange` 保持"driver 兼容范围"语义——两者不再混为一谈。

探测失败不阻塞启动，但报 `"unknown"`，不编造版本。

### 3. 引擎的握手优先于探测

Codex app-server 的 `initialize` 响应可能带 `serverInfo.version` / `version`，`absorbInitialize` 用它覆盖 `--version` 的结果：运行中的引擎是自身版本的权威。

### 4. system_init 的能力快照只有一个来源

新增 `CapabilitySet.Map()`，三个 driver 的 system_init 不再各写一份手搓 map。快照因此不会与 `Capabilities()` 漂移。

### 5. 顺带修掉 Claude 的 payload 形态

Claude 的 synthesized `system_init` 用值类型 payload，而存储回放解码成指针类型——同一事件在 live 与 replay 下类型不同，消费者会漏掉其中一种。改为指针，并加测试锁住。

## 非目标

- 不做完整能力协商：除了 Codex 的 `initialize`，没有协议提供"我支持 X"的机器可读声明。
- 不做版本矩阵门控：`SupportedRange` 仍是契约声明；按版本自动裁剪能力需要 transcript 覆盖后再说。
- 不为 Pi 发明 `get_commands` 能力探测：那证明的是扩展命令发现，不是 skill 文件可用性，用它当证据会变成另一种谎言。

## 后果

- 现有 host/工具面行为更保守但更可预测：Pi/Codex 的 `CustomTools=false`，与工具面"lossy"报告一致。
- `system_init` 现在能回答"这台机器上到底跑的哪个版本"，崩溃排查与 conformance 复用同一字段。
- 每个 driver 增加一份"声明 ↔ 实现"测试；未来加能力会先被迫写实现。
- 待办：Codex `sandboxPolicy` 注入（接上后 `SandboxPolicyInjection` 才能为 true）；Pi/Codex 的 MCP 配置适配器（接上后 `CustomTools` 才能为 true）。
