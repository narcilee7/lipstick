# ADR-0012：工具面闭环 —— 环境 → 工具目录 → MCP ingress

- 日期：2026-12-12
- 状态：accepted
- 关联：[愿景](../vision/vision-first.md)、[架构 v2](../archirecture/2026-12-12-v2.md) §9、[ADR-0006](./0006-driver-everything.md)、[ADR-0010](./0010-resource-projection.md)、[ADR-0011](./0011-turn-context-assembly.md)

## 背景

`environment`（能力源 + Placement）、`capability`（工具目录）、`gateway/mcp`（MCP ingress）三层都已完成并各自跑 conformance，但**没有任何一处被 `lipstick run` 引入**：

- `environment.BindTools` 能把文件系统/浏览器/SSH 工具注册进目录；
- `gateway/mcp` 能把目录以 MCP 暴露给 harness；
- 但 `run` 既不建目录，也不起 ingress，更不告诉 harness 去哪里连。

结果是 agent 有"身体"（工作区、沙箱策略模型）却没有"手脚"：它无法通过 lipstick 使用任何环境能力。这与 ADR-0010 批判过的"能力声明了却没有注入代码"是同一类错误，只是发生在更外层。

## 决策

### 1. 每次 run 一个工具面

```
filesystem.Open → environment.BindTools → capability.Registry
                                            │
                                   gateway/mcp.ServeListener
                                            │  unix socket (0600)
                                    lipstick mcp --stdio --upstream
                                            │  stdio MCP
                                         harness
```

组合放在 `apps/cli/tools.go`，不放进 host：host 是会话生命周期，工具面是产品装配。各层契约不变。

### 2. 传输：Unix socket + stdio 桥

几乎所有 harness 都支持 stdio MCP，几乎都不支持 Unix socket。因此：

- lipstick 在本地监听 Unix socket（owner-only 0600，本地优先、文件权限即访问控制）；
- harness 的 MCP 配置指向 `lipstick mcp --stdio --upstream <socket>`，由子进程把字节原样转给 socket。

桥里没有 MCP 代码：字节已经是 MCP。一个 live registry 可以同时服务多个引擎，而每个引擎只需要它已经理解的 stdio。

socket 放在临时目录而不是 state 目录：Unix socket 路径有 ~100 字节上限（macOS 104 / Linux 108），state 目录是用户可选的深路径；socket 是瞬态，durable 状态本来就在 stateDir。

### 3. 先 bind，再 spawn

`mcp.Listen` 与 `ServeListener` 拆开，listener 在 harness 启动前同步绑定。反过来的顺序会产生一个经典静默失败：harness 先连、报 "MCP server unavailable"，然后工具永远不存在——而所有能力声明看起来都正常。

### 4. MCP 放置是 Profile 数据，不是 driver 分支

沿用 ADR-0010 的模式：`Profile.MCPFile` 声明该引擎在何处读取 MCP server。

| 引擎 | 放置 | 说明 |
| --- | --- | --- |
| Claude Code | `.mcp.json`（工作区，0600） | 已确认的项目级配置 |
| Pi / Codex | `lossy` | 引擎在自身配置里声明 MCP，不在工作区；lipstick 如实报告"server 已启动但没有接上" |
| 任意引擎 + strict isolation | `emulated` | `--bare` 等开关会关闭 MCP 发现，写了也是死配置 |

没有工作区级 MCP 配置的引擎**不伪造配置文件**：能力缺失必须出现在 loss report 里，这是 ADR-0010 立下的规矩。为 Pi/Codex 增加配置适配器时，改 Profile 数据即可，不动 binder、不动 driver。

### 5. 生命周期与顺序

- 关闭时先撤销工具、再关环境：registry 不能在一个已关闭的世界之上继续广告工具。
- 关闭时删除 socket。
- `--dry-run` 只描述计划，不再写工作区（顺带修掉的既有缺陷：`describe` 的注释说"不碰任何东西"，但代码先 `binder.Write` 再 describe）。

### 6. 桥的结束语义

stdio 桥等待 **socket → stdout** 方向结束，而不是任一方向先结束。stdin EOF 只意味着 harness 不再发送，服务端可能还有最后一条响应；按第一个方向结束会丢响应（与 ADR-0011 修的 runwatch 丢事件是同一类错误，低一层）。

## 非目标

- 不做工具编排：工具面的顺序、选择、组合仍由 harness 决定。
- 不改写工具 schema：schema 是模型读到的契约。
- 不为 Codex/Pi 猜测私有配置格式：先如实报 lossy，等拿到可验证的配置契约再接。
- 不做远端工具面（`serve` 的多租户 ingress 属于 Phase 03）。

## 后果

- Claude 上 MCP 工具已经真正可用；Pi/Codex 上 loss report 会明确说"工具未接上"，不再有"看起来支持"的假象。
- `context` 之外的第二个智能可达面（工具）进入主链路；每轮上下文（ADR-0011）与工具面现在共享同一套 run 生命周期。
- 工具面测试覆盖到协议级：测试用真实 MCP SDK 客户端经 Unix socket 列出并调用 `ws__fs_write`，再断言文件真的落在工作区。
- 待办：Codex/Pi 的 MCP 配置适配器（需要真实配置契约与 transcript 验证）；definition 层的 `tools/` 资源加载；daemon 共享 ingress。

## 修正：引擎侧的 MCP 工具名不是我们的工具名（2026-12-12）

工具面把 lipstick 的工具交给一个叫 `lipstick` 的 MCP server，于是 Claude Code 那边看到的是 `mcp__lipstick__ws__fs_read`、`mcp__lipstick__github__create_issue`——这是引擎的命名法，不是这张目录的。审批规则、审计、连接器前缀写的是 `ws__fs_read` / `github__create_issue`。

因此 Claude 驱动在把 `tool_use` 映射成 `tool_call` 时**归一化**名字：只剥掉 `mcp__lipstick__` 前缀。用户自己在引擎里配的其他 MCP server（`mcp__web-reader__webReader`）保留原名，因为把它当成我们的工具，会让一条审批规则看起来覆盖了它其实没覆盖的动作。这条有测试（`TestToolNamesAreCanonical`）。

同一类修正：`tool_result` 的 `is_error` 必须映射成 `tool_call` failed（否则回放把失败显示成成功），结果取文本而不是把 content 再 marshal 成 JSON（否则日志里是带引号的 `"       4 /tmp/x"`）。
