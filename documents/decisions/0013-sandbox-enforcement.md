# ADR-0013：把沙箱接进 run —— 后果控制从"记录"变成"强制"

- 日期：2026-12-12
- 状态：accepted
- 关联：[架构 v2](../../archirecture/2026-12-12-v2.md) §9.2、[ADR-0009](./0009-environment-and-sandbox.md)、[ADR-0010](./0010-resource-projection.md)、[ADR-0012](./0012-tool-plane.md)

## 背景

`sandbox` 包已经完整：策略模型（filesystem/network/enforcement）、`Policy.Canonical`、Codex/Claude 翻译器、Seatbelt/bwrap 后端、共享 conformance。但它和 `run` 没有任何关系：

- `Definition` 里没有 sandbox 字段，用户无法声明；
- `host`/driver 的进程启动路径没有包装钩子，后端无处生效；
- 于是"后果可控"只剩下 terminal 里的审批——审批决定"是否允许执行"，却没有任何东西决定"执行了能碰到什么"。

这是与 ADR-0010/0012 同一类缺陷：契约造好了，主链路没接线。

## 决策

### 1. sandbox 是 definition 的一部分

```yaml
sandbox:
  filesystem: read-only | workspace-write | full-access
  network: off | allowlist | on
  allowlist: ["localhost:8080"]
  enforcement: host | harness
```

- 缺省（无 `sandbox:` 块）= 引擎自己的行为，lipstick 不包装。
- 出现即表示"按这个策略强制"，**不接受静默降级**。
- 策略进入 `Definition.Digest()`：两个隔离级别不同的会话不能有相同身份。

### 2. enforcement 走进程包装，而不是让 driver 认识沙箱

```
Definition.Sandbox → resolveSandbox → sandbox/host.Backend.Wrap
        → harness.ProcessWrapper → RuntimeSpec.Wrap
        → internal/process.Spec.Wrap → 子进程
```

driver 只多做一件事：把 `spec.Wrap` 交给 `process.Start`。它不知道 Seatbelt、bwrap 或容器存在，符合 ADR-0006"一切可变外部依赖 driver 化"的反向要求：沙箱也不该反向污染 driver。

`Start` 在 `exec.Command` 之后、`StartCmd` 之前调用 wrapper；cleanup 在进程退出（含启动失败）后执行，保证临时 profile 不泄漏。

### 3. 拒绝在未强制的情况下运行

- 请求 `enforcement: host` 但本机没有 `sandbox-exec` / `bwrap`（含 Windows）→ 报错退出，不退化成无沙箱。
- 请求 `enforcement: harness` 而该引擎的原生沙箱翻译尚未验证 → 报错并指路 `enforcement: host`。

理由与 ADR-0010 一致：能力声明要么是真的，要么明说没有。一个"以为被隔离、实际没有"的 agent 比一个明确拒绝启动的 agent 危险得多。

### 4. 强制粒度是 runtime，不是 session

Pi/Codex 一个进程服务多个 session，进程级包装无法按会话变化；Claude 每会话一个进程。因此本轮明确：

- host enforcement = 每次 runtime 启动时施加，适合 `run`（一进程一会话）；
- 真正的会话级差异留给 harness-internal 翻译（Codex `turn/start.sandboxPolicy`），待真实配置契约验证后再接。

这条写进 `RuntimeSpec.Wrap` 的注释，避免后来者误以为可以按会话切换。

### 5. 工作区在临时目录时关闭 temp scratch

后端默认允许 temp 写（编译器/工具需要 scratch）。但如果工作区本身位于系统临时目录，这条允许会把整个工作区放进去，`read-only` 名存实亡（macOS 上尤其容易，因为 `/var/folders` 就是 temp）。

因此 `resolveSandbox` 检测工作区是否位于 temp 下；是则设置 `NoTemp`，策略恢复字面含义。

### 6. 可观测

run 在 stderr 打印一行生效策略与执行者：

```
sandbox: workspace-write filesystem, off network, enforced by seatbelt
```

用户不需要猜自己的沙箱有没有生效。

## 非目标

- 不做 harness-native 翻译注入本轮：需要各引擎真实配置 schema 与 transcript 验证，猜测比缺失更糟。
- 不做 container / microVM / 云沙箱后端接线（后端契约与 `Snapshotter` 已留）。
- 不做域名级 egress 代理：Seatbelt 只接受 localhost/wildcard，域名 allowlist 需要本地代理，属于后续。
- 不做审批到策略修正案（Amendment）的自动联动；`Policy.Apply` 已具备，接线在审批面进入 run 时再做。

## 后果

- macOS/Linux 上 `sandbox:` 块现在真的约束进程：测试用 workspace-write 写入成功、read-only 写入失败来验证，而不是只断言参数被传递。
- Windows/无后端环境会明确拒绝带 sandbox 的定义；这是有意的，文档化在错误信息里。
- `Definition` 增加一个可选块，旧定义不受影响（缺省 = 引擎默认）。
- 待办：Codex `sandboxPolicy` 注入、`Amendment` 与审批联动、容器后端。
