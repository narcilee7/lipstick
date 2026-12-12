# ADR-0029：Harness 共享 conformance

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0006](./0006-driver-everything.md)、[ADR-0014](./0014-capability-honesty.md)、[ADR-0026](./0026-event-model-v2.md)

## 背景

storage / channel / environment / sandbox 都跑同一套共享 conformance；**harness 没有**。四个 driver 各自用 stub 测试自己的线协议，能力声明靠各自的局部测试维持诚实。这留下两个洞：

1. 能力与实现的对应关系没有单一检查点，新增能力容易再次变成"声明即完成"；
2. run 的事件流形状（首条 system_init、末条 turn_completed、之后无事件）只有零散断言。

完整的逐引擎 transcript 回放需要 pin 版本与录制语料，尚未具备；但引擎无关的契约可以先收口。

## 决策

新增 `harness/conformance` 包：

```go
func VerifyClaims(t, caps, runtime, session)   // 声明必须有实现
func CheckRunStream(t, events)                  // run 事件流的形状
func RunProviderSuite(t, provider)              // Start → NewSession → Run → Wait → Cancel
```

- **VerifyClaims** 是把 ADR-0014 的规则变成可执行检查：resume→Resumable、fork→Forkable、steer→Steerable、model switch→ModelSwitchable、compaction→CompactionControl、sandbox 注入→SandboxConfigurable。四个 driver 的测试都调用它。
- **CheckRunStream** 固定 run 流的形状：首条 `system_init`、末条 `turn_completed`、之后没有事件、driver 不得分配 `Seq`（那是宿主/存储的职责）。
- **RunProviderSuite** 是可被任意 provider 复用的生命周期套件；`fake` 在 CI 中常驻运行，真实引擎由各自的 transcript 测试覆盖。

逐引擎 transcript 回放仍然是 driver 包内的测试（pi/codex/claude 已各有一套），等版本矩阵建立后再提升为按版本参数化的套件。

### 修正：ToolActivity（2026-12-12）

一周内三个驱动栽在同一类 bug 上，而套件全绿：Pi 只映射了 3/11 种事件；Codex 读了一个不存在的字段（`item.itemType`）；Claude 把工具结果记成没名字、JSON 带引号、失败标成完成。**"开于 system_init、终于 turn_completed" 的流都满足上一条，所以那是假绿。**

`ToolActivity(t, events)` 补上这一层：

- 每个 `tool_call` 必须有名字、必须有 `caused_by`（且等于 `tool_call_id`）；
- 有 started 就必须有配对的 completed/failed，失败必须带 `error` 且不带 `result`；
- completed 的 `result` 不得是 JSON 字符串字面量（"把输出又 marshal 了一遍"的指纹）；
- 至少一条 `usage` 且 token 之和不为零——这是 `budget:` 和一切花费报表的唯一输入。

`harness/conformance/coverage_test.go` 再检查一遍形状：`harness/` 下任何带测试的驱动目录都必须调用 `ToolActivity`。**"以后记得加"不是机制**，这是同一条 ADR 里第一次把"测试有没有被调用"也写成测试。

## 非目标

- 不在此包内解析任何一家的线协议。
- 不替代 transcript 回放；它只覆盖引擎无关的契约。
- 不做跨引擎行为等价性断言（"同一个 prompt 三种引擎答得一样"是模型问题，不是 driver 契约）。

## 后果

- 任何 driver 新增能力时，先过 `VerifyClaims`；再次出现"声明了却没实现"会在测试里失败。
- run 流形状成为所有 driver 的共同底线，而不是各家自己记得。
- 这套检查是下一个阶段（按引擎版本 pin + transcript 矩阵）的骨架。
