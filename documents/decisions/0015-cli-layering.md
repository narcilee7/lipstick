# ADR-0015：CLI 分层 —— 命令、组合、呈现、状态各归其位

- 日期：2026-12-12
- 状态：accepted（分层模型仍有效；"pipeline 留在 apps/cli/internal" 的归属被 [ADR-0025](./0025-composition-core.md) 取代）
- 关联：[ADR-0002](./0002-apps-layout.md)、[ADR-0011](./0011-turn-context-assembly.md)、[ADR-0012](./0012-tool-plane.md)、[ADR-0013](./0013-sandbox-enforcement.md)

## 背景

`apps/cli` 曾经是一个 `package main` 里的 1378 行，`run()` 一个函数就串起：

- flag/cobra 解析；
- definition 加载、资源投影、workspace 解析；
- sandbox 执行层选择与进程包装；
- 工具面（环境 → 目录 → MCP ingress）；
- memory 打开/物化/捕获；
- SQLite 与 host 配置；
- 终端事件泵、审批提示、dry-run 描述；
- 状态目录与数据库路径规则（还在 `sessions` 命令里重复了一遍）。

后果是具体的：

1. **无法复用**：未来的 `serve` 需要同一套组合，但组合长在命令里。
2. **无法分层测试**：想验证"启动失败不泄漏 socket"，必须先构造 cobra 命令和一个终端。
3. **加能力必须改命令**：每接一个能力面（ADR-0011/0012/0013）都在同一个函数里加一段，"能力堆在一起"。
4. **职责泄漏**：组合层直接写 stderr；呈现层决定 sandbox 是否可用。

## 决策

### 1. 四层，依赖单向

```
main.go / cmd_*.go        参数解析、命令注册、把结果交给呈现层
        │
        ▼
internal/pipeline         组合与生命周期（可被 serve 复用）
        │
        ▼
root packages             agent / resource / sandbox / environment /
                          gateway/mcp / memory / host / storage
        ▲
        │
internal/state            状态目录、DB 路径、名称消毒（被命令与 pipeline 共用）
```

`render.go` 只与 `pipeline.Session` 和 `protocol` 交互，是终端专属呈现。

硬规则：

- command 可以 import pipeline；pipeline **不能** import command、cobra 或终端；
- pipeline **不写 stdout/stderr**，需要告知用户的信息作为返回值（`Report`、`SandboxNotice`、`Resumed`）；
- 失败路径的资源按获取顺序登记、逆序释放；`Close` 幂等。

### 2. pipeline 的 API 围绕"准备 / 开始 / 关闭"

```go
prep, err := pipeline.Prepare(opts)   // 纯：读定义与资源，算投影
proj := prep.Projection()             // 给 doctor/dry-run 看
sess, err := pipeline.Start(ctx, prep, opts) // 有副作用：沙箱、工具面、记忆、DB、host
defer sess.Close(ctx)                 // 捕获记忆 + 逆序释放
sess.Events                           // 事件流由呈现层消费
sess.Resolve(...)                     // 审批答案回传
```

`Prepare` 与 `Start` 分离，是为了让 loss report 在"进程可能起不来"之前就能打印——原来这一点是命令层在组合函数中间顺手做的。

### 3. 状态路径只有一个来源

`internal/state.Dir/Sanitize/DBPath/Open` 取代了三处重复：`run`、`sessions`、以及测试里手拼的 `lipstick.db`。

## 非目标

- **不**把 pipeline 提升为根目录框架包：它现在仍是 `apps/cli/internal`，因为只有 CLI 一个消费者。等 `serve` 真正复用它时再提升，届时 API 已被两个表面验证过。
- **不**引入 DI 容器或配置结构继承：pipeline 的 `Options` 就是显式参数。
- **不**拆分 `sessions` 的读模型：它只有 100 行且只读，留在命令层。

## 后果

- `run` 从 561 行降到命令 138 行 + 呈现 114 行；组合层拆成 5 个文件（pipeline/session/sandbox/tools/providers），每个文件都能用一句话说明自己负责什么。
- 新增测试分层：pipeline 测生命周期与副作用（投影、恢复、NoPersist、Close 幂等、记忆捕获），CLI 测呈现（回答、dry-run、审批策略）。
- `serve` 的路径已经清晰：复用 `pipeline.Prepare/Start`，换一个 surface。
- 代价是多了一个包边界；但这条边界正是"能力堆在一起"的反面——加能力现在是加到一个有名字的步骤里，而不是加进同一个函数。
