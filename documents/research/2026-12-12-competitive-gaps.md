# 竞品缺口对照：进品类还差什么

- 日期：2026-12-12（晚）
- 状态：初版。对照的是**当天代码**，不是早上的架构草案。
- 关联：[常驻托管 Agent 形态](./2026-12-12-managed-agent-landscape.md)、[运行时竞品](./2026-12-12-agent-runtimes.md)、[愿景](../vision/vision-first.md)
- 取代：形态调研 §4.2 的六条缺口。那一节写于双工、委派、浏览器、记忆、静态密钥落地之前，继续拿它排期会把已闭合的事再做一遍。竞品**描述**仍以那篇为准；**缺口**以本文为准。
- 进展：G1 绑定契约见 [ADR-0038](../decisions/0038-connectors.md)。凭证若是带 access_token、refresh_token、token_url、expires_at 的文档，注入前会刷新，普通字符串不变。G2 见 [ADR-0039](../decisions/0039-dream-notifies-owner.md)，另加进程起来时的「Back.」。G3：`serve` 可以只开 HTTP，通道 token 接受 `${secret:name}`，`--agent` 可重复，`init` / `doctor` / `state export|import`，以及 Dockerfile、compose.yaml、deploy/lipstick.service。G4：本机 egress 代理；Seatbelt 只放行代理端口，容器和 bubblewrap 把命令指到同一代理。G5：主人用 `memory` / `memory set` / `forget`，HTTP 有同样的三个入口。G6：定义里的 `budget.session_tokens` / `daily_tokens`，越过就停并把原因送回通道。G7：Slack socket mode、`install agent|skill`、`@name` 与 `handoff`、`status`（working / blocked / idle）、`machines`。HTTP `/` 是主人可读的状态页。第六节不追的项和 WhatsApp / iMessage 仍不做。正文表格是当天的快照，以这段进展和代码为准。

## 1. 调研问题

1. 2026 年下半年收敛出的常驻 Agent 品类，lipstick 现在还缺哪几块才算进得去？
2. 连接器是不是可选项？对照哪些产品可以证明？
3. 除连接器以外，哪些缺口同样是「没有就进不了品类」，哪些只是广度，哪些明确不追？

self-host 在这里不是第 9 个功能，而是这些缺口的落点：凭证、进程、状态留在自己的机器上，副作用仍然可点名。

## 2. 参照系

| 参照 | 用来比什么 | 不用来比什么 |
| --- | --- | --- |
| Grok Bot、OpenAI Dots、Meta Muse、Gemini Spark、Cue、Claude Duet | 常驻个体：云电脑、连接器、审批、主动找人 | 它们的模型、订阅价、自有云 |
| Replit Missions | 目标 + 预算 + 边界这套产品语言 | 把目标写成流程图 |
| OpenClaw、Hermes | 自托管个人/多 Bot：凭证在自己硬件上、技能可分发、IM 很宽 | 自带 agent loop |
| herdr、claude-squad、ovis | 本地进程比终端活得久、手机能 attach | PTY、布局、看板 |
| omnara | 可自托管的 managed-agent API 形态 | 自家引擎 |

herdr 没有连接器，因为它的世界就是仓库和终端。Dots、Grok Bot、Muse、Spark、Cue、OpenClaw 都有「签进你已经在用的系统」。lipstick 的愿景站在后一组（人格、自我、身体、在世），所以缺连接器是品类缺口，不是个人 Agent 的锦上添花。

## 3. 八个结构特征，当天闭合到哪

形态调研 §3 的八条，按代码重打分。图例：✅ 品类意义上有 · ◐ 机制在、产品不成立 · ✗ 没有。

| # | 赢家形态 | 当天现状 | 判定 |
| --- | --- | --- | --- |
| 1 | 具名常驻实例 | 定义目录 + 持久 Session + `lipstick serve`。一个进程一份 `--agent`，前台运行，没有进程守护 | ◐ |
| 2 | 每 Agent 一台电脑 | 浏览器、SSH 环境、Computer Use（Playwright MCP）、容器沙箱、harness 可放进容器或经 SSH 放到远端（[ADR-0035](../decisions/0035-cloud-harness-ssh.md)）。没有快照/休眠，域名 egress 在容器与 Seatbelt 上被拒绝。远端放置时本地 MCP 工具面标 lossy，连接器跟着消失 | ◐ |
| 3 | 后台长任务，卡住或完成时主动找人 | 回答、审批请求、审批结果、回合结束、错误会出站（`gateway.notificationFor`）。dreaming 只整理记忆，不给人发消息。没有「做完了来找你」的任务生命周期，进程死了没有人把重绑通知推到 IM | ◐ |
| 4 | Agent 间通信与交接 | ACP 双向已落地（[ADR-0037](../decisions/0037-acp-both-roles.md)）。一个 daemon 养不了一组具名同事。人与人共享会话明确不做 | ◐ |
| 5 | 审批 + 可写规则 | PolicyEngine：deny 优先，规则 → mode → 人工，终端 / TUI / IM / HTTP 共用一个 broker（[ADR-0027](../decisions/0027-policy-engine.md)） | ✅ |
| 6 | 连接器 / 凭证 | `${secret:name}` 扩进 harness `env` 和 MCP `env`，值在状态目录的 0600 JSON 里，`lipstick secrets` 可写。定义里没有「这个 Agent 有 GitHub / 日历」。没有 OAuth、没有刷新、没有 keyring、没有按环境作用域。通道 token 仍是 `serve` 的命令行旗标 | ◐ |
| 7 | 双工、IM 优先 | Telegram、飞书、终端、HTTP/SSE。出站与入站同一张路由表。没有 Slack / WhatsApp / iMessage / 邮件 / 原生 App。`serve` 拒绝在零 channel 时启动 | ◐ |
| 8 | 预算语言（目标 + 预算 + 边界） | `usage` 事件是观察值。上下文有字节预算。没有花费上限，也没有可插拔的 limit hook | ✗ |

审批是当天相对竞品真正站得住的一条。其余七条都是「槽位或半条链路」，还不是品类里的那件事。

## 4. 缺口

排序按「没有它，个人 Agent 或领域 Agent 就不成立」。广度问题放在后面。

### G1. 连接器还不是定义里的对象

静态密钥只解决「字符串不要写进 yaml」。连接器还要四样东西绑在一起：

| 绑定 | 竞品里长什么样 | 当天 |
| --- | --- | --- |
| 它是谁的系统 | 「这个 Dot 连着 Gmail / 日历 / GitHub」写在身份上 | 最接近的声明是一条 `environments[].kind: mcp`，命令、环境变量、endpoint 由作者自己填 |
| 凭证的生命周期 | OAuth 登录、刷新、按实例收回 | 一个扁平名字 → 字符串。`storage.CredentialStore`（SQLite，按 scope/name）和 `credential.FileStore` 两套并存，运行路径只用后者 |
| 工具出现在同一张目录 | 签进系统之后，工具名稳定 | MCP 环境的 `env` 会展开 `${secret:…}`。工具面本身没有「来自哪个连接器」 |
| 后果可点名 | `calendar.create` 能被规则拦住 | 审批匹配的是工具标题。浏览器里「已经登录了 Gmail」点不出名字 |

浏览器和 Computer Use 是没有 API 时的人的办法。有 API 的系统仍然要一条带身份、带作用域、走同一套策略的连接。云产品两样都给。

个人 Agent 的第一份证明：通道、文件、浏览器，再加邮件或日历之一，OAuth 由凭证库持有，工具进同一张目录，动作走现有 broker。领域 Agent 的第一份证明：那个领域的记录系统（代码库、CRM、内部 API）写进定义，而不是一篇另附的 MCP 安装说明。

框架要守的是绑定契约：声明、取凭证、注入、审计、收回。具体 server 组合现成 MCP。在这条绑定出现之前，定义写得再完整，Agent 也进不了它该在的世界。

### G2. 在世停在「有人说话才回答」

出站今天覆盖五类事件：审批请求、审批结果、Agent 正文、回合结束、错误。这是双工，是人发了一句之后的回程。

品类里的在世是另一件事：任务在 App 关掉之后继续，完成、卡住、到点时由 Agent 先开口（日报、做完了、需要你）。dreaming 的调度器只调用 `Store.Dream`，产物留在记忆文件里。没有一条从「后台作业结束」到「推给 owner」的路径。进程被杀之后，IM 上也不会出现重绑通知——这是架构 Phase 03 的验收项，仍然开着。

### G3. 宿主还不是一个可以交出去的进程

| 缺口 | 现状 |
| --- | --- |
| 部署物 | 没有镜像、compose、systemd、安装脚本、发布。交付是 `make build` 出一个二进制 |
| 守护 | `serve` 是前台进程，SIGINT/SIGTERM 即退出。没有拉起、没有健康检查之后通知 owner |
| 一个宿主多个人 | `--agent` 是一份定义。个人 Agent 和领域 Agent 要同时在，就得自己起多份进程 |
| 控制面 | HTTP/SSE 能回放、发送、审批，但是附加面。零 IM channel 时 `serve` 直接拒绝 |
| 通道自己的凭证 | Telegram token、飞书 secret 是旗标，不进 `lipstick secrets` |
| 引擎在哪 | 本机 PATH、或镜像里已经装好、或 SSH 远端按名字能找到。lipstick 不携带智能 |
| 状态搬迁 | 会话在 SQLite，密钥在旁边的 JSON。换一台机器没有迁移路径。Postgres 按 [ADR-0001](../decisions/0001-storage-interface.md) 等真实远端需求再做，现在确实还没有这个需求之外的实现 |
| 产品壳 | 没有 `init`、没有个人/领域模板、没有可分发的 Agent 目录、没有 `doctor`、没有 web 控制台。`apps/web` 在 [ADR-0002](../decisions/0002-apps-layout.md) 里仍是以后 |

self-host 的价值要落在这里才成立：这台机器上的进程比终端活得久，凭证不离开这台机器，手机找得到它。现在三句里只具备拼出来的可能。

### G4. 引擎一旦离开本机，连接器就断

[ADR-0035](../decisions/0035-cloud-harness-ssh.md) 把 harness 经 SSH 放到远端，协议不用改。同时写明：远端进程看不见本机 Unix socket 上的 MCP ingress，tool plane 不起，loss report 标 `tool/lipstick [lossy]`；声明的 browser / mcp / computer 对远端 harness 不可达。

这和 G1 是同一条缺口的两头。云产品的电脑和连接器在同一台机器上。我们若把引擎放到「世界所在的那台机器」，手却留在 lipstick 这边，Agent 就变成一个够不着工具的远端进程。容器放置也要求镜像自带引擎，否则拒绝启动。

域名级 egress 同样没合上：容器后端只接受网络开或关，allowlist 会报错（需要一台按域名过滤的代理，[ADR-0009](../decisions/0009-environment-and-sandbox.md) 的待办）。Seatbelt 侧也不是任意域名白名单。连接器上线之后，这条会变成「策略写了域名，执行层做不到」。

### G5. 连续性停在这一台机器的文件里

Session、事件日志、记忆文件、dreaming、跨重启续接都在。换机器、换磁盘之外，它还认不认识自己，没有路径。

记忆对主人也还不是一件可以管理的东西。文件在状态目录里，检索会进下一轮上下文。竞品里的长期档案是主人能看、能改、能让它忘掉的（形态调研把「个性化记忆」算进常驻实例；memory 前沿调研里的用户控制同理）。没有这层，自我是给运行时看的，不是给主人看的。

### G6. 没有花费边界

Missions 把「目标 + 预算 + 边界」说成产品语言。边界我们有（审批和沙箱）。预算没有：`usage` 明确是观察，不是上限；上下文预算是字节，不是钱，也不是 token。lipstick 不做计费（[ADR-0004](../decisions/0004-gateway-has-no-model-layer.md)）。缺的是产品层能挂上的 limit hook——一次 run、一个 Agent、一天，到了就停并告诉人。没有这条，自托管之后的成本事故没有框架内的刹车。

### G7. 广度：通道、技能、一组同事

这些有了 G1–G3 之后才有意义，没有它们品类还不成立，有了它们也不够单独构成品类。

| 缺口 | 参照 | 当天 |
| --- | --- | --- |
| IM 宽度 | OpenClaw 二十多个通道；Slack 在我们自己的调研里是第二梯队 | Telegram + 飞书。WhatsApp / iMessage 按架构后置 |
| 技能从哪来 | OpenClaw / Hermes 有可分发的技能生态 | `skills/<name>/SKILL.md` 能投影到三个引擎，有损会写进报告。没有目录，没有安装一个领域 Agent 的动作 |
| 一组具名同事 | Grok Bot 的卖点是 Bot 之间交接 | ACP 能把外部 Agent 当工具、也能被外部调用。一个 serve 里没有第二个具名实例，也没有异步 inbox |
| 主人看得见的状态 | herdr 用终端字节猜 working / blocked / idle；我们有精确的 `approval_request` | 手机上能看到的是对话和审批按钮，没有独立的状态面 |
| 多机一个窗口 | herdr：本地 + 保存的 SSH 机器 | SSH 放置是单台远端。没有机器清单，没有统一的 Agent 列表 |

## 5. 已经闭合，不要再写进缺口

形态调研 §4.2 和运行时调研 §6 里，下面这些当天已经有实现。重做它们不推进品类。

| 当时的说法 | 当天 |
| --- | --- |
| Channel 只有人 → Agent | `serve` 把回答和审批送回同一条 IM；出站有降级队列 |
| Delegation 只有名字 | ACP client 与 server 都在，委派进事件日志 |
| 凭证管理空白 | 静态 `${secret:name}` + 0600 文件 + `lipstick secrets`。缺的是 G1 的连接器，不是再做一个键值表 |
| Browser 还不是环境 | `kind: browser` 与 `kind: computer` 已声明，Computer Use 走 Playwright MCP |
| Memory 语义为空 | 文件即记忆、检索进上下文、daemon 可定时 dreaming |
| 能做事，不能在世 | 在世的**管道**有了。缺的是 G2 的主动开口和 G3 的守护 |

## 6. 明确不追

| 不追 | 理由 |
| --- | --- |
| PTY 多路复用、布局恢复 | herdr 的层。我们卖协议事件 |
| 看板、工单、目标编排 | 愿景禁止用流程图替 Agent 决定顺序。G6 要的是预算刹车，不是 Missions 的计划器 |
| 每个 Agent 一台我们卖的 VM | 电脑是环境（本机 / 容器 / SSH / 浏览器），不是产品存货 |
| 手写几百个 SaaS 集成 | 绑定契约是框架的。server 用现成 MCP。第一份证明只需要一个生活系统和一个领域系统 |
| 多人共享一个会话、按 principal 分权 | [ADR-0037](../decisions/0037-acp-both-roles.md) 已排除。团队形态若要做，是多个具名实例，不是一个会话里的多个人 |
| 模型网关做进 core | 独立 module。连接器凭证和模型密钥不是同一种流量 |
| 计费 | usage 给产品层。框架不向终端用户按 token 计价 |

引擎可选能力里仍未接线的 Fork、会话内换模型、compaction 控制、Health/Ping、错误分类，留在 harness 缺口里排。它们影响「同一份定义换引擎还诚不诚实」，不决定个人 Agent 或领域 Agent 进不进得了品类。

## 7. 结论

进品类的顺序是 G1 → G2 → G3，G4 和 G1 绑在一起做，否则远端放置会把刚接上的手拆掉。G5、G6 是这个宿主敢长期开着的条件。G7 是之后的宽度。

self-host 相对云产品的差异只有一句：同一批连接、同一种审批，凭证和进程在主人的机器上。G1 和 G3 没合上之前，这句话没有落点。

## 8. 来源

- 竞品事实：[2026-12-12-managed-agent-landscape.md](./2026-12-12-managed-agent-landscape.md)、[2026-12-12-agent-runtimes.md](./2026-12-12-agent-runtimes.md)。本文不重新采集 star 数与定价。
- 当天实现：`agent/environment.go`、`credential/credential.go`、`compose/environments.go`、`compose/placement.go`、`apps/cli/cmd_serve.go`、`apps/cli/cmd_secrets.go`、`gateway/gateway.go` 的 `notificationFor`、`apps/cli/internal/serve/dream.go`。
- 决策：[ADR-0001](../decisions/0001-storage-interface.md)、[ADR-0002](../decisions/0002-apps-layout.md)、[ADR-0004](../decisions/0004-gateway-has-no-model-layer.md)、[ADR-0009](../decisions/0009-environment-and-sandbox.md)、[ADR-0027](../decisions/0027-policy-engine.md)、[ADR-0035](../decisions/0035-cloud-harness-ssh.md)、[ADR-0037](../decisions/0037-acp-both-roles.md)。
