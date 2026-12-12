# Agent 运行时竞品调研（2026-12）

调研日期：2026-12-12
状态：初版
关联：[managed agent 形态](./2026-12-12-managed-agent-landscape.md)、[双工 Channel](./2026-12-12-duplex-channels.md)、[Harness 协议](./2026-12-12-harness-protocols.md)、[愿景](../vision/vision-first.md)、[Harness gap](../capabilities/2026-12-12-harness-gap.md)

## 1. 调研问题

我们要回答三个问题：

1. "coding agent 的运行时"这一层已经被谁占住了？
2. 我们能不能靠"自己托管自己（self-host）"来落地，还差什么？
3. 哪些能力该抄、哪些不该碰？

数据来源：GitHub API 与各项目 README（2026-12-12 抓取）。**star 数在该类目噪声很大（存在刷量与短期爆款），只作相对参考，不作结论依据。**

## 2. 五类玩家

### 2.1 终端运行时 / 多路复用

**herdr**（`herdrdev/herdr`，Rust，~55k★）——"the runtime your coding agents live on"。

- 常驻后台 server，**detach 不中断**：关客户端或断 SSH 后终端继续跑；机器重启会恢复布局，受支持的 agent 还能 resume 会话（原进程不存活）。
- 多机器一个窗口：本地 + 保存的 SSH 机器，统一 agent 列表，独立重连。
- **pane 状态标记 working / blocked / idle**——从终端输出推断。
- agent-native：agent 通过 CLI + socket API 驱动 herdr，可以 spawn pane、互相 prompt、等对方真正 blocked。
- 不包装引擎，"owns their terminals"，支持 claude/codex/cursor/opencode/grok 等。
- 单 Rust 二进制，tmux 风格前缀键 + 鼠标，插件市场。

同层基座：`tmux` / `zellij`（无 agent 语义）。

### 2.2 多 agent 调度 / 看板

- **claude-squad**（`smtg-ai/claude-squad`，~9k★）：终端内管理多个 Claude Code / Codex / Gemini / Aider，**每个任务一个隔离 git workspace**，后台跑、可自动接受（yolo），应用前可 review 变更。
- **vibe-kanban**（`BloopAI/vibe-kanban`，~29k★）：看板式规划 + workspace 执行。**注意：README 已标注 "Vibe Kanban is sunsetting"**——这是本调研最重要的反面证据。
- **orca**（`stablyai/orca`，~176k★）：bots 跑在 agent IDE 里，"bring your own everything"，Slack/手机提问，需要你时"一个 tab 的距离"。

### 2.3 托管 agent 平台

- **omnara**（`omnara-ai/omnara`，~3.5k★）：自称"open-source managed agent platform"，**可自托管的 Claude Managed Agents / OpenAI Agents API 替代品**；提供 API 运行 agent，客户端在桌面/手机。
- 商业侧：Claude Managed Agents、OpenAI Agents API、以及 [形态调研](./2026-12-12-managed-agent-landscape.md) 里的 Grok Bot / OpenAI Dots / Meta Muse / Gemini Spark / Manus Cue / Replit Missions / Claude Duet——共同点是**每 agent 一台云电脑 + 后台长任务 + 主动找人 + 审批**。

### 2.4 个人助手网关

- **OpenClaw**（`openclaw/openclaw`，~396k★，501(c)(3) 基金会）：一个 Gateway 跑在你自己机器上，接 20+ IM 与原生 app；"state, memory, credentials 都在你的硬件上"，模型与 harness 是**可替换插件**；架构主张是"可信 gateway、不可信执行、策略由代码强制"。

### 2.5 远程 / 移动 attach 层

- **ovis**（`ovis-sh/ovis`，~2.4k★）：把本机跑的 Claude Code / Codex "放到桌面、手机、浏览器"里对话与应答。
- 生态插件：`sheprd`（跨机器从手机跑多 agent）、`collie`（herdr 的移动端）。

## 3. 关键维度对比

| 维度 | herdr | claude-squad | vibe-kanban | omnara | OpenClaw | **lipstick（当前）** |
| --- | --- | --- | --- | --- | --- | --- |
| 抽象单位 | pane / PTY | 任务 + 隔离 git worktree | 工单 + workspace | agent（API 调用） | 会话 + IM 通道 | **协议会话 + 事件** |
| 引擎覆盖 | 任意 TUI 程序 | 若干 CLI agent | 若干 CLI agent | 自家/托管引擎 | 插件式 harness | **只说协议的（pi/codex/claude）** |
| 状态检测 | 终端字节推断 | 进程/会话输出 | 任务状态机 | 协议回调 | 事件 + 通道 | **协议事件（精确）** |
| 持久化 | 进程存活 + 布局恢复 | worktree 保留 | 工单记录 | 平台侧 | 状态与记忆在本地 | **事件日志，可重放** |
| 治理（审批/沙箱/策略） | 无（交给终端与机器） | yolo/自动接受 | 无 | 平台侧有 | 有（策略由代码强制） | **有（broker + sandbox + 计划中的 PolicyEngine）** |
| 资源组合（skills/knowledge/memory/tools） | 无（用户自己铺文件） | worktree 内自带 | 无 | 平台侧 | memory + skills 生态 | **资源投影 + 有损报告（差异化）** |
| 多 agent 协作 | pane 并列 + agent 互驱 | 实例并列 | 看板分配 | API 编排 | 多 Bot + 交接 | ❌ 未做（ACP 待设计） |
| 人机界面 | TUI + 桌面 + 移动 | TUI | Web 看板 | 桌面/手机 | 20+ IM + 原生 app | terminal/telegram/feishu + MCP |
| 部署 | 本地单二进制 + 多机 | 本地 | 本地/团队 | 自托管/云 | 本地 Gateway | 本地（无 daemon） |
| 许可 | Apache-2.0 | 开源 | 开源（退役） | 开源 | 开源（基金会） | — |

## 4. 结构性观察

### 4.1 终端层的赢家已定，竞争点不在协议

herdr 55k★ + 完整插件生态（移动端、跨机、可观测）说明：**PTY 多路复用这一层没必要重做**。他们卷的是 UX（前缀键 + 鼠标 + 布局）与多机，不是语义。我们要做的是让它管不到的层，或与它组合。

### 4.2 状态检测是分水岭：推断 vs 语义

- herdr / claude-squad 从终端字节或进程状态**猜** working / blocked / idle。
- 托管平台（omnara、Claude Managed Agents）与我们从**协议事件**读。

差别在"blocked"的精度：herdr 看到的是"输出停了"，我们看到的是 `approval_request` 携带哪个工具、什么参数、什么策略建议。**这是我们的结构性优势**，也是为什么"审批路由到 IM"在我们的架构里是自然产物，而在终端层只能靠正则。

### 4.3 组合能力普遍薄弱——这是最大的空白

所有本地工具的共同假设是：**agent 的世界由用户自己铺**（文件放对了就行）。没有一个在管：

- 同一份定义在不同引擎上的**有损迁移**（我们做了 profile + loss report）；
- skills / knowledge / memory 的**可解释绑定**（我们做了 canonical 资源 + digest）；
- 工具面的统一（MCP 双向）。

托管平台在平台侧做了类似的事，但代价是**世界在别人机器上**。本地 + 组合 + 可解释，这个组合目前没人占。

### 4.4 治理在本地层几乎空白

herdr / claude-squad / vibe-kanban 都不处理审批与沙箱，默认"机器就是边界"。OpenClaw 有策略但面向 IM 助手场景。**"本地优先 + 有真实审批与沙箱"**是空位——而它恰好是让 agent 敢于后台长跑的前提。

### 4.5 看板式编排在退潮

vibe-kanban（29k★）宣布 sunsetting，是个强信号：**把 agent 塞进工单/看板/流程图的编排层，价值低于预期**。人真正想要的是"它自己在跑、卡住会找我"，不是"我给它排好步骤"。这与我们愿景（不编排、给世界与边界）互相印证。

## 5. 对我们的含义

### 该抄

| 能力 | 来自 | 为什么 |
| --- | --- | --- |
| detach / attach（关客户端不中断） | herdr | self-host 的前提：agent 必须比我的终端活得久 |
| 状态可见（working / blocked / idle） | herdr / claude-squad | 但我们用**协议事件**实现，比推断精确 |
| 隔离 workspace per task | claude-squad | 我们已有 workdir + sandbox，缺"一键多任务" |
| 移动/IM 应答 | ovis / OpenClaw | 网关与审批降级已具备，缺 daemon 接线 |
| 自托管 managed platform 的 API 形态 | omnara | 我们的 gateway HTTP/MCP/ACP 面就是它 |

### 不抄

| 不抄 | 理由 |
| --- | --- |
| PTY 多路复用 / 布局恢复 / 前缀键 | 与 herdr 竞争没有胜算，且不是我们的抽象层 |
| 看板 / 工单 / 流程图编排 | vibe-kanban 退潮 + 违背愿景 |
| 云电脑（每 agent 一台 VM） | 我们走"环境即能力源"（本地/SSH/浏览器/沙箱），不是卖 VM |
| 终端字节解析 | 我们已经有协议事件，倒退没必要 |

### 我们的定位（一句话）

> herdr 卖"agent 的终端不死"，托管平台卖"agent 的电脑在云上"，
> 我们卖**"同一个 agent，在任何引擎上、有连续自我、有真实边界"**。

## 6. self-host 的能力对照

把"用我们开发我们"拆成四层，对照现状（详见 [Harness gap](../capabilities/2026-12-12-harness-gap.md)）：

| 层 | 需求 | 现状 |
| --- | --- | --- |
| 做事 | 会话 + 工具 + 工作区 + 沙箱 + 记忆 | ✅ 已通（`run` 端到端，三引擎实测） |
| 连续 | 事件日志重放 + 跨会话记忆 | ✅ 日志与记忆已接；⚠️ driver `Resume` 未接 |
| 在世 | 常驻（daemon）、后台长跑、卡住主动找人 | ❌ 全缺（channel 出站与审批降级已写好，差接线） |
| 协作 | 多 agent 派发 / 委派 / 交接 | ❌ 未做（ACP 待设计） |

**结论：能"做事"，还不能"在世"。** 缺口集中在 daemon + 出站接线 + resume，而不是能力面本身——这四条做完，我们就具备 self-host 的完整闭环，并且是 herdr 做不到的那一半（语义治理）。

## 7. 来源

- [herdr](https://github.com/herdrdev/herdr)（README、topics、仓库元数据）· [herdr.dev](https://herdr.dev)
- [herdr-core](https://github.com/herdrdev/herdr-core)（terminals for coding agents）
- [claude-squad](https://github.com/smtg-ai/claude-squad)
- [vibe-kanban](https://github.com/BloopAI/vibe-kanban)（README 标注 sunsetting）
- [omnara](https://github.com/omnara-ai/omnara)
- [openclaw](https://github.com/openclaw/openclaw)（README、Why OpenClaw）
- [ovis](https://github.com/ovis-sh/ovis)
- [orca](https://github.com/stablyai/orca)
- 生态插件样本：`sheprd-labs/sheprd`、`AltanS/collie`、`furkankly/zoetrope`、`sodiumsun/agenttrail`
- 数据快照：GitHub Search API，2026-12-12
