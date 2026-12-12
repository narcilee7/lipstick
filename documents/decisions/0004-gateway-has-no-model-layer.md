# ADR-0004：Gateway 不含模型层 —— 只记录模型偏好，不代理

- 日期：2026-12-12
- 状态：accepted
- 关联：[架构 v2](../../archirecture/2026-12-12-v2.md) §3.3、§5、§12；[双工 Channel 调研](../../research/2026-12-12-duplex-channels.md) §5.7；[Gateway 调研](../../research/2026-12-12-gateway.md)

## 背景

Gateway 是"唯一对外面"，因此很容易被要求承担模型层的工作：按 channel 选模型、失败切换、成本路由、统一端点。这些需求真实存在，但它们的实现位置不同：

- **统一模型端点 / 多provider 池 / 计费与限额**：属于模型网关（one-api、GoModel、OpenRouter、LiteLLM）。它们解决的是"一张 key 打通多家"，与 agent 运行时无关。
- **按对话选模型**：属于会话绑定决策，必须在 Session 建立时确定，因为 harness 的模型是进程内配置。
- **实际用了哪个模型**：只有 harness 知道，通过 `system_init` 事件与 `usage` 事件上报。

架构 §3.3 已把"不是模型网关"列为非目标，但没有回答"那么 per-channel 模型路由落到哪"。本文补上这条缝。

## 决策

**Gateway 不实现模型层：不代理模型请求、不持有模型目录、不做 fallback、不统计或拦截 token。**

模型只有两条路径穿过 lipstick：

1. **偏好（入方向，建会话时）**：`gateway.ModelResolver` 按 `(channel, surface)` 给出 `ModelPreference{Provider, Model}`，`Router` 在建 `SessionRecord` 时写入 `Provider`/`Model` 字段。空值表示"沿用 harness 默认"。绑定计划（Phase 02 binder）读这两个字段，翻译进 `SessionSpec` / harness 配置。
2. **事实（出方向，运行中）**：`system_init` 事件声明实际生效的模型，`usage` 事件上报 token 与成本。lipstick 只记录与转发，不据此做决策。

### 明确不做（违反即架构偏离）

| 需求 | 应放位置 |
| --- | --- |
| 多 provider 端点池、key 轮转 | 外部模型网关，写在 `model_endpoint` 配置里 |
| 失败自动切换模型 / 降级到便宜模型 | 产品层策略；如需，以新 Run 表达，而不是网关内部重试 |
| 成本预算与硬限额 | `usage` 事件的消费者（limit hook 已留） |
| 按模型做限流 | 同上，或外部网关 |
| 模型能力探测（context 长度等） | harness（它才是真正调用方） |

### 允许的接口

- `ModelResolver`：唯一的选择入口。策略可以是"按 channel 固定模型"，也可以是"按 agent definition 的默认 + channel 覆盖"；gateway 不解释策略，只存结果。
- `harness.ModelSwitchable.SetModel`：会话内切换（用户显式要求"换强模型"）。这是 harness 契约能力，不是网关路由。

## 后果

- `SessionRecord` 增加 `Provider`/`Model`，由 registry conformance 断言其往返（含空值保持空值）。
- 模型实际生效值以 `system_init` 事件为唯一真相：若 harness 忽略了偏好，事件会如实反映，lipstick 不会假装切成功。
- 想在 lipstick 内做模型路由的人应先读本文：那不是网关的工作，是外部网关或产品策略的工作。
