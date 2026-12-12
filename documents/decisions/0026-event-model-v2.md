# ADR-0026：事件模型 v2 —— 回合身份、步骤与因果对象

- 日期：2026-12-12
- 状态：accepted
- 关联：[架构 v2](../../archirecture/2026-12-12-v2.md) §6、[ADR-0011](./0011-turn-context-assembly.md)、[ADR-0015](./0015-cli-layering.md)

## 背景

事件信封只有 `SessionID / RunID / Seq / Type / Payload`。这够重放"发生了什么"，但不够回答：

- **哪几件事属于同一次用户输入？** 队列里的第二条输入、steering 之后的 run，和第一条共享 session，却没有共同身份。
- **这次回答用了哪些工具、为什么请求审批？** 没有因果链接，审计只能按时间猜。
- **这一轮上下文装了多少、预算多少？** `context` 事件只有字节数，没有预算与引擎报告的 prompt 大小；装配层的决策不可解释。

这三件事都是"智能"的测量基础；没有它们，上下文装配、压缩、审批分析都只能靠日志文本猜。

## 决策

### 1. `turn_id`：在 Submit 时分配

- `host.Session.Submit` 生成 turn id，**排队中的输入也持有自己的 id**；`launch` 时带上。
- 一个 turn 内产生的所有事件（包括 context、agent_message、approval、tool 事件、错误）共享该 id。
- 与 `run_id` 并存：run 是 driver 的一次执行，turn 是一次用户意图；steering/重试可能让一个 turn 有多个 run，反之不会。

### 2. `step`：durable 事件计数，ephemeral 搭载

- 每个 turn 内单调递增，**只对 durable 事件递增**（1-based）。
- ephemeral（text_delta / thought_delta / progress）携带当前 step，不推进计数：否则每个 token 都会变成一个步骤，计数器失去意义。
- 消费端可以按 `(turn_id, step)` 排序/分组，而不依赖到达顺序。

### 3. `caused_by`：领域对象 id，而不是事件图边

- 值是引擎/宿主自己的对象 id：`itemId`、`approval_id`、`tool_call_id`。
- 驱动填充它知道的关系：Codex 的审批请求 → 触发它的 item id。
- 宿主补一条通用关系：`approval_resolved.caused_by = approval_id`，让"请求/裁决"在审计投影里可配对。
- **不**引入事件 id 与 DAG：引擎命名自己的对象，那些名字才是能追溯回去的锚点。

### 4. 上下文账本：预算 + 引擎报告的 prompt 大小

- `assembly.Result.Budget` 记录本次装配的字节上限；`assembly.Turn.InputTokens` 带上宿主记住的上一次 usage。
- `context` durable 事件新增 `budget_bytes` 与 `input_tokens`（观测，不是预算）。
- 仍然不 tokenize（ADR-0004）：字节是预算，token 是观测，两者都写进事件，但不假装能互相换算。

### 5. 存储持久化与向后兼容

- migration `0003` 给 `events` 增加 `turn_id / step / caused_by`；读写路径与共享 conformance 覆盖 round-trip。
- 旧日志 `step = 0`：表示"该字段写入前的事件"，消费端按未知处理，不伪造步骤。
- JSON 字段 `omitempty`，旧客户端读新日志不受影响。

## 非目标

- 不做因果图/向量时钟/事件 id。
- 不做 token 级预算或压缩触发（只提供 `input_tokens` 观测；压缩策略属于后续，且依赖引擎能力）。
- 不改 driver 的事件分类；只补元数据。

## 后果

- 按 turn 聚合成为可能：一个用户输入 → N 个 durable 事件 + 一条 agent_message，可在 UI/审计/成本分析里作为一个单元。
- 审批可以追到触发它的工具调用；`approval_resolved` 与 `approval_request` 成对。
- `context` 事件从"装了多少"升级为"预算多少、引擎报告多大、丢了什么"——装配决策第一次可复算。
- 未来的 compaction/预算策略有了测量基础，而不需要再改事件模型。
