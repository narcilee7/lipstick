# ADR-0017：serve —— 同一个 pipeline，换一个驱动方向

- 日期：2026-12-12
- 状态：accepted
- 关联：[架构 v2](../../archirecture/2026-12-12-v2.md) §14 Phase 03、[ADR-0003](./0003-compose-not-build.md)、[ADR-0015](./0015-cli-layering.md)、[ADR-0016](./0016-tui-surface.md)

## 背景

`gateway`（路由、身份、pairing、审批生命周期）、`channel`（telegram/feishu 适配器）、`pipeline`（会话组合）三者都已完成，但没有任何一个 `serve` 把它们接起来：

- 手机上的消息进不来，审批只能在终端回答；
- Phase 03 的验收"IM 收审批、点按钮、agent 继续执行"无法开始；
- 更严重的是，`gateway.notificationFor` 只通知审批、错误和 "Turn complete."，**不通知 agent 的回答**——即使有 daemon，用户也收不到答案。

## 决策

### 1. `serve` 只是换驱动方向

```
run/tui:  terminal ──► pipeline ──► events ──► terminal
serve:    gateway  ──► pipeline ──► events ──► gateway
```

组合仍是 `pipeline.Prepare/Start`。差别在于事件消费者：终端自己渲染，daemon 把同一批 `protocol.Event` 交给 `gateway.DispatchEvent`。

### 2. 会话身份归 gateway 的路由器，pipeline 服从

Router 在第一次收到某个会话位置（`agent::channel:surface`）的消息时生成 session id 并写 session + route（同一事务）。因此 manager：

- 以 **路由器的 session id** 调 `pipeline.Start`（`Options.SessionID`），让 route、事件日志、会话记录三者指向同一个 id；
- 每个会话位置一个 pipeline 会话，首次接触时惰性启动；
- 同一会话的并发首包用 `entry.ready` 收敛，只启动一次。

### 3. 一个数据库，注入而非复制

`pipeline.Options` 新增 `Registry` / `EventLog` 注入：daemon 打开一个 SQLite，pipeline 不再每个会话各开一个连接，也不关闭它（生命周期归 daemon）。这同时让 gateway 与所有会话看到同一份 route/session/event 数据。

### 4. 身份：pairing 是默认，owner 必须可引导

Guard 默认拒绝未知身份，产生 pairing code。但配对命令 `/pair <code>` 本身要求已认证身份——没有引导就死锁。因此：

- `--owner <channel>:<user>` 在启动时把 owner principal 与一个平台身份预先绑定；
- 陌生人的 pairing code 打到操作者日志里，操作者转给 owner，owner 从自己的 IM 发 `/pair <code>`；
- 绑定后，该身份的消息进入 agent。

这不是放宽：仍然只有 owner（或 owner 显式批准的 code）能到达 agent。

### 5. 审批：出站即审批面，超时必须兜底

- `approval_request` → gateway → 平台原生按钮（有交互组件时）或文本语法；
- 按钮回调/文本回复 → gateway → `manager.Resolve` → `pipeline.Session.Resolve` → host；
- 后台每 30s `SweepApprovals`，超时自动 decline——"沉默不是同意"。

### 6. 回答必须送达（修 gateway）

`AgentMessage` 现在是通知类型，文案就是回答正文。必须用 `protocol.PayloadAs` 而不是类型断言：host 发布的是 `*AgentMessagePayload`，回放解码也是指针，值断言会静默丢掉答案（本轮测试就抓到了这个）。

### 7. 关停即收尾

ctx 取消 → gateway.Serve 返回 → 停止 sweep → `manager.Close` 关闭每个会话（捕获 memory、撤工具、收沙箱、停 harness）。这是 ADR-0011 记忆闭环在 daemon 上的落点。

## 非目标

- 不做 HTTP/SSE 面（架构里的 REST 面）、webhook 接入、ACP ingress。
- 不做跨重启的会话续接：路由 id 复用，但 harness 侧是**新进程**；连续性目前靠 memory + 每轮上下文装配，真正的 resume 需要持久化 `SessionRef` 并在首次接触时 `Resume`（driver 能力接口已有）。
- 不做多 agent 实例托管：一个 daemon 一个 definition。
- 不做配对审批 UI：code 走操作者日志，owner 用 `/pair`。

## 后果

- Phase 03 的主线在测试里跑通：fake channel 入站 → pipeline 会话 → 回答回到同一 channel；未配对身份被拒绝且操作者收到 pairing code；取消后 serve 干净退出并捕获 memory。
- `serve` 与 `run`/`tui` 共用同一条组合路径，能力面（上下文、记忆、工具、沙箱）自动一致。
- 待办：会话 resume、HTTP 面、审批按钮的飞书/th 平台细节、daemon 下的 dreaming 调度。
