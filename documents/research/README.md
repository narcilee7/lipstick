# research

竞品与形态调研。 lipstick 的架构决策（`documents/archirecture/`）应能追溯到这里的调研结论；新增调研以 `YYYY-MM-DD-<topic>.md` 命名加入本目录。

| 文档 | 内容 |
| --- | --- |
| [2026-12-12-managed-agent-landscape.md](./2026-12-12-managed-agent-landscape.md) | 2026 年常驻托管 Agent（managed agent）产品形态研究：Grok Bot、OpenAI Dots、Meta Muse 等，及其对 lipstick 架构的映射 |
| [2026-12-12-competitive-gaps.md](./2026-12-12-competitive-gaps.md) | 竞品缺口对照（取代形态调研 §4.2）：连接器、主动在世、可交付宿主，以及其余未进品类的差距 |
| [2026-12-12-harness-protocols.md](./2026-12-12-harness-protocols.md) | Harness 接入协议拆解：Pi RPC、Codex App Server、Claude Code headless/SDK、ACP 的会话模型、事件流、审批与能力协商，及对 Harness Contract 的修订建议 |
| [2026-12-12-agent-memory.md](./2026-12-12-agent-memory.md) | Agent Memory 设计实践：文件系统即记忆 / 记忆平台 API / 自编辑内存三个流派，dreaming 离线整理、memory poisoning 安全面，及对 lipstick Memory 语义的建议 |
| [2026-12-12-agent-memory-frontier.md](./2026-12-12-agent-memory-frontier.md) | 2026 Q4 Memory 前沿补充：DISCERN 的 preserve-at-write/resolve-at-read、MemCtrl 的用户控制、SOMem/MemSurgeon 的版本与修复、MGTM 的 summary+facts，及 memory v1 演进建议 |
| [2026-12-12-duplex-channels.md](./2026-12-12-duplex-channels.md) | 双工 Channel：OpenClaw Gateway 多 IM 参考架构、出站消息 per-channel 能力梯度、聊天内审批交互模式、配对与安全，及对 Channel 契约的设计含义 |
| [2026-12-12-event-models.md](./2026-12-12-event-models.md) | 事件模型：Claude SDK/ACP/Codex/Pi 的事件分类学，durable/ephemeral 分裂、追加日志游标重放、背压与订阅过滤的成熟模式，及 lipstick 事件信封设计 |
| [2026-12-12-go-wheels.md](./2026-12-12-go-wheels.md) | Go 生态轮子盘点：MCP/ACP/Codex 协议库、进程沙箱、SQLite 存储、IM SDK、credential store，按核心依赖/产品依赖/参考实现分类及选型纪律 |
| [2026-12-12-sandbox.md](./2026-12-12-sandbox.md) | Agent 沙箱：六个隔离层光谱、Claude Code/Codex 自带沙箱机制、托管沙箱市场（E2B/Daytona/Modal 等）、egress 控制与逃逸事故，及 sandbox 策略的绑定设计 |
| [2026-12-12-agent-runtimes.md](./2026-12-12-agent-runtimes.md) | Agent 运行时竞品：herdr、claude-squad、vibe-kanban、omnara、OpenClaw、ovis 等五类玩家的结构对比，及 self-host 能力对照 |
| [2026-12-12-gateway.md](./2026-12-12-gateway.md) | Gateway 三品类：模型网关（LiteLLM 供应链事件）、MCP 网关/代理/注册表、协议桥生态；Capability Bridge 的治理归属与 Delegation 走 ACP 的结论 |
