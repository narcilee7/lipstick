# 未来工作清单（未决）

> 状态：**未设计/未排期**。这里记录已经识别、但还没有想清楚或没有触发条件的工作。不是承诺，也不是拒绝；写下来是为了下次讨论从同一个起点开始。
>
> 已确定的决策在 [decisions](../decisions/)，已知缺口在 [harness-gap](./2026-12-12-harness-gap.md)。

## 1. host/container 的运行时策略放宽（restart-on-amendment）

**现状**

- Codex 的 `allow_session` 走引擎原生 amendment（`acceptWithExecpolicyAmendment` / `applyNetworkPolicyAmendment`），不需要重启；
- host / container enforcement 的策略在进程启动时固定，已启动的 harness 无法放宽；当前只能 deny 或等会话结束。

**卡点：没有"谁提出修正案"的来源**

1. 终端/IM 的审批请求只有标题（`ApprovalRequestPayload.Title` + `Detail`），没有规范化的 `sandbox.Amendment`（要新增的可写路径 / 网络主机）；
2. 工具调用（`ws__fs_write`、`ws__fs_exec` 等）目前不经过审批面，所以不会产生"这个写入需要放宽工作区"的事件；
3. 即使有修正案，host/container 需要**重启 harness 进程**才能生效：
   - Pi/Codex 是**一个进程服务多个会话**，重启 runtime 会影响所有会话，必须按"会话是否独占 runtime"区分；
   - 重启后需要 Resume + 事件流不能断（TUI/HTTP/IM 的 `Session.Events` 目前是单消费者 channel，需要稳定 fan-in）。

**可选方向（未选定）**

- **A. 审批携带修正案**：`ApprovalRequestPayload` 增加 `Amendment`；PolicyEngine 在 `allow_session` 时应用；engine-native 直接下发，host/container 触发会话重启。前置：工具调用进入审批面 + 稳定事件 fan-in + 共享 runtime 的重启语义。
- **B. 明确不支持运行时放宽**：host/container 只能 allow_once/deny，放宽必须新会话。文档化即可，零实现成本。

**验收草案（若选 A）**

- 一个 host enforcement 的会话在审批后获得新的可写路径，且**不丢失**已完成的 turn 与事件订阅；
- 共享 runtime 的多会话场景下，只重启受影响的会话（或明确拒绝并说明）；
- 拒绝路径：修正案未获批时策略不变，审批超时自动 decline。

**为什么先不做**：它同时改审批契约、事件订阅模型和 runtime 生命周期，收益取决于"是否真的需要会话内放宽"这个产品问题。先确认需求，再决定 A/B。

## 2. 其他已识别、未排期

| 项 | 现状 | 备注 |
| --- | --- | --- |
| E2B / Daytona 原生 API 适配器 | 已支持远程 Docker 守护进程（`sandbox.docker_host`）；厂商 API 未接 | 需要厂商文档与凭据做验证，不能猜端点 |
| 远端 placement 的真实主机联调 | ssh 传输、资源投影、HTTP MCP 隧道已实现；只用脚本/单测验证过接缝 | 需要一个可连的 SSH 目标做端到端 |
| 多进程/多租户 | 单体 + SQLite；`storage` 端口可换后端 | 明确后置（用户决定） |
| host/container 崩溃重启策略（Supervisor） | 只有错误上报，没有自动重绑 | Phase 01 验收项，未排期 |
| 远端 memory 文件 | 远端 placement 只做 per-turn 上下文注入 | 文件物化/捕获需要远端同步策略 |
