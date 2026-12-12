# 2026 常驻托管 Agent（managed agent）形态研究

调研日期：2026-12-12
状态：初版，随市场变化需更新

## 1. 背景

lipstick 的架构文档此前只有向内看的设计，缺少向外看的形态研究。2026 年下半年，"常驻托管 Agent"成为一个成形的产品类别，由 xAI、OpenAI、Meta、Google、Manus、Replit、Anthropic 几乎同时推出。本调研回答两个问题：

1. 这个类别的赢家形态在结构上收敛于什么？
2. 它对 lipstick 的架构决策验证了什么、暴露了什么缺口？

## 2. 格局总览

| 产品 | 出品方 | 发布 | 核心形态 | 入口价 |
| --- | --- | --- | --- | --- |
| Grok Bot | xAI | 2026-08-11 Beta | 一组具名常驻 Bot，每个有自己的云电脑（沙箱 VM + 浏览器 + 文件），Bot 之间可发消息、交接任务；底层跑在 Cursor runtime 上 | 捆绑 X Subscription，$30 起 |
| OpenAI Dots | OpenAI | 2026-09-29 DevDay | 住在 ChatGPT 里的常驻个人 Agent，每个 Dot 一台专属云电脑、独立身份，Custom Rules + 敏感操作前审批 | $100/月起（Pro） |
| Meta Muse | Meta | 2026-09-08 | 常驻个人管家，Muse Secure VM + 浏览器，覆盖个人日常事务 | 消费级定价 |
| Gemini Spark | Google | 2026-05-19 | Gemini app 内 24/7 个人 Agent，云电脑，深绑 Google 生态 | ~$20/月档 |
| Cue（Manus 2.0） | Manus | 2026-09-28 | 多个带独立身份的个人生活 Agent，共享 Manus 基础设施 | — |
| Replit Missions | Replit | 2026-11 | 给 Agent 群一个目标 + 预算 + 边界，并行干活，之后持续维护并推每日摘要 | — |
| Claude Duet | Anthropic | DevDay 后研究预览 | 常驻助手，自有云电脑，跨工具持续工作 | — |

开源侧两个结构性参照：

- **OpenClaw**（2026 年初病毒式传播）：自托管，一个 Gateway 里跑多个自有模型的 Agent，接 WhatsApp/iMessage/Telegram/Slack 等 20+ IM；Markdown memory、社区 skills。MIT 协议。
- **Hermes Agent**（Nous Research，2026-02）：Bot Mode 下同构的一排具名 Bot，每个有自己的模型、memory，会自己写可复用的 skill。

## 3. 赢家形态收敛出的八个结构特征

1. **具名的常驻 Agent 实例**：不是打开才存在的会话，而是"长期在职的同事/管家"，有身份、有个性化记忆。
2. **每 Agent 一台专属云电脑**：沙箱 VM + 浏览器 + 持久文件系统，Agent 像人一样登录现有工具操作。
3. **后台长任务**：关掉 App 任务继续跑，完成或卡审时主动找用户。
4. **Agent 间通信与任务交接**：Grok Bot 直接把这当卖点（"team of coworkers"）。
5. **审批 + 自定义规则**：敏感操作前询问；用户可写 allow/block 规则（Grok Bot 有独立 review agent 对着规则表核查动作）。
6. **连接器/凭证**："signs into your tools"，OAuth 登录邮箱、日历、CRM。
7. **双工 Channel 且 IM 优先**：ChatGPT app、Slack、Teams、WhatsApp、短信；不只是人找 Agent，Agent 主动推摘要、提问、汇报。
8. **订阅捆绑计价**：都长在已有订阅上，按席位/按档收费，无人按 token 向终端用户计价。

## 4. 对 lipstick 的映射

### 4.1 验证的已有设计

| 竞品特征 | lipstick 对应设计 |
| --- | --- |
| 常驻具名实例 | AgentInstance + 持久 Session 身份（Session 与 BoundSession 分离） |
| 后台长任务 | Run 与进程解耦、Supervisor 崩溃重绑定 |
| 云电脑 | Environment 物化为能力源 + Placement hint |
| 审批规则 | PolicyEngine 决策点 + Driver 双向翻译 |
| IM 入口 | Channels 维度 |

### 4.2 暴露的缺口（按重要性）

> 本节写于当天早些时候，双工、委派、浏览器、记忆、静态密钥落地之后已过时。缺口以 [竞品缺口对照](./2026-12-12-competitive-gaps.md) 为准。下面六条保留作当时的判断记录。

1. **Channel 是单工设计**：目前只有"人 → Agent"。这波形态的核心是 Agent → 人（完成通知、日报摘要、审批请求推送）。Channel 必须是双工接口，出站 `Send(sessionID, message)` 与入站对等；事件总线需要 `notification` / `approval_request` 的出站路由目标；出站寻址与入站寻址共用同一张路由表。
2. **Delegation 只有名字没有设计**：Bot 间消息（异步 inbox 语义）、任务交接（handoff with context）、受控子 Session 派生。这指向五个正交维度之外实际存在的第六个维度——Agent 间关系，至少要在 Instance 层预留。
3. **连接器凭证管理空白**：需要 credential store（token、OAuth refresh、按 Environment/Instance 作用域），由 Resolver 在解析 capability 时注入。优先级高于 Memory。
4. **Browser 是一等 Environment 能力**：所有产品的云电脑都带浏览器，ToolSource 里 browser-use 抽象要尽早定义；Environment 第三种形态基本确定为 browser。
5. **Memory 语义为空**：竞品中的记忆 = 长期个性化档案 + 事件沉淀。lipstick 至少在 Resource 层定义 memory 读写接口（谁写、何时写、如何进上下文），实现可后置。
6. **预算/额度**：Replit Missions 的 goal + budget + boundaries 说明预算控制正在成为产品语言。lipstick 不内置计费，但 Run 的 `usage` 事件已是规范核心，应加一个可插拔的 limit hook 留给产品层。

### 4.3 定位判断

关键事实：**Grok Bot 底层跑在 Cursor runtime 上**。这说明"产品层组合外部 harness"的路线已被大公司采用——只是它们各自锁死单一 runtime 和单一模型。目前所有热门 managed agent 都是垂直整合（自有 harness + 自有模型 + 自有云）；开源侧 OpenClaw/Hermes 是产品而非框架，自带 agent loop、不中立。

空位清晰：**托管 Agent 的产品形态已被市场验证，但"可自托管、可换 harness、可组合"的框架层没人做**。竞品不是 lipstick 的对手，是 lipstick 之上产品的参照系：OpenClaw 形态的个人 Agent、Grok Bot 形态的团队 Agent、Missions 形态的目标驱动 swarm，都可以是 lipstick 的 Production 层。

## 5. 来源

- [650 Group: Grok Bot, Always-On Agent Compute](https://650group.com/blog/grok-bot-always-on-agent-compute/)
- [SentiSense: Grok Bot Review (August 2026)](https://sentisense.ai/blog/grok-bot-review-august-2026/)
- [Turnstone: Grok Bot pricing explained](https://myturnstone.ai/blog/grok-bot-pricing)
- [Mashable: OpenAI introduces Dots at Dev Day 2026](https://me.mashable.com/tech/76660/openai-introduces-dots-a-new-always-on-ai-agent-at-dev-day-2026)
- [wetheflywheel: OpenAI dots explained](https://wetheflywheel.com/en/ai-assistants/openai-dots/)
- [Factory: OpenAI dots vs coding agents](https://factory.com/articles/what-are-openai-dots)
- [DYMESTY: Meta Muse vs ChatGPT Dots](https://dymesty.com/blogs/articles/meta-muse-vs-openai-dots)
- [CodePick: Cue vs Muse vs Grok Bot vs Dots 2026](https://codepick.dev/zh/compare/cue-vs-muse-vs-grok-bot-vs-dots-2026/)
- [SPIRITT: Replit Missions alternatives](https://spiritt.ai/resources/guides/replit-missions-alternatives)
- [is4.ai: Claude Duet vs OpenAI Dots](https://is4.ai/blog/our-blog-1/claude-duet-vs-openai-dots-656)
- [Standard Compute: Grok Bot vs OpenClaw](https://standardcompute.com/grok-bot-vs-openclaw)
- [Standard Compute: Grok Bot vs Hermes Agent](https://standardcompute.com/grok-bot-vs-hermes-agent)
- [GustinAI: Grok Bot, OpenAI Dots, OpenClaw, Hermes compared](https://gustinai.com/en/blog/ai-agents-compared-grok-bot-dots-openclaw-hermes)
- [10ex: Every Personal AI Agent That Launched in 2026](https://10ex.ai/blog/personal-ai-agents-2026)
- [beam.ai: Grok Bot for Enterprise](https://beam.ai/agentic-insights/grok-bot-enterprise-ai-agents)
