# ADR-0024：环境即 driver —— 浏览器、SSH、Computer Use，以及原生修正案

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0003](./0003-compose-not-build.md)、[ADR-0009](./0009-environment-and-sandbox.md)、[ADR-0012](./0012-tool-plane.md)、[ADR-0022](./0022-codex-sandbox-policy.md)

## 背景

`environment/browser` 与 `environment/ssh` 已经实现并通过 conformance，但 `run`/`serve` 只打开本地文件系统：定义里没有办法声明浏览器或远端主机。Computer Use 没有入口，修正案（Amendment）也只有 `Policy.Apply` 这个孤立类型。

原则不变：**不造轮子，用 driver**。浏览器用 chromedp，SSH 用 x/crypto/ssh，Computer Use 用现成的 computer-use MCP server，修正案用 Codex 自己的字段。

## 决策

### 1. 定义声明环境，driver 负责构造

```yaml
environments:
  - kind: browser
    name: web
    browser: { visible: false }

  - kind: ssh
    name: prod
    ssh: { addr: bastion:22, user: deploy, key_file: ~/.ssh/id_ed25519, root: /srv/app }

  - kind: computer                 # preset：Playwright MCP
    name: computer
    computer: { headless: true }

  - kind: mcp                      # 任意外部 MCP server
    name: cloud
    mcp: { command: ["my-mcp-server"], env: { TOKEN: "..." } }
```

- `agent` 只做声明与校验（名字唯一、kind 必填、ssh 要 addr/user、mcp 要 command/endpoint），不 import 驱动。
- pipeline 的 `buildEnvironments` 是唯一把声明映射到具体包的地方。
- 本地工作区始终存在（前缀 `ws`），声明环境不能与之或其他环境重名；重名会让一个环境的工具被另一个静默遮蔽。

### 2. 工具面从"一个环境"变成"多个环境"

`startToolPlane` 打开每个环境会话、逐个 `BindTools` 进同一个 registry，然后由一个 MCP ingress 暴露。生命周期：先撤工具，再关会话，最后关环境（与 ADR-0012 相同顺序）。

浏览器工具前缀来自 `name`（`web__browser_navigate`），SSH 同理（`prod__ssh_exec`）。

### 3. Computer Use 是组合，不是实现

`kind: computer` 默认启动 Playwright MCP：

```
npx -y @playwright/mcp@latest --headless --output-dir <dir>
```

截图、坐标点击、输入、可访问性快照都由那个 server 提供；lipstick 只负责启动、注册工具、把工具交给 harness。同一机制适用于任何 computer-use / browser-use MCP server（`kind: mcp`）。

**不**在 lipstick 里手写 CDP 坐标点击：那是重复 Playwright 的工作，而且会立刻落后于它。

### 4. SSH 认证显式化

- `key_file` → `ssh.KeyAuth`；`known_hosts_file` 缺省 `~/.ssh/known_hosts`，文件不存在直接报错（绝不 `InsecureIgnoreHostKey`）。
- 不使用隐式 `SSH_AUTH_SOCK`：agent 的身份不应该依赖 daemon 的环境变量，那不是定义的一部分，也无法审计。

### 5. 修正案用 Codex 的原生字段

Codex 的审批请求已经携带 `proposedExecpolicyAmendment` / `proposedNetworkPolicyAmendment`，响应决策支持：

```json
{"acceptWithExecpolicyAmendment": {"execpolicy_amendment": ["git status"]}}
{"applyNetworkPolicyAmendment": {"network_policy_amendment": {"host": "...", "action": "allow"}}}
```

driver 的映射：

| lipstick 决策 | Codex 响应 |
| --- | --- |
| `allow_once` / `allow` | `accept` |
| `allow_session` + execpolicy 提案 | `acceptWithExecpolicyAmendment` |
| `allow_session` + network 提案 | `applyNetworkPolicyAmendment` |
| `allow_session` 无提案 | `acceptForSession` |
| `deny` / `cancel` | `decline` / `cancel` |

`allow_session` 的语义本来就是"记住这类操作"，而 Codex 已经把"记住什么"作为提案发过来了。**没有**新增 lipstick 侧的策略修正引擎。

## 非目标

- 不做桌面级 Computer Use（操作系统鼠标/键盘）：当前组合的是浏览器 computer use；桌面级需要 OS 驱动或专用 MCP server，走同一条 `kind: mcp` 路径即可，不在本轮。
- host/container 进程包装不接受运行时修正案：已启动的进程无法放宽策略，重新拉起属于会话重启策略，不是这次的范围。
- 不做 SSH agent 转发、端口转发、SFTP 子系统。
- 不自动安装 Chrome/npx：驱动缺失时启动即报错（`DetectChrome`/`exec` 错误），不静默降级。

## 后果

- 定义里声明 `browser`，harness 通过 MCP 就能看到 `web__browser_navigate` 等工具（测试用真实 chromedp + MCP SDK 验证）。
- 声明 `computer` 即获得 Playwright MCP 的 computer-use 工具集，零自研。
- SSH 只有显式配置才能到达；known_hosts 校验是强制的。
- Codex 的"总是允许"会真正写进引擎的策略缓存/规则，而不是 lipstick 自己记一笔。
