# ADR-0027：PolicyEngine —— 一个决策点，三种表面

- 日期：2026-12-12
- 状态：accepted
- 关联：[架构 v2](../../archirecture/2026-12-12-v2.md) §7、[ADR-0009](./0009-environment-and-sandbox.md)、[ADR-0017](./0017-serve.md)、[ADR-0022](./0022-codex-sandbox-policy.md)

## 背景

"审批"在三个地方各写了一遍：

- 终端 `render.go` 按 `approvals: allow/deny/ask` 自己决定要不要问；
- Gateway 把 `approval_request` 推到 IM，用按钮/文本语法收回决策；
- 驱动层有各自的 `ApprovalHandler`，但 **compose 从来没把 handler 传给 driver**——Codex 的审批实际是自动 decline 的，终端/TUI/gateway 的审批面板因此几乎永远等不到请求。

ADR-0009 承诺的 PolicyEngine 不存在：没有规则层，没有单一决策入口，也没有"批准后的后果"这一等输出。

## 决策

### 1. `policy` 包：确定性决策，不阻塞

```go
type Engine struct {
    Mode  Mode                 // ask | allow | deny
    Rules []Rule               // Tool / TitlePrefix → decision
    Escalate func(ctx, Request) protocol.ApprovalDecision
}
```

决策顺序（与架构 §7 一致）：

```
deny 规则 → allow 规则 → mode → 人工升级 → 默认 deny
```

- **deny 先于 allow**：allowlist 不能放宽 blocklist。
- 规则只做前缀匹配（命令/工具标题），不做正则：不可读的策略等于不可审计。
- 没有升级通道时返回 deny：沉默不是同意。
- 引擎本身不阻塞；阻塞发生在注入的 `Escalate` 里。

### 2. 一个 Broker，所有表面共用

- `host.Config.Approvals *Broker` 允许注入；compose 创建一个 broker，同时交给
  driver 的 handler 和 `Session.Resolve`。
- 升级实现就是 `broker.Handler(ctx, payload)`：driver 已经发布了 `approval_request`
  事件，UI（终端/TUI/IM/HTTP）从事件里看到请求，用户作答后 `Resolve`，broker 唤醒 handler。
- 因此**终端/TUI/gateway 不再各自判断策略**：它们只是升级通道；自动放行/拒绝由引擎完成。

### 3. 定义里的规则

```yaml
approvals: ask          # ask | allow | deny（既有字段，语义不变）
approval_policy:
  allow:
    - "git status"
    - "make test"
  deny:
    - "rm -rf"
```

- 规则进入 `Definition.Digest()`：同一会话不能有两个不同的审批边界。
- 规则匹配 `protocol.ApprovalRequestPayload.Title`（codex 的命令行、工具调用的标题）。
- 空条目拒绝：一个空字符串前缀会匹配一切，这是策略文件里最容易犯的静默提权。

### 4. 自动决策与"闪一下"

驱动在 handler 之前就发布了 `approval_request`（wire 顺序需要）。当引擎立即放行时，
`approval_resolved` 紧随其后。终端因此做了一个最多 150ms 的短窗等待：如果匹配的
resolution 先到，就不打扰人；窗口内到达的其他事件照常渲染。

这不是策略逻辑，是呈现层对"请求+即时裁决"这对事件的折叠。

### 5. 修正案仍在 driver

`allow_session` 在 Codex 上映射到引擎原生的 `acceptWithExecpolicyAmendment` /
`applyNetworkPolicyAmendment`（ADR-0022）。PolicyEngine 只产出决策；"决策如何变成
引擎的持久规则"归 driver，因为只有它知道对方的字段。

## 非目标

- 不做组织级策略服务（远程下发的 managed requirements）；定义级规则 + 未来 Binding 配置可承载。
- 不做正则/表达式策略语言。
- 不做 host/container 运行时的沙箱放宽：已启动进程无法修改策略，需要重启策略，属于后续。
- 不改 gateway 的超时语义：超时仍由 gateway sweep 自动 decline。

## 后果

- Codex 的审批第一次真正连通：驱动拿到 handler → 引擎决策 → 需要时经 broker 问人。
- 终端、TUI、IM、HTTP 共享同一套决策；新增表面只实现"怎么问人"。
- 规则在 `--dry-run` 之外没有独立预览；后续可在 projection 里列出规则。
- 测试覆盖：规则优先级、mode、升级缺失、空规则不匹配、终端提示解析。
