# ADR-0011：每轮上下文装配 —— 静态投影之外的动态一半

- 日期：2026-12-12
- 状态：accepted
- 关联：[愿景](../vision/vision-first.md)、[架构 v2](../../archirecture/2026-12-12-v2.md) §6/§10、[ADR-0010](./0010-resource-projection.md)、[memory 调研](../research/2026-12-12-agent-memory.md)

## 背景

ADR-0010 建立了资源投影：canonical 资源 → 不可变快照 → per-harness 放置。它回答的是**会话开始时这个 agent 长什么样**，并且回答得很好——同一份定义可以带损地落到 Pi / Codex / Claude。

但它只覆盖了一半。真实会话里，第 30 轮需要的不是开场时那份 `AGENTS.md`，而是：

- 三天前那次决定（记忆检索）；
- 上一轮工具输出里的 20 行（历史裁剪）；
- 当前可用的 skill 列表（渐进披露）；
- 环境此刻的状态（文件树、浏览器标签）。

没有这半层，agent 的能力曲线是单调下降的：上下文越积越多，真正相关的信息越来越少，框架把一个强引擎用成了弱引擎。这不是实现问题，是设计缺失——架构 v2 里没有任何组件负责"这一轮给模型看什么"。

同时 `memory` 包（5529 行）已经有完整的检索、修订、隔离与时间点检索能力，但**没有任何一处被 host 或 CLI 引入**：它的生命周期（injection / capture / dreaming）全部停在库层。能力面造好了，没有接入，对智能的贡献是 0。

## 决策

### 1. 新增 `assembly` 包：只装配，不编排

```go
type Fragment struct {
    Source   string // "memory" / "skill/review" / "environment/filesystem"
    Priority int    // 预算紧张时高者存活
    Text     string
}

type Provider interface {
    Name() string
    Contribute(ctx context.Context, turn Turn) ([]Fragment, error)
}

type Turn struct {
    SessionID, Agent, RunID, Prompt string
    History []protocol.Event
    Now     time.Time
}
```

`Assembler` 做三件事：收集、确定性排序（priority desc → source asc → 注册顺序）、按字节预算装入。

边界写死在这里：**它不决定 agent 先做什么**。Provider 只能回答"此刻可观察到什么"，不能返回下一步指令、不能重排工具调用、不能删除引擎的规划。这是愿景第 1/2/5 条标准在代码里的落点——扩展接触面，不约束路径。

### 2. 预算用字节，不用 token

lipstick 不做模型网关（ADR-0004），因此也不持有 tokenizer。字节是与模型无关的稳定代理；精确 token 预算属于模型侧。默认 32 KiB 总量、8 KiB 单片段。

### 3. Provider 失败必须降级，不能失败这一轮

Provider 的错误进 `Result.Errors` 与 `context` 事件，turn 继续。记忆索引坏掉时 agent 应该"少知道一点"，不是"不能回答"。这条是硬约束：智能层任何单点都不能成为可用性单点。

### 4. 截断与丢弃是一等公民

`Result` 带 `Truncated / Dropped / Bytes`，并作为 **durable** `context` 事件写入事件日志（只记来源与计量，不记正文）。理由：`agent 为什么不知道` 必须和 `agent 说了什么` 一样可审计。截断策略也只截断最高优先级的首个片段——半句低优先级历史比没有历史更糟，而且掩盖了损失。

### 5. 上下文通过 harness 原生 prompt 通道进入，不进 side channel

`protocol.Input.Context` + `harness.PromptText`：`<world-state>` 在前，用户消息在后。

- Pi：无 RPC 设置 system prompt 的能力（`CustomSystemPrompt: false`），AGENTS.md 是静态的，动态上下文只能进 prompt。
- Codex：`developerInstructions` 只在 thread 建立时生效，同样进 turn 输入。
- Claude：`--append-system-prompt` 是进程级（definition 级），每轮材料作为 content block 前置。

这样"同一份上下文"在三个引擎上语义一致，而不是三个 driver 三套注入。

### 6. memory 接成闭环，不是孤岛

- `memory.Provider`：每轮用用户输入检索（BM25 + recency，隔离目录默认不检索，incognito 双向关闭）。
- `memory.Recorder`：turn 完成后把用户与 agent 的话分别写入 daily log（provenance/trust 分开）。
- CLI：`run` 前 `Capture → Materialize`，`run` 后 `Capture`。工作区是持久的，上一轮的写入是最新真相，所以先采纳再覆盖。

Recorder 通过 host 的结构化接口 `TurnRecorder` 接入，memory 不 import host，host 不 import memory。

### 7. 顺带修掉的真实缺陷

`internal/runwatch.forward` 在进程退出与事件投递同时就绪时，会丢弃正在转发的那条事件（真实 flake：turn 完成但 answer 消失）。改为尽力投递后再报 `ErrStreamEnded`。

## 非目标

- 不做 planner / reflector / prompt 编排 / 步骤模板。
- 不做 token 级预算与计费（模型侧），也不做自动压缩（引擎已有 compaction，框架只提供 `ContextProvider` 扩展点）。
- 不引入向量栈：检索仍是词法 + 时间衰减，向量索引留在可选后端。

## 后果

- 智能的提效点从"换更强的模型"变成三个可度量、可测试的量：检索命中率、上下文预算利用率、跨会话连续性。
- 新增 `context` 事件与 `protocol.Input.Context`，事件模型多一个 durable 类型；旧日志仍可读（未知 payload 透传）。
- 每个 provider 都必须自带确定性测试；否则同一输入两次装配出不同上下文，"为什么这样回答"就不可复现。
- 待接线（本轮未做，列为下一步）：environment 工具经 MCP ingress 进入 run；sandbox 策略进入 run；`components/tui` 接入 CLI；能力声明改为启动探测。
