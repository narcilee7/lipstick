# ADR-0040：连接器预设是目录，不是第二条实现路径

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0038](./0038-connectors.md)、[ADR-0030](./0030-credentials-and-apiversion.md)、[ADR-0027](./0027-policy-engine.md)、[ADR-0033](./0033-transcript-matrix.md)（同样的"用真实产物验证"纪律）

## 背景

[ADR-0038](./0038-connectors.md) 让"我签进了 GitHub"成为定义上的对象：名字、凭证名、MCP server、会走同一个审批 broker、可被审计、可被收回。这些都对，但接一个系统要手抄六行：

```yaml
connectors:
  - name: github
    secret: github
    mcp:
      command: ["github-mcp"]
      env:
        GITHUB_TOKEN: ${secret:github}
```

这六行里每一格都要准确：server 怎么启动、哪个变量或哪个 header 带 token、`Bearer ` 前缀算不算值的一部分、版本钉在哪。抄错的表现不是加载失败，而是会话里工具莫名消失或第一次调用 401。而且它是最该跟着上游演进的部分——上游换启动方式，每份定义都要跟着改，而没有人会去改。

ADR-0038 的非目标是"不内置 GitHub 的客户端"。那条守住了：预设仍然只是一个 MCP server 的启动描述。它没说的是，**描述本身**值得有一份受测试的、钉住版本的、可被 `list` 出来的目录。

## 决策

### 1. `type:` 是预设名，与 `mcp:` 互斥

```yaml
connectors:
  - name: github
    type: github
    secret: github
```

- 两种写法产出同一个 `agent.MCPEnvironment`；`type` 只是省掉抄写，不是第二条通路。
- 同时写 `type` 和 `mcp` 是自相矛盾的声明，加载失败（"declare either type or mcp, not both"）。
- `name` 仍然必填且仍是身份：它决定工具前缀、审批规则能写的字符串、审计记录里的 `secret=<name>`。预设不替它取名。

### 2. `connector` 包只描述，不执行

新包 `connector/` 是纯契约包（只有标准库，无网络，不起进程），与 `harness` 的驱动、`sandbox` 的策略同构：

```go
type Preset struct {
    Name, Title, Summary string
    Transport            string   // "stdio" | "http"
    Command    []string           // stdio：已钉版本的 argv
    Endpoint   string             // http
    SecretEnv  string             // stdio：注入到哪个环境变量
    SecretHeader, SecretPrefix string // http：注入到哪个 header，前缀是什么
    Needs      string             // 启动它需要 PATH 上的什么（npx / docker）
    Setup, Note string            // token 从哪来，以及该知道的坑
}
```

`connector.Expand` 产出的是 `${secret:<connector 的 secret>}` **引用**，不是值。于是：

- 展开是纯函数，可测、无副作用；
- 值仍然只在 compose 里 `ResolveMap` 时出现一次，进不了 digest、日志、审计；
- 换 token 的值不产生新 agent；换 `secret` 名字才会（与 ADR-0038 一致）。

### 3. 目录有诚实的一半

`connector.Missing()` 列出**已知但今天签不进去**的系统，并给出原因与文档地址：

| 系统 | 为什么不是预设 |
| --- | --- |
| Google Drive | 凭证是文件（server 自己刷新 token），注入点会变成 agent 可读的路径 |
| PostgreSQL | 连接串是 argv；argv 在 `ps` 里对全机可见，lipstick 只往 env/header 注入 |

> Sentry 与 Jira/Confluence 曾经也在这张表里（理由是"只支持 OAuth"）。[ADR-0041](./0041-oauth-first-authorization.md) 补上首次授权之后，它们成了托管 OAuth 预设。

静默缺席看起来像遗漏，说明理由才是边界。`lipstick connectors list` 两半都打印。

### 4. 版本钉死，失败在加载期

- npm 包的版本钉在预设里（`@notionhq/notion-mcp-server@2.6.2`），有测试断言每个 `npx` 包都带 `@x.y.z`。浮动版本是"某个周二突然不工作"的同义词。
- 未知 `type` 在 `agentfile.Load` 就失败，错误里带已知类型：定义读进来的时候就发现，而不是第一次工具调用的时候。
- composition 是第二道闸：在 Go 里构造（不过 agentfile）的 definition 也绕不过 `connector.Expand`。

### 5. 默认端点优先，本地运行时是被迫的

顺序是硬规定，且有测试（`TestHostedEndpointsArePreferredAndContainersAreNot`）：

1. **提供商自己的托管端点**，只要它接受静态 token（github、linear、stripe）；
2. 否则**本地 package runner 拉起的 server**（notion、figma、slack、brave-search 用 `npx`）。

**容器运行时永远不做默认**。镜像拉取加一个 daemon，是每次会话都在交的税；想要全本地的用户手写 `mcp:` 就行（GitHub 的 `Note` 里给出了等价命令）。

一个预设如果绕开托管端点落在地上，必须解释为什么：`Hosted` 字段记下那个端点，`Note` 里写清它是 OAuth 登录（`connectors show` 会把两者都打印出来）。否则 `npx -y @notionhq/notion-mcp-server@2.6.2` 看起来是随便选的。

> 落地本地的预设现在只剩 Slack 和 Brave Search——它们没有托管 MCP server。Notion、Figma、Sentry、Jira 曾经也不是（托管端点要求交互式授权），[ADR-0041](./0041-oauth-first-authorization.md) 做了首次授权之后它们回到了托管。

### 6. 预设不引入"配置语言"

预设不接受额外参数。需要非 secret 参数（比如 Slack 的 team id、自定义 endpoint）的系统，就写显式 `mcp:` 块。**预设是抄写快捷键，不是配置系统**——一旦它能表达任意配置，它就要有 schema、合并规则和优先级，那是另一个 ADR。

### 7. 就绪检查属于 doctor，不属于第一次工具调用

`lipstick doctor` 现在会：解析每个预设、检查 `Needs` 在不在 PATH 上、检查 `secret` 在不在凭证库。

这里有一个真实的坑，写在这里免得再踩：doctor 原来靠正则扫定义的 JSON 找 `${secret:…}`。预设连接器的引用在目录里、不在 YAML 里，所以它一个都扫不到——如果只加了预设而不动 doctor，缺 token 的会话会被报告为"secrets: ok"。doctor 因此改成直接问声明（`connector.Secret`），并有回归测试（`TestDoctorChecksPresetConnectors`）。

### 8. 加一个预设的门槛

新增一条预设有成本上限：**必须比手写更省事，否则不该存在**。具体就是三条：

1. 上游有一个真实的 MCP server，且用静态 token 就能签进去；
2. 启动方式与注入点能在上游文档里核对（argv / 变量名 / header / 前缀）；
3. 能钉版本。

只有名字好听、启动方式靠猜的系统不入目录。

## 当前目录（第一批）

| type | transport | 启动 | 注入点 | 托管备选 |
| --- | --- | --- | --- | --- |
| `github` | http | `https://api.githubcopilot.com/mcp/` | header `Authorization: Bearer` | 就是它自己 |
| `notion` | http | `https://mcp.notion.com/mcp` | header `Authorization: Bearer`（oauth） | 就是它自己 |
| `linear` | http | `https://mcp.linear.app/mcp` | header `Authorization: Bearer` | 就是它自己 |
| `stripe` | http | `https://mcp.stripe.com` | header `Authorization: Bearer` | 就是它自己 |
| `slack` | stdio | `npx -y slack-mcp-server@1.3.0 --transport stdio` | env `SLACK_MCP_XOXP_TOKEN` | 无托管 server |
| `figma` | http | `https://mcp.figma.com/mcp` | header `Authorization: Bearer`（oauth） | 就是它自己 |
| `sentry` | http | `https://mcp.sentry.dev/mcp` | header `Authorization: Bearer`（oauth） | 就是它自己 |
| `atlassian` | http | `https://mcp.atlassian.com/v1/mcp` | header `Authorization: Bearer`（oauth） | 就是它自己 |
| `brave-search` | stdio | `npx -y @brave/brave-search-mcp-server@2.2.0 --transport stdio` | env `BRAVE_API_KEY` | 无托管 server |

9 个预设里 7 个不需要本机任何东西——3 个静态 token（github、linear、stripe）、4 个 OAuth（notion、figma、sentry、atlassian）；2 个拉本地 npm server（slack、brave-search）。没有一个是容器。

GitHub 默认走托管端点（少一个 docker 依赖），`connectors show github` 里给出本地容器的等价命令。

## 非目标

- **OAuth 的首次授权最初不在范围**（"静态密钥是这条绑定能成立的凭证"）。这条由 [ADR-0041](./0041-oauth-first-authorization.md) 取代：刷新早就在 `credential.WithOAuth` 里，首次授权现在在 `lipstick connectors login` 里。ADR-0038 的"凭证是名字不是值"没有变。
- **不内置任何系统的客户端**：预设钉的是别人维护的 MCP server。
- **不做运行时版本漂移感知**：`doctor` 检查前提存在，不检查 npx 缓存里跑的是不是钉住的版本（npm 自己保证）。升级预设是发版行为。
- **不给用户定义的预设**：`connector` 目录随二进制走。想复用团队内部 server 的，用显式 `mcp:` 块——那份写法本来就支持。

## 后果

- 接一个已知系统是 3 行 YAML 加一次 `lipstick secrets set`，代价从"抄 6 行并祈祷"降到"选一个名字"。
- `type` 参与 digest（它是身份的一部分），但预设内部升版本**不**改变 agent 身份：digest 只看声明，不看展开结果。这让"框架升级"和"我的 agent 变了"保持可区分。
- `type:` 与 `mcp:` 的表达力差异是刻意的：想要精确控制就写完整块，想要快就用目录。二者产出的 binding、审批、审计、收回路径完全相同。
- 目录是产品的一部分：`lipstick connectors list|show` 让"我能签进哪些系统"可发现，"为什么签不进 Sentry"有答案。

## 测试

| 不变量 | 位置 |
| --- | --- |
| 每条预设可启动（transport/command/endpoint/注入点/Needs/Setup 的自洽） | `connector/preset_test.go` |
| 每个 `npx` 包都钉版本 | 同上 |
| 默认优先托管端点；http 预设不要求本机；无预设默认拉起容器；oauth 预设必须托管 | 同上 |
| 展开只产出引用、绝不产出值 | 同上、`compose/connectors_test.go` |
| 未知 type 在加载期失败且错误可操作 | `agent/definition_test.go`、`connector/preset_test.go` |
| `type` + `mcp` 同时出现被拒 | `agent/definition_test.go` |
| 预设连接器的 secret 仍走 compose 的解析与收回 | `compose/connectors_test.go` |
| doctor 能看见目录里的 secret 与前提 | `apps/cli/connectors_test.go` |
| 目录不撒谎：not-ready 条目有条目、有理由、有文档 | `connector/preset_test.go` |
| `connector` 包保持零第三方依赖 | `internal/archtest` |
