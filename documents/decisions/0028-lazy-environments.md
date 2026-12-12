# ADR-0028：环境按需启动 —— Open 不等于占用资源

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0009](./0009-environment-and-sandbox.md)、[ADR-0024](./0024-environments-and-amendment.md)

## 背景

工具面在会话启动时为每个声明的环境调用 `Open`：

- `environment/browser` 的 `Open` 直接启动 Chrome；
- `environment/ssh` 的 `Open` 直接拨号并 `mkdir` 远端目录。

后果是能力与可用性耦合：浏览器没装、堡垒机不可达，整个会话就起不来——即使这一轮只需要读写本地文件。代价也真实：serve 的每个 conversation 都会拉起一个 Chrome。

## 决策

### 1. Open 只建立会话，不占用重资源

驱动把重操作推迟到第一次真正使用时：

| 驱动 | Open 做什么 | 首次使用做什么 |
| --- | --- | --- |
| browser | 建临时目录、返回 session | 探测 Chrome（或连 CDP）、分配上下文、打开 about:blank |
| ssh | 校验配置、算 root、返回 session | 拨号、known_hosts 校验、`mkdir -p` 远端根 |

实现上就是 session 内的 `ensureStarted/ensure`：错误被缓存（browser）或在下次重试（ssh），工具调用把失败作为 **in-band 结果** 返回，而不是让会话创建失败。

### 2. 工具集仍然在启动时注册

`tools/list` 必须在会话建立时就有稳定的工具清单。所以注册不依赖活会话：browser/ssh 的 `RegisterTools` 只登记 schema 与 handler，handler 内部才触发启动。harness 看到的是"工具存在"；调用失败时它拿到的是可读错误，可以自己决定换路。

### 3. MCP 环境例外：连接即发现

`kind: mcp` / `computer` 需要连上 server 才能 `tools/list`，因此仍在绑定时建立连接。这不是疏忽：没有连接就没有 schema，伪造一份 schema 是另一种能力谎言。

### 4. Placement 的现状

`Environment.Placement()` 仍然是**提示**，不移动 harness：

- `local`（browser/filesystem）：进程内工具，按需启动；
- `ssh`：工具桥接到远端，harness 仍在本地；远端失败只影响该环境的调用；
- `remote`（http MCP）：按需连接（发现需要），失败隔离到工具层。

真正的"把 harness 调度到远端/容器"需要 Placement 驱动的 RuntimeBackend，尚未实现；本 ADR 只保证：**声明一个环境不会因为它的重资源未就绪而拖垮会话**。

## 非目标

- 不做环境的空闲回收（浏览器开一次后保持到会话结束）。
- 不做工具级的 `tools/list_changed` 动态增量（连接建立后工具集稳定）。
- 不改变 MCP 的发现时机。

## 后果

- `lipstick run` 在一台没有 Chrome 的机器上仍可完成纯文件任务；浏览器工具调用返回 `browser unavailable`。
- 堡垒机暂时不可达时，会话照常启动，`ssh_exec` 返回连接错误；恢复后下一次调用会重试（ssh 不缓存拨号失败）。
- serve 的多会话成本从"每会话一个 Chrome"降到"用到浏览器才启动"。
- 测试：browser/ssh 各自断言 `Open` 不触发重操作，且绑定工具不需要活会话。
