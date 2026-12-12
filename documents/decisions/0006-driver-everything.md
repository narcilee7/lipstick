# ADR-0006：一切可变外部依赖统一 driver 化（端口契约 + 能力声明 + conformance）

- 日期：2026-12-12
- 状态：accepted
- 关联：ADR-0001（storage 端口）、ADR-0003（compose not build）；[双工 channel 调研](../../research/2026-12-12-duplex-channels.md)、[gateway 调研](../../research/2026-12-12-gateway.md)、[sandbox 调研](../../research/2026-12-12-sandbox.md)

## 背景

Harness 侧我们收敛出了 driver 模式：进程边界 + 薄翻译 + 能力声明 + transcript 级测试。Channel 侧的讨论（botmux/matterbridge/mautrix 等桥接生态）收敛出同样的结论：直连 SDK 适配器、桥接适配器、通用入口是同一契约下的三种实现形态。Storage 侧（ADR-0001）早就是端口 + conformance。

三个家族殊途同归于同一形状。与其每个家族各写各的规则，不如明确总纲。

## 决策

**lipstick 的每一个外部依赖面都按 driver 模式组织：核心只依赖端口契约，实现叫 driver，每个 driver 家族有共享 conformance 套件。**

### Driver 的四个必备要素

1. **端口契约**：core 里的 Go interface（`harness.Provider`、`channel.Channel`、`storage.EventLog`...）。core 代码不得出现任何外部系统的专有类型。
2. **能力声明**：driver 报告"生效后"的能力（不是静态宣传），host 按能力降级或明确报错，不静默吞配置。
3. **薄翻译**：driver 内没有业务逻辑，只有协议/格式翻译。业务逻辑（路由、治理、组合）永远在上层。
4. **共享 conformance**：每个 driver 家族一份行为测试套件，所有实现（含 mem/fake）跑同一份；测试基于 transcript/stub，不依赖 live 外部系统。

### In-process 还是 out-of-process：决策矩阵

driver 的契约形态统一，但实现位置按四个问题决定：

| 问题 | in-process（库/适配器） | out-of-process（子进程/网络） |
| --- | --- | --- |
| 协议客户端有同语言官方 SDK？ | ✅ 倾向 | — |
| 需要执行/承载不可信代码或灰色协议？ | — | ✅ 必须（风险隔离） |
| 异构运行时（Node/Python 桥）？ | — | ✅ 必须 |
| 崩溃/升级需要与 host 隔离？（外部二进制本就会漂移） | — | ✅ 必须 |
| 进程模型与 host 不同？（一进程一 session 等） | — | ✅ 必须 |

### 各家族落点

| 家族 | 端口 | Tier 1（in-process） | Tier 2（out-of-process driver） |
| --- | --- | --- | --- |
| Harness | `harness.Provider` | —（harness 天然进程） | pi / codex / claude / acp / pty |
| Channel | `channel.Channel` | telegram / feishu / slack / discord（官方 Go SDK） | 桥接 kit：botmux / matterbridge / matrix(mautrix) / bluebubbles 薄壳；灰色协议（微信个人号、WA 非官方）**只走这里** |
| Environment | `environment.Environment` | filesystem | ssh / browser（chromedp 或外部 CDP endpoint） |
| Sandbox enforcement | sandbox 端口（v2 §9） | — | seatbelt/bwrap 包装器、container、云沙箱 API（E2B/Daytona 形状） |
| Storage | ADR-0001 四端口 | mem / sqlite | postgres 等（需求出现时） |
| Credential | `storage.CredentialStore` | keyring | 外部 vault（需求出现时） |

### Channel driver 化的具体推论

- **桥接 kit**（`channel/bridge`）：定义 bridge 进程协议（stdin/JSONL 或 localhost HTTP）——identity 透传（channel/user/surface 必传）、capabilities 声明、interaction 合成（文本回执解析为 Interaction）。第三方接任何 IM 只需写桥进程，过 conformance，不碰 lipstick 内部。
- **能力诚实是硬门槛**：桥大多无按钮 → `InteractiveComponents: false` → 审批降级为文本 + 回执合成；conformance 强制证明降级路径。

## 后果

正面：

- 一套心智模型覆盖全部集成面；review  checklist 只有四要素。
- 社区扩展点统一：无论接 harness 还是接 IM，都是"实现契约 + 过 conformance"。
- 风险边界清晰：灰色协议、异构运行时、易漂移的外部二进制永远隔离在进程外。

代价与约束：

- 家族端口的设计质量成为全局瓶颈——端口错了，整个家族跟着错（Harness Contract 已经历两轮调研修正）。新端口必须先有调研和至少两个异构实现验证。
- 桥接 kit 的协议是新的最小契约，同样需要 conformance 与版本纪律（ADR-0001/调研一的 pin 纪律适用）。

## 替代方案（被否）

- **只有 harness driver 化，channel 用 SDK 直连**：桥接生态（botmux 2.3k stars、matterbridge、mautrix）的复利被放弃，灰色协议的封号风险进了 core。
- **全部 out-of-process**：为官方 SDK 平台多付进程编排成本毫无收益——telegram 的 polling 循环没有隔离需求。
- **各家族独立设计集成规则**：三套相似但不同的规则，认知负担和社区门槛都翻倍。
