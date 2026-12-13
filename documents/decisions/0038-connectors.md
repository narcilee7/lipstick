# ADR-0038：连接器是定义里的身份，不是一条另附的 MCP

- 日期：2026-12-12
- 状态：accepted
- 关联：[竞品缺口对照](../research/2026-12-12-competitive-gaps.md) G1、[ADR-0030](./0030-credentials-and-apiversion.md)、[ADR-0027](./0027-policy-engine.md)、[ADR-0012](./0012-tool-plane.md)

## 背景

`${secret:name}` 能把一个字符串放进进程环境。这还不是「这个 Agent 签进了 GitHub」：系统没有名字，工具名对不上审批规则，删掉密钥之后会话仍可能带着已经展开的配置继续，调用 lipstick 自己的工具目录时也不问策略。

竞品里的连接器是四件事绑在一起：它是谁的系统、凭证从哪来、工具出现在同一张目录、后果叫得出名字。框架守这层绑定。具体的 server 用现成 MCP，不在这里重写。

## 决策

### 1. `connectors:` 是定义上的对象

```yaml
connectors:
  - name: github
    secret: github
    mcp:
      command: ["github-mcp"]
      env:
        GITHUB_TOKEN: ${secret:github}
```

- `name` 是身份，也是工具前缀。上游的 `create_issue` 在目录里叫 `github__create_issue`。
- `secret` 是凭证库里的名字，不是值，也不是 `${secret:…}` 字面量。它进入 digest。轮换值不改变身份；换成另一个名字会。
- 定义里必须在该连接器的 mcp `env` 或 `headers` 中出现精确的 `${secret:<name>}`。只声明、不注入，加载失败。
- 名字不得包含 `__`，不得与 `ws` 或其他环境/连接器的工具前缀相撞。

### 2. 启动时解析，缺失即拒绝

compose 在把连接器交给工具面之前 `Get` 这个 secret，并展开 env 与 headers。密钥不存在，会话不启动。`lipstick secrets rm` 就是收回：下一次启动签不进去。已经在跑的进程不追溯改写，它拿的是启动时的值。

### 3. 后果走同一个 broker

工具目录上有一个 guard。只有声明过的连接器前缀会进去。标题就是工具全名，所以已有的 `approval_policy` 前缀直接能写 `github__`。

- 规则能决定的，不打扰人。
- `ask` 且没有规则命中时，先发出 `approval_request`（同一条 host 总线，终端 / TUI / IM 已经在听），再阻塞到 `Resolve`。
- 拒绝变成工具调用的错误返回，模型看得见。允许与拒绝各写一条 `audit`（kind `connector`）。
- 工作区、浏览器等非连接器工具不经过这道 guard。

会话打开后为每个连接器写一条 `audit`：`bound`，detail 是 `name secret=<name>`，没有值。

## 非目标

- 不做 OAuth 授权码、刷新、按实例的同意屏。静态密钥是这条绑定能成立的凭证；刷新是下一步。
- 不内置邮件、日历、GitHub 的客户端。server 由定义里的 MCP 命令组合。
- 不把 guard 套到全部工具上。引擎自己的命令审批仍走 driver 那条回调。
- 不在运行中热撤销已展开的环境变量。收回作用于下一次启动。（修正：[ADR-0041](./0041-oauth-first-authorization.md) 之后，HTTP 连接器的 header 是逐请求解析的，收回对它在**下一次工具调用**生效；stdio 仍然服从"下一次启动"。）

## 后果

- 一份定义可以说「我有 GitHub」，并且这句话能被审批、被审计、被收回。
- 换 token 不产生新 agent。换连接的是哪个 secret，会产生。
- 个人 Agent 或领域 Agent 的第一份证明，是在这个对象上接一个现成 MCP server，而不是再写一个框架概念。
