# 2026 Agent Memory 设计实践调研

调研日期：2026-12-12
状态：初版
关联：架构文档缺口 #5（Memory 语义）；形态调研中"常驻 Agent 个性化记忆"特征。

## 1. 调研问题

lipstick 的 Resources 维度包含 Memory，但目前没有任何语义设计：谁写、何时写、如何进上下文、跨 harness 怎么办。本调研回答：

1. 2026 年主流系统怎么做 agent memory，收敛于哪些架构模式？
2. 对 harness 中立的 lipstick，哪种模式可迁移、哪种必须作为可选能力？
3. 安全问题（memory poisoning、文件权限）对设计有什么硬性要求？

## 2. 三个流派

2026 年中，三家模型厂和主流开源框架都发布了原生 memory 原语，做了三种不同选择：

| 流派 | 代表 | 记忆住哪 | 谁来写 |
| --- | --- | --- | --- |
| **文件系统即记忆** | Anthropic Memory Stores、OpenClaw、ChatGPT Dreaming V3 | 挂载到 agent 沙箱的目录（`/mnt/memory/`、`MEMORY.md`） | Agent 用普通文件工具读写；离线"consolidation/dreaming"进程整理 |
| **记忆平台/API** | Mem0、Zep/Graphiti、Cognee | 向量库 + 时序知识图谱（托管服务） | 独立抽取管线（LLM 从对话提取事实，ADD/UPDATE/DELETE） |
| **自编辑 agent 内存** | Letta（原 MemGPT） | Agent runtime 内置三级存储（core/recall/archival） | Agent 在自己的 loop 里用工具调用管理自己的记忆 |

关键背景阅读：[How Anthropic, Google, and OpenAI Each Implemented Agent Memory in 2026](https://www.getfeather.store/theory/anthropic-memory-tool-google-openai-comparison-2026)（三家三种默认选择）、[2026 Agent 记忆分层全景](https://juejin.cn/post/7712655147679596582)（八大方案横评）。

### 2.1 文件系统即记忆（与 lipstick 最相关）

**Anthropic Memory Stores**（2026-04-23 公测）：workspace 作用域的文本文档集合，挂载在 session 沙箱内 `/mnt/memory/`（FUSE），agent 用标准文件工具（read/write/edit/grep）读写，**没有专用 memory 工具**；每次变更产生不可变提交 + 审计轨迹；权限在文件系统层强制（`read_write` 或 `read_only`）。2026-05-06 增加 **Dreaming**（研究预览）：计划任务在 session 之间复盘会话与记忆库、提取模式、整理记忆——**不在关键路径上**。来源：[perea.ai 调研](https://perea.ai/research/claude-managed-agents-memory-stores)、[metavert.io](https://metavert.io/agentic-memory)、[Blake Crosley](https://blakecrosley.com/guides/agent-architecture)。

**OpenClaw**：纯 Markdown，文件即真理（"the model only remembers what gets saved to disk"）：
- `MEMORY.md`——人工/agent 策展的长期事实（身份、偏好、决策），session 启动时注入；
- `memory/YYYY-MM-DD.md`——追加式每日日志，当天和昨天的自动加载，更早的按需检索；
- `USER.md` 用户档案、`DREAMS.md` dreaming 产物；
- 检索：`memory_search`（BM25 + 向量混合）、`memory_get`（按文件/行范围）；索引层 SQLite + embeddings，**文件仍是 source of truth**；
- 时间衰减：30 天半衰期，evergreen 文件豁免；
- 并发：Lane Queue 串行化 memory 写，防竞争；compaction 前 memory flush 防上下文丢失；
- **Dreaming**：后台进程把每日日志里的材料提升（promote）进 MEMORY.md。
来源：[past.dev](https://past.dev/blog/openclaw-memory)、[tryupskill](https://tryupskill.app/blog/how-openclaw-orchestrates-long-term-memory)、[openclawbook ch28](https://www.openclawbook.xyz/en/ch28-memory-system/28.1-memory-model-design)。

**ChatGPT Dreaming V3**（2026-06-04）：离线架构，事实召回 41.5% → 82.8%，偏好遵循 31.4% → 71.3%；删除聊天不会删除已提炼的记忆（争议点）。来源：[janwilmake 分析](https://github.com/janwilmake/auto-blog/blob/main/posts/2026-06-07-chatgpt-dreaming-v3-deleting-chats-wont-delete-you.md)。

### 2.2 记忆平台/API

- **Mem0**：插在用户与 LLM 之间的无侵入层；LLM 从对话被动抽取事实，向量存储 + 可选知识图谱；v3 转向 **ADD-only** 架构（不更新旧记忆，用新事实 supersede）；比朴素 RAG 省 80–90% token。框架无关，可插 LangChain/CrewAI 等。
- **Zep/Graphiti**：**时序知识图谱**。事实带有效期，"搬家到柏林"会让"l住伦敦"自动失效（episodic edges + invalidation）；长会话评估（LongMemEval）上领先。CE 已弃用，走托管平台。
- **Cognee**：内存（RAM）隐喻：memories/tasks/processes 三类对象，分层召回。
- 基准混战：各家自测 LongMemEval/LoCoMo 分数互相矛盾（Mem0 自测 94.4 vs 独立评测 49.0）；有独立评测中**纯 BM25 打败了所有记忆产品**。对 lipstck 的教训：不要自建向量记忆栈，简单检索 + 策展文件已经很有竞争力。来源：[ajayk.sh](https://www.ajayk.sh/blog/agent-memory-systems-2026/)、[vectorize 对比](https://www.developersdigest.tech/blog/best-ai-agent-memory-providers-2026)。

### 2.3 自编辑 agent 内存（Letta）

三级：**Core**（带标签的 memory block，如 human/persona，每轮都在上下文里）、**Recall**（会话历史，出上下文可检索）、**Archival**（外部存储，agent 用工具查）。核心是**记忆管理是 agent 自己的工作**：用与普通工具相同的机制决定记什么、删什么、归档什么。Sleep-time compute 把整理移到离线。ADE 可视化调试记忆演化。注意：Letta 已把 Python server 归档转向 TypeScript 的 Letta Code——它自己也是一个 harness，不是中立的记忆层。来源：[Dataaspirant](https://dataaspirant.com/blog/mem0-vs-letta-vs-zep/)、[Caura 替代品分析](https://caura.ai/blog/letta-alternatives/)、[Seekvana](https://seekvana.com/library/agentic-ai/memory-research-memgpt-letta-sleep-time)。

## 3. 安全问题（硬要求）

1. **Memory poisoning 是实际攻击面**：MemGhost（arXiv 2607.05189）用一封邮件对 OpenClaw 做到 87.5% 端到端攻击成功率——markdown memory 文件被投毒后污染所有后续会话。OWASP 已有 agent memory guard 项目（扫描、快照、回滚）。设计要求：memory 写入走 PolicyEngine 审批面；外部内容（邮件、网页）进入 memory 前要有来源标记或隔离。
2. **文件权限**：CVE-2026-34450 / CVE-2026-41686——Claude SDK 文件系统 memory 工具默认 0o666 世界可读。lipstick 物化 memory 文件时必须显式 `chmod 0600`，写进 conformance。
3. **删除权 vs 提炼权**：ChatGPT Dreaming V3 的"删聊天不删记忆"争议说明：用户删除操作必须级联到记忆库，这是产品红线。

## 4. 对 lipstick 的设计含义

1. **Memory 是 Resource 的一种，绑定走 Materialization**：文件即记忆的共识（Anthropic、OpenClaw 殊途同归）对 harness 中立的 lipstick 是天大利好——memory 物化为工作区文件（`MEMORY.md` + `memory/YYYY-MM-DD.md`）后，任何 harness 用自己的文件工具就能读写，**零协议注入**。这是四种 Binding 机制里 materialization 价值的最强证据。
2. **分层与职责**：
   - 工作记忆（上下文/compaction）——harness 内部，lipstick 不碰；
   - 情景记忆（会话事件流）——**lipstick 的 Session 追加日志已经是**，天然覆盖；
   - 语义/策展记忆（MEMORY.md + 每日日志）——lipstick 定义文件契约 + 注入策略；
   - 程序记忆（skills）——已在 Skills 维度。
3. **Dreaming/consolidation 是 Host 层后台作业**：对标 Anthropic Dreaming 与 OpenClaw 的 promote 机制——Host 在 session settled 后触发 consolidation Run（用一个廉价模型/harness 把日志提炼进 MEMORY.md）。这直接落在 lipstick 已设计的 Host + Run 抽象上，不需要新概念。
4. **记忆检索不必自建向量栈**：第一版用文件 + grep/BM25（宿主提供 `memory_search` 工具），留 `VectorIndex` 为可选后端。benchmark 教训在先。
5. **写入治理**：memory 写工具走 capability 注入时挂 PolicyEngine；外部来源内容进 memory 需要隔离区；文件权限 0600；用户删除级联——这四条进 conformance。
6. **Write 接口先于 Read 接口**：记忆系统最常见失败是"记了不进上下文"或"从不写"。契约上先保证：启动注入哪些文件（按容量预算）、agent 何时被触发写（turn 结束钩子）、compaction 前 flush。

## 5. 来源

- [How Anthropic, Google, and OpenAI Each Implemented Agent Memory in 2026](https://www.getfeather.store/theory/anthropic-memory-tool-google-openai-comparison-2026)
- [perea.ai: Claude Managed Agents Memory Stores](https://perea.ai/research/claude-managed-agents-memory-stores)
- [metavert.io: Agentic Memory](https://metavert.io/agentic-memory)
- [Blake Crosley: Agent Architecture（含 Dreaming）](https://blakecrosley.com/guides/agent-architecture)
- [past.dev: How OpenClaw's memory works](https://past.dev/blog/openclaw-memory)
- [tryupskill: How OpenClaw Orchestrates Long-Term Memory](https://tryupskill.app/blog/how-openclaw-orchestrates-long-term-memory)
- [OpenClaw-Book 28.1 Memory Model Design](https://www.openclawbook.xyz/en/ch28-memory-system/28.1-memory-model-design)
- [OWASP Agent Memory Guard issue（含 MemGhost 数据）](https://github.com/OWASP/www-project-agent-memory-guard/issues/142)
- [janwilmake: ChatGPT Dreaming V3 分析](https://github.com/janwilmake/auto-blog/blob/main/posts/2026-06-07-chatgpt-dreaming-v3-deleting-chats-wont-delete-you.md)
- [ajayk.sh: Agent Memory in 2026（基准评测质疑）](https://www.ajayk.sh/blog/agent-memory-systems-2026/)
- [2026 Agent 记忆分层全景（掘金）](https://juejin.cn/post/7712655147679596582)
- [Dataaspirant: Mem0 vs Letta vs Zep](https://dataaspirant.com/blog/mem0-vs-letta-vs-zep/)
- [Seekvana: MemGPT & Letta sleep-time compute](https://seekvana.com/library/agentic-ai/memory-research-memgpt-letta-sleep-time)
- [Caura: Letta alternatives（Letta 转向 Letta Code）](https://caura.ai/blog/letta-alternatives/)
- [GitLab advisory: CVE-2026-41686](https://advisories.gitlab.com/npm/@anthropic-ai/sdk/CVE-2026-41686/)
