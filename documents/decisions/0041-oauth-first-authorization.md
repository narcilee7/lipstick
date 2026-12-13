# ADR-0041：首次 OAuth 授权是 `connectors login`，刷新早就在凭证层

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0040](./0040-connector-presets.md)、[ADR-0038](./0038-connectors.md)、[ADR-0030](./0030-credentials-and-apiversion.md)、[ADR-0012](./0012-tool-plane.md)

## 背景

ADR-0038 说"静态密钥是这条绑定能成立的凭证；刷新是下一步"。ADR-0040 把预设目录做出来之后，这句话的具体代价露出来了：9 个已知系统里有 4 个（Notion、Figma、Sentry、Jira/Confluence）只能靠 `npx` 在本机起一个 server，因为它们**托管端点只接受交互式授权**。本机依赖不是偏好问题，是能力缺失。

同时，缺的不是刷新：`credential.WithOAuth` 早就会把 `{access_token, refresh_token, token_url}` 这类值在注入前自动续期。缺的是**第一次授权**——没人拿过 refresh token。

调研结论（2026-12-12 实测，直接用 `curl` 打各自端点）：

| 端点 | 保护资源元数据（RFC 9728） | 授权服务器元数据（RFC 8414） | 动态注册（RFC 7591） | PKCE |
| --- | --- | --- | --- | --- |
| `mcp.notion.com/mcp` | 有 | 有 | 有 | S256 |
| `mcp.figma.com/mcp` | 有（AS 在 `api.figma.com`） | 有 | 有 | S256 |
| `mcp.sentry.dev/mcp` | 无（自己是 AS） | 有 | 有 | S256 |
| `mcp.atlassian.com/v1/mcp` | 无（自己是 AS） | 有 | 有 | S256 |
| `mcp.linear.app/mcp` | 有 | 有 | 有 | S256 |

也就是说：**MCP 生态已经把 OAuth 的形状标准化了**，包括动态注册。逐家写一张表是没必要的。

实现完成后，`login.Discover` 对这四个 OAuth 端点又跑了一遍实测（只读的 `GET`）：全部返回 S256 + `registration_endpoint`。**没有**对生产提供商发起动态注册——那会在别人的系统里留下垃圾客户端，验证的边界就画在这里。

## 决策

### 1. 分两步，各自的边界清楚

- **首次授权**：`lipstick connectors login <type>`（本 ADR）。
- **之后每次注入**：`credential.WithOAuth`，已经存在，不动。

`login` 的产物就是 `WithOAuth` 能识别的那种值，所以"签一次，之后自动续期"不需要第三套机制。

### 2. 发现按规范走，不做 per-provider 表

```
GET <endpoint>/.well-known/oauth-protected-resource[/<path>]   → authorization_servers[0]
  （没有就退回：授权服务器 = endpoint 的 origin——Sentry、Atlassian 的形状）
GET <as>/.well-known/oauth-authorization-server[/<path>]        → authorization/token/registration
```

`connector/login.Discover` 把两条链路都实现了，并在失败时把试过的 URL 全部列进错误里。新增一个提供商不需要改代码，只要它的端点符合规范。

### 3. 动态注册，不随二进制发 client id

MCP 的授权模型要求客户端用 RFC 7591 自己注册（`loopback` 重定向 + `token_endpoint_auth_method: none`）。发一个 lipstick 自己的 client id 意味着假装自己是各家批准过的应用。

`--client-id` / `--client-secret` 保留给两种情况：服务器没有注册端点，以及有人手工注册过应用。

### 4. PKCE S256 是硬要求，loopback 是唯一重定向

- 服务器没声明 `S256` 就拒绝开跑（`plain` 不是可接受的回退）。
- 回调监听 `127.0.0.1:<随机端口>/callback`（RFC 8252）。端口先绑、后注册，所以注册的重定向地址永远和实际监听一致。
- `state` 用常量时间比较；不匹配就失败。

### 5. 失败的登录不留下凭证

凭证只在最后一步写入。半途失败留下一个"看起来像签好了"的值，比没有更糟：doctor 会绿，第一次工具调用才 401。

### 6. 没有 refresh token 时说实话

有的服务器只发 access token。这时存明文 token（`WithOAuth` 原样注入），并明确告诉用户：到期时间是多少、到期后要重新登录。doctor 也会把这种状态标成"oauth, but the stored credential does not refresh"。

### 7. token 按请求取，长会话自己续期

"签一次、之后自动续期"要成立，光有刷新还不够：**取 token 的时刻**决定了它会不会中途失效。

- stdio server（slack、brave-search）在启动时得到一个环境，进程活多久就用多久——那里没有可续的东西，认证也就没有 TTL 问题。
- HTTP server 的 header 由 `capability/mcpclient` 的 `headerRoundTripper` 在**每个请求**上解析（`ServerConfig.HeadersFunc` / `ToolSource.HeadersFunc`），解析会走 `credential.WithOAuth`，于是"token 快过期了"就在下一个工具调用前被换掉，不需要重连、不需要重开会话。

失败要能读懂：解析失败时请求**不发出**，错误里带上修复命令（`run \`lipstick connectors login notion\``）。这比一个没有上下文的 401 好得多——模型看得见"登录过期了"，人也知道下一步做什么。

两个跟着来的后果，都写在这里而不是让人自己发现：

- **收回立即生效**（HTTP 连接器）。`lipstick secrets rm notion` 之后，同一个会话的下一次工具调用就失败。ADR-0038 说"已经在跑的进程不追溯改写"，那对 stdio 仍然成立（环境在 spawn 时固定），对 HTTP 不再是描述。这是收紧，不是放松：撤销凭证不该等下一次重启。
- **每次工具调用读一次凭证库**：文件后端是一次读 + 解析，keyring 后端是一次 OS 调用（毫秒级）。用正确性换这点开销是划算的；要优化也应该优化在 `credential` 里加缓存，而不是在这里把刷新挪回会话开始。

### 8. `--no-browser`：没有浏览器的机器也能签

打印 URL，从 stdin 读回重定向 URL（或裸 code）。这是 SSH、容器、常驻 daemon 的路径，也是唯一能不依赖"人就在这台机器前面"的方式。

### 9. 预设上新增 `Auth` 与 `Scopes`

```go
type Preset struct {
    Auth   AuthKind // AuthToken（粘一次）| AuthOAuth（login，自动续期）
    Scopes []string // 只发显式请求；不把所有 advertised scope 都要一遍
}
```

有测试强制：`AuthOAuth` 的预设必须是 **http 托管端点**（对一台本机自己刚拉起的进程做交互式登录，登的不是主人的账号），且不要求本机任何二进制。

### 10. `connectors status` 回答问题，不替人做决定

`lipstick connectors status` 比较**声明**与**凭证库**，说清四件事：没签、静态 token、可续期（还有多久）、已过期（下一次调用会续）。输出里没有的、也不该有的是"刷新会不会成功"——那是只有提供商能回答的问题，把它放进 status 会让一条查看命令偶尔因为网络而失败。

- 表里 unsigned 那一行后面直接跟命令（`lipstick connectors login notion` / `lipstick secrets set gh`），因为"未登录"不是信息，诊断加修复才是。
- 退出码 0：status 是报告，`doctor` 是闸门。会失败的报告最后都会被 `|| true` 包起来，然后没人读。
- `--json` 给脚本用。状态判断本身在 `connector.Describe`（纯函数，传 `now`），所以四种状态的区分有测试而不是靠肉眼。

## 非目标

- **不做身份提供商登录 UI**：浏览器里那张同意屏是提供商自己的，lipstick 不代理、不渲染、不存密码。
- **不做 client credentials 模式**：那是服务对服务的凭证，不是"主人签进自己的账号"。
- **不做定时器**：没有后台协程按 TTL 去刷 token。刷新的触发点是"下一次真正要用它"，因为那是唯一能确定"需要新 token"的时刻——空闲会话不该产生网络请求。
- **不做 scope 自动最小化**：默认不发 `scope`，由服务器给默认值；`--scope` 用于明确要更小或更大的范围。

## 后果

- Notion、Figma、Sentry、Jira/Confluence 从"要装 Node 并跑本地 server"变成"托管端点 + `login` 一次"。目录里只剩 Slack 与 Brave Search 需要本地运行时（它们没有托管 MCP server）。
- `connectors list` 多了 `AUTH` 列；`show` 对 OAuth 预设指向 `login` 而不是 `secrets set`；`doctor` 区分"可续期"与"会静默过期"。
- 会话内续期不再是一个"已知边界"：token 在每次 MCP 请求上重新解析，长会话跨 TTL 也不会掉线。
- 凭证形状扩展了 `client_id` / `client_secret`（公开客户端刷新也要带 id；Figma 的服务器只声明 `client_secret_basic|post`，DCR 可能发 secret）。刷新请求因此带上了它们——以前不带，对公开客户端是 400。
- 授权流程对测试完全开放：HTTP client、时钟、浏览器、粘贴输入都可注入。整套流程有一个假的授权服务器在测（`connector/login/login_test.go`），不碰网络、不碰人。

## 测试

| 不变量 | 位置 |
| --- | --- |
| 完整流程：发现 → 注册 → 授权 → 交换 → 存盘 | `connector/login/login_test.go` |
| 存的值得能被子刷新，且刷新时带 client_id | 同上（用假 AS 的 `/token` 断言） |
| 没有 refresh token 时存明文值并如实返回 `Refreshable=false` | 同上 |
| 交换被拒时不写凭证 | 同上 |
| 粘贴重定向（无浏览器）路径 | 同上 |
| 无元数据 / 只有 `plain` PKCE 的服务器被拒，且错误列出试过的 URL | 同上 |
| `state` 不匹配被拒 | 同上 |
| OAuth 预设必须是托管 http、无本机依赖 | `connector/preset_test.go` |
| 四种凭证状态互不混淆；unsigned 的修复命令按 auth 类型不同 | `connector/status_test.go` |
| `status` 不因未登录而失败；`--json` 可解析；oauth 预设 + 明文 token 被点名 | `apps/cli/connectors_test.go` |
| 契约包的传递依赖也必须是纯的（`connector` 不许经由 `credential` 摸到 keyring） | `internal/archtest` |
| `login` 拒绝静态 token 预设；`show`/`list`/`doctor` 按 auth 类型给不同指引 | `apps/cli/connectors_test.go` |
| 目录的 secret 仍走 compose 的解析与收回 | `compose/connectors_test.go` |
| HTTP header 每个请求重新解析（轮换生效，不重连） | `capability/mcpclient/headers_test.go`、`compose/connectors_test.go` |
| 解析失败时请求不发出，错误带修复命令 | 同上 |
| 真实 SDK 两端：token 轮换后同一连接继续可用（不重连） | `capability/mcpclient/renewal_test.go` |
| 固定 header 在轮换后**确实**失效（否则上一个测试证明不了什么） | 同上 |
| 一个会话内连续两次过期、两次自动续期（compose 的真实接线） | `compose/connectors_test.go` |
| stdio 的 header 在绑定期解析一次（进程环境不可变） | `compose/connectors_test.go` |
