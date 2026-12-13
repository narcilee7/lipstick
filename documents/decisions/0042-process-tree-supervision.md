# ADR-0042：进程树监督：组终止 + 父死子亡

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0009](./0009-environment-and-sandbox.md)、[ADR-0013](./0013-sandbox-enforcement.md)、[ADR-0041](./0041-oauth-first-authorization.md)

## 背景

架构 §9.2 把"进程树清理（PDEATHSIG/pidfd）进 Supervisor 必测项"写在纸面上，代码里一直没做，也没有测。dogfooding 之后量了一下，缺口是两个方向的：

1. **优雅退出**：`harness` 子进程被放进自己的进程组（`Setpgid`，为了能整组终止），所以终端的 Ctrl-C 打不到它，只能靠 lipstick 主动杀。`Proc.Terminate` 会杀整组——但这条没有任何测试。
2. **硬死亡**：`kill -9 lipstick` 不跑任何 defer/handler。子进程在自己的组里、父进程没了，于是继续跑，握着工作区、MCP socket 和模型凭证。daemon 被 systemd 强杀时就是这样。

另外 `capability/mcpclient` 的 stdio MCP server 是裸 `exec.Command`，连进程组都没有：既杀不掉，也没有父死通知。

## 决策

### 1. 组终止是所有平台的下限

`process.Start`/`Prepare` 给子进程 `Setpgid`，`Proc.Terminate` 依次：关 stdin → 等 grace → SIGTERM 整组 → 等 grace → SIGKILL 整组。子进程拉起的工具进程因为同组，跟着一起走。

### 2. Linux 上加 `Pdeathsig`

`parentdeath_linux.go` 设 `SysProcAttr.Pdeathsig = SIGKILL`。父进程（无论怎么死）消失时，内核杀掉子进程。

**这是平台能力，不是可移植保证**：macOS 没有等价机制（`parentdeath_other.go` 是空实现）。所以矩阵是：

| 平台 | 优雅退出清理 | `kill -9` 父进程 |
| --- | --- | --- |
| Linux | 组终止 | 内核杀子进程（`Pdeathsig`） |
| macOS / BSD / Windows | 组终止 | **可能留孤儿**（无内核通知） |

把不对称写在这里，而不是假装到处一样。

### 3. MCP 子进程也纳入监督

`capability/mcpclient` 用 `process.Prepare(cmd)` 给 stdio server 同样的进程组与父死通知。它由 SDK 自己 `Start`，所以监督必须在那之前挂上。理由：MCP server 手里有连接器 token，一个活过 lipstick 的 server 就是一个还在用凭证的孤儿。

## 非目标

- **不做 pidfd 监督**：`Pdeathsig` 已经覆盖 Linux 的"父死"；pidfd 解决的是"确认某个 pid 还是不是同一个进程"，和这里的问题不同。
- **不在 macOS 上装 helper 进程**：可以用一个 watchdog 子进程实现父死回收，但那是常驻进程，代价大于收益（优雅路径已经覆盖绝大多数情况）。
- **不杀别人的进程组**：只对 `process` 包自己启动的组发信号；`Prepare` 之前构造的命令不由这里负责。

## 后果

- `kill -9 lipstick` 在 Linux 上不再留下引擎（容器里实测：SIGKILL 父进程后子进程消失）。
- 结束会话时，长工具命令（`sleep 40 &` 之类）跟着引擎一起死，不会继续写工作区。
- 一个测试教训值得记下来：断言"进程死了"不能用 `kill(pid, 0)`。容器里 PID 1 是 shell、不回收孤儿，被杀的子进程变成僵尸，`kill -0` 仍然成功——第一版测试因此在真 Linux 上失败，而代码是对的。现在的判定读 `ps -o stat=` 并忽略 `Z`。

## 测试

| 不变量 | 位置 |
| --- | --- |
| `Terminate` 杀掉整个组（含孙进程） | `internal/process/tree_test.go`（darwin + linux 实测） |
| Linux 上 SIGKILL 父进程带走被监督的子进程 | 同上（非 Linux 跳过，理由写在 skip 里） |
| 存活判定忽略僵尸（容器里 PID 1 不回收） | 同上（`alive`/`groupAlive`） |
