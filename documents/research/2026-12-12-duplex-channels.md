# 2026 双工 Channel 设计调研：出站消息、IM 接入与聊天内审批

调研日期：2026-12-12
状态：初版
关联：架构文档缺口 #1（Channel 必须是双工的）；形态调研特征 #7（双工 Channel 且 IM 优先）。

## 1. 调研问题

lipstick 的 Channels 维度目前只有"人 → Agent"的单工设计。常驻托管 Agent 形态要求 Agent 主动找人（完成通知、摘要、审批请求）。本调研回答：

1. 多 IM 接入的参考架构长什么样（适配、路由、身份绑定）？
2. 出站（proactive）消息在各 IM 上的真实能力和限制是什么？
3. 聊天内审批（inline approval）的成熟交互模式是什么？

## 2. 参考架构：OpenClaw Gateway

OpenClaw 是"一个 Gateway 进程接入所有 IM"模式的最成熟实现，其架构文档值得直接借鉴：

- **单一常驻 Gateway 进程**拥有所有消息面：WhatsApp（Baileys 库）、Telegram（grammY）、Slack、Discord、Signal、iMessage、WebChat。来源：[OpenClaw 架构文档](https://docs.openclaw.ai/concepts/architecture)。
- **Channel Layer 原则**：每个平台一个薄适配器——"platform format in, unified format out"；agent 逻辑里没有任何 `if Telegram do X`。加平台 = 加一个 adapter，agent 代码不变。
- **确定性 session key 路由**：DM 落到该用户的 `main` session；群聊/频道/线程各自独立 key（如 `agent::slack:channel:C123456`）；slash command 独立前缀。key 由（agent, channel, surface, id）确定性推导，保证重连/重启后路由稳定。来源：[Learn OpenClaw](https://resources.learnopenclaw.ai/multi-channel-bots-with-openclaw-telegram-discord-slack/)、[Slack 文档](https://docs.clawd.bot/channels/slack)。
- **跨平台身份绑定**：WhatsApp 手机号、Telegram user id、Discord user id 是不同标识符，配置 identity binding 把多个平台的"你"映射为同一 principal——"one you across all channels"。
- **按 channel 路由模型**：`routing.model` 按 channel 配置——手机 IM 用快模型，桌面 channel 用强模型。
- 类似实现还有 Hermes Agent 的 messaging gateway（20+ 平台，含飞书/Lark、钉钉、微信、QQ）。来源：[Hermes messaging 文档镜像](https://www.hermesbible.com/docs/user-guide/messaging/teams)。

## 3. 出站消息的真实能力梯度

关键事实：**出站能力是 per-channel 的，且有退化语义**。Rasa 的 A2A 集成里有一个精确表述：task update 先落存储，"用户是否收到主动通知取决于 channel 是否支持"——不支持的 channel 退化为"下次用户交互时送达"。来源：[Rasa External Sub Agent](https://rasa.com/docs/reference/config/agents/external-sub-agents/)。

| Channel | 主动推送 | 交互组件 | 接入方式 | 备注 |
| --- | --- | --- | --- | --- |
| Telegram | ✅ 无限（bot 可主动发） | inline keyboard + callback_query | long polling / webhook | Bot API 免费无审查，个人 agent 首选；callback 必须应答否则按钮转圈 | 
| Slack | ✅ | Block Kit 按钮，决策后原地更新消息 | Socket Mode（outbound WSS，**无需公网地址**）/ HTTP webhook | Socket Mode 对 local-first 友好；channel allowlist 要用 `C123` ID 不是名字 |
| 飞书/Lark | ✅ | 交互卡片回调组件（3 秒内必须响应 toast） | **长连接（WebSocket）事件订阅**，无需公网回调地址 / webhook | Go SDK：[chyroc/lark](https://github.com/chyroc/lark)（全 API + 事件）；卡片回调可归一化为合成消息事件 |
| Discord | ✅ | Interactions 组件 | Gateway WebSocket | 需 Server Members/Message Content intents |
| WhatsApp | ⚠️ 受限（24 小时会话窗，窗外要模板消息） | 按钮模板 | Baileys（非官方）/ Business API | 个人号接入有封号风险 |
| iMessage/SMS | ⚠️ | 无 | 本机桥接 | 能力最弱，仅文本往返 |

对本地优先（local-first）架构的重要推论：**Daemon 应优先选"主动出站连接"的接入方式**（Telegram polling、Slack Socket Mode、飞书长连接），不需要公网回调地址、不需要内网穿透；webhook/callback 模式留给有公网部署的场景。HITL 协议技能的三种传输模式（polling 基线 / SSE / callback）是同一逻辑的更一般表述。来源：[HITL Protocol](https://clawhub.ai/skills/hitl-protocol)。

## 4. 聊天内审批（inline approval）的成熟模式

多个生产系统收敛于同一交互：审批请求作为一条富消息发到 IM，内嵌 Approve/Deny 按钮，决策后消息原地更新为结果。

- **Slack**：Block Kit 交互消息，决策后 in-place 更新。[SidClaw GovernanceMCPServer](https://mcpservers.org/servers/sidclawhq/platform) 的矩阵：Slack Block Kit / Teams Adaptive Card / Telegram inline keyboard，统一"按钮消失 + 追加决策结果"。
- **Telegram**：inline keyboard 回调带 HMAC 签名 webhook 验证（secret 共享）；按钮点击后要 `answerCallbackQuery`（否则 spinner 空转）。[Grith 文档](https://docs.grith.ai/docs/guides/notifications-telegram)。
- **飞书**：卡片回调组件，服务端 3 秒内响应；卡片可动态重绘（更新为"已批准"状态）。
- **通用坑**（来自 n8n HITL 实践）：审批无超时会导致 workflow 挂几天——必须配 auto-decision 策略；回调未应答导致假死；agent 在审批未回时就执行了工具。来源：[n8n HITL 指南](https://www.triggerworkflow.com/2026/08/n8n-human-in-the-loop-approval-guide.html)。
- **配对（pairing）模式**：未知用户首次接触时，向 owner 的 DM 发一条带 Approve/Deny 按钮的配对请求，owner 点后该用户获得权限（per-command allowlist 再叠加）。来源：[PraisonAI Bot Security](https://docs.praison.ai/docs/best-practices/bot-security)。

## 5. 对 lipstick Channel 契约的设计含义

1. **Channel 接口定义三件套**：`InboundMessage`（归一化入站：principal、surface、session key 推导所需字段、内容块、交互回调 payload）；`Send`（出站，带 per-channel 能力声明：`proactive_push` / `interactive_components` / `store_and_forward`）；`AckInteraction`（响应按钮回调，含 3 秒超时之类的平台约束抽象）。
2. **路由表即地址簿**：session key 确定性推导（agent::channel:surface:id）+ identity binding 把跨平台身份映射到 principal——入站路由和出站寻址共用同一张表。这直接落在已设计的 Session Router 上。
3. **出站能力梯度要写进契约**：channel 声明支持 proactive 还是仅 store-and-forward；Agent 发通知时 Host 按能力降级，不抛错。
4. **审批事件天然出站到 Channel**：canonical `approval_request` 事件 → Channel 渲染为平台原生交互组件 → 回调归一化为 `ApprovalDecision`。**审批超时与 auto-decline 策略是契约的一部分**（n8n 教训），不是产品层补丁。
5. **接入方式偏好**：Channel 适配器抽象传输模式（polling / long-connection / webhook），Daemon 默认前两者；callback 模式作为部署配置而非代码分支。
6. **第一版 channel 选型建议**：Terminal（本地）+ Telegram（海外/个人，最简）+ 飞书（国内团队，长连接 + Go SDK 成熟）。WhatsApp/iMessage 明确后置。Slack 第二梯队。OpenClaw 的 [larksuite/openclaw-lark](https://github.com/larksuite/openclaw-lark) 插件可作飞书适配器的行为参照。
7. **按 channel 选模型**（OpenClaw `routing.model`）是产品层需求，提示 `SessionSpec` 应允许 channel 覆盖 harness/model——绑定计划在 Session 建立时生成，天然支持。

## 6. 来源

- [OpenClaw Gateway architecture](https://docs.openclaw.ai/concepts/architecture)
- [Learn OpenClaw: Multi-Channel Bots（session routing 与 identity binding）](https://resources.learnopenclaw.ai/multi-channel-bots-with-openclaw-telegram-discord-slack/)
- [OpenClaw Slack channel 文档（session key 规则）](https://docs.clawd.bot/channels/slack)
- [OpenClaw Consult: Channel Layer](https://openclawconsult.com/lab/openclaw-channel-layer)
- [Hermes messaging gateway 文档（20+ 平台含飞书）](https://www.hermesbible.com/docs/user-guide/messaging/teams)
- [Rasa External Sub Agent（出站能力 per-channel）](https://rasa.com/docs/reference/config/agents/external-sub-agents/)
- [HITL Protocol（polling/SSE/callback 三模式）](https://clawhub.ai/skills/hitl-protocol)
- [SidClaw GovernanceMCPServer（Slack/Teams/Telegram 审批矩阵）](https://mcpservers.org/servers/sidclawhq/platform)
- [Grith: Telegram 交互式审批](https://docs.grith.ai/docs/guides/notifications-telegram)
- [飞书开放平台：长连接接收事件](https://open.feishu.cn/document/event-subscription-guide/callback-subscription/step-1-choose-a-subscription-mode/configure-callback-request-address)
- [飞书卡片回调结构（3 秒响应）](https://open.xfchat.iflytek.com/document/uAjLw4CM/ukzMukzMukzM/feishu-cards/card-callback-communication)
- [chyroc/lark（飞书 Go SDK）](https://github.com/chyroc/lark)
- [larksuite/openclaw-lark](https://github.com/larksuite/openclaw-lark)
- [PraisonAI: Bot Security（pairing 模式）](https://docs.praison.ai/docs/best-practices/bot-security)
- [n8n Human-in-the-Loop 审批指南（超时与回调坑）](https://www.triggerworkflow.com/2026/08/n8n-human-in-the-loop-approval-guide.html)
- [CodePulse: 为什么选 Telegram 做 agent 通知](https://codepulse.at/blog/from-terminal-to-telegram)
