# ADR-0019：daemon 里的 dreaming —— 用同一 pipeline 做后台整合

- 日期：2026-12-12
- 状态：accepted
- 关联：[架构 v2](../../archirecture/2026-12-12-v2.md) §10、[ADR-0004](./0004-gateway-has-no-model-layer.md)、[ADR-0011](./0011-turn-context-assembly.md)、[ADR-0017](./0017-serve.md)

## 背景

`memory.Dream` 早就有：输入 curated + 近期 daily，输出新的 curated/facts，落盘前走 Authorizer。但没有调度，也没有 Dreamer 实现——记忆永远不会自我整合。

## 决策

1. `serve --dream-every <interval>` 启动一个 ticker；每次调用 `Store.Dream`。0 表示关闭（后台调用会消耗模型额度，默认不悄悄花钱）。
2. 默认 Dreamer 是 **同一 pipeline 的后台 run**：把 curated + daily 拼成 JSON-only 提示词，跑一次 agent，解析 `{"curated","summary","facts"}`。
   - lipstick 没有模型层（ADR-0004），所以"廉价模型"不能从 daemon 直接调 API；走 pipeline 是唯一不破边界的路径。
   - 后台 run 设 `NoPersist + NoRecord`：不写会话记录、不把整合提示词记进记忆。
3. **一个 memory.Store 实例**：`pipeline.Options.Memory` 注入，daemon 打开一次，session 与 dreaming 共用。两个 Store 操作同一组文件会丢并发读改写。
4. 失败只记录并跳过：dreaming 永远不在关键路径上。

## 非目标

- 不做 token 级成本控制；间隔就是唯一的闸门。
- 不做多阶段 consolidation（facts 去重/冲突）——`memory` 已有 supersedes 语义，dreamer 可以返回它。

## 后果

- 记忆开始自我收敛；`MEMORY.md` 不再只靠 agent 主动编辑。
- 测试用 stub Dreamer 验证调度与落盘；真实 dreamer 需要可用 harness/模型（与 `run` 相同的前提）。
