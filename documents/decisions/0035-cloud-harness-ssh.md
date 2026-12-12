# ADR-0035：Cloud harness —— SSH 放置，协议不变

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0031](./0031-harness-placement.md)、[ADR-0012](./0012-tool-plane.md)、[ADR-0033](./0033-transcript-matrix.md)

## 背景

ADR-0031 实现了容器 placement，但对 `placement: ssh` 明确报错。真实需求是"引擎跑在云/远端主机上"：世界在远端，harness 却在本机。

## 决策

### 1. 用本地 ssh 客户端当进程传输

`sshWrapper` 把 harness 命令重写为：

```
ssh -T -o BatchMode=yes -o StrictHostKeyChecking=yes -i <key> user@host -- \
  'cd <remote-root> && env K=V <harness-by-name> <args...>'
```

- 引擎按**名字**寻址（与容器 placement 同理）：宿主绝对路径在远端不存在。
- 本地 ssh 进程就是 driver 看到的 harness 进程：stdin/stdout 直通，**所有 driver 与协议代码零改动**。
- 环境变量通过远端命令的 `env` 传递，不依赖 `AcceptEnv`。
- 已知主机强制校验（`StrictHostKeyChecking=yes` + `UserKnownHostsFile`），不提供"信任一切"开关。

### 2. 资源投影到远端

binder 计划里的文件（skills/knowledge/context/AGENTS.md/CLAUDE.md）通过同一个 SSH 配置写入远端根目录；本地投影仍保留用于审计与失败排查。

### 3. 明确的能力边界

远端 harness **无法访问本地 MCP ingress**（Unix socket 是本地的）。因此：

- tool plane 不启动，loss report 增加 `tool/lipstick [lossy]`："harness placement ssh runs the engine remotely; the MCP ingress is local-only"；
- memory 的**文件**物化/捕获跳过；但每轮上下文装配与 turn 记录仍在 lipstick 侧工作（提示词注入不依赖远端文件）；
- 声明环境（browser/mcp/computer）对远端 harness 不可达；SSH 环境本身已用于放置，不再重复绑定。

### 4. 与 sandbox 的关系

- 本地 sandbox（host/container）与 ssh placement 冲突 → 错误：本地包装无法约束远端进程。
- 引擎原生 sandbox（Codex `sandboxPolicy`）仍然有效：策略随 `turn/start` 到达远端引擎。

## 非目标

- **不**做远端工具桥接。下一步是 HTTP MCP ingress + `ssh -R` 反向隧道 + 带认证的远端配置；那需要 binder 的 HTTP MCP 放置（Claude/Pi 已验证格式，Codex 用 `url`），本轮不做。
- 不做远端 memory 文件、远端事件流、断线重连。
- 不做托管云沙箱 API（E2B/Daytona）；同一条 placement 概念可以接，但需要它们的进程传输。
- 不支持 SSH agent 隐式认证：身份必须来自定义的 key_file。

## 后果

- `placement: ssh` 从"明确报错"变成可用：agent 在远端主机上思考，工具目录暂时缺席且被如实报告。
- 这是 cloud harness 的第一段：执行位置可迁移，网络面还没有随之迁移。
- 后续步骤清晰：HTTP MCP ingress → 反向隧道 → 恢复工具面；然后再做托管沙箱 API。
