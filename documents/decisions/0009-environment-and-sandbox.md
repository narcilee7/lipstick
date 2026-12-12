# ADR-0009：Environment 与 Sandbox —— 能力源与隔离执行分层

- 日期：2026-12-12
- 状态：accepted
- 关联：[架构 v2](../../archirecture/2026-12-12-v2.md) §9；[Sandbox 调研](../../research/2026-12-12-sandbox.md)；[ADR-0003](./0003-compose-not-build.md)；[ADR-0006](./0006-driver-everything.md)

## 背景

lipstick 已具备 Harness、Channel、Memory、Capability Bridge 与 Storage 的端口抽象，但缺少架构 v2 §9 定义的 Environment 与 Sandbox 两个基础模块。没有这两个模块，Agent 无法声明"能操作哪个世界"，也无法回答"审批放行之后，命令实际能碰到什么"。

两个模块容易混淆：运行 Harness 的位置不等于 Agent 能访问的世界，审批通过也不等于放开全部系统权限。

## 决策

### 1. Environment = 数据面（ToolSources / 原生工具）+ 执行面提示（Placement）

`environment.Environment` 是端口契约，生命周期按会话隔离：

- `Info()`：实例身份与生效能力（`Filesystem` / `Shell` / `Browser` / `Persistent`）。
- `Placement()`：建议的 Harness 运行位置（`local` / `ssh` / `container` / `remote`），是提示而非硬绑定——Harness 可以跑在本地，同时通过工具操作远端环境。
- `Open(ctx, SessionSpec) (Session, error)`：打开会话级视图（工作区、浏览器上下文、远端目录）。
- `Session`：核心只承诺 `WorkDir()`、`ToolSources(ctx)`（外部 MCP server 描述符）、`Close(ctx)`。

会话的可选能力通过接口断言发现（与 `harness.Runtime` 一致）：

| 可选接口 | 作用 |
| --- | --- |
| `FileAccess` | 读写/列举/删除工作区文件，强制拒绝越界路径；让 Resource Binder 能把 skills/memory 物化到本地或 SSH 工作区 |
| `CommandRunner` | 在环境内执行命令，非零退出码作为结果返回而非协议错误 |
| `ToolRegistrar` | 直接注册进程内原生工具到 `capability.Registry`（`SourceSandbox`），省掉 stdio 子进程开销 |

`environment.BindTools(ctx, session, reg)` 统一完成原生工具注册 + `ToolSources` → `mcpclient.Connect` 的桥接；返回的 `Binding` 只回收本次注册的工具，避免多会话共享 registry 时误删其他会话的工具。

**首版驱动**：
- `environment/filesystem`：本地工作区（可选会话隔离、只读、工具前缀），提供 `fs_read/write/list/search`。
- `environment/ssh`：基于 `golang.org/x/crypto/ssh`；文件操作走 POSIX shell 原语（`cat`/`test`/`wc`/`ls`），不依赖远端 SFTP 子系统，二进制安全的写入通过 stdin 完成。
- `environment/browser`：基于 `chromedp`（产品依赖），支持本地无头 Chrome 或外部 CDP endpoint，提供导航/快照/点击/输入/求值/截图工具。
- `environment/fake`：可脚本化的测试实现。

### 2. Sandbox = 会话级策略 + 可插拔 enforcement

`Policy` 是会话级绑定决策，与 Harness 和 RuntimeBackend 解耦：

- `filesystem`: `read-only` | `workspace-write` | `full-access`
- `network`: `off` | `allowlist [...]` | `on`
- `enforcement`: `harness` | `host` | `container` | `microvm`

**两个执行语境分开实现**：

1. **Harness 内部沙箱**：`sandbox.Translate(harness, policy, workDir)` 把策略翻译成原生配置（Codex `sandboxPolicy`、Claude SRT settings），供 Resource Binding 的 Configuration 注入使用。
2. **lipstick 级进程沙箱**：`sandbox.Backend.Wrap(ctx, policy, workDir, cmd)` 返回 `*exec.Cmd` 与 `Cleanup`，配合 `internal/process.StartCmd` 复用同一套进程组清理。首版实现 `sandbox/host`（macOS Seatbelt / Linux bubblewrap）、`sandbox/fake`，预留 `Snapshotter` 可选接口对接托管云电脑。

**审批联动**：`Policy.Apply(Amendment)` 只允许追加可写路径或网络 allowlist（Codex `acceptWithExecpolicyAmendment` 模式），绝不把 `read-only` 静默升级为 `full-access`，也不把 `network: off` 静默改为 `on`。

**能力诚实**：后端无法执行的维度必须返回 `ErrUnsupported` 或 `ErrUnavailable`，禁止静默降级为无沙箱运行。

### 3. 共享 conformance

- `environment/conformance`：验证身份/Placement、会话关闭语义、文件读写与路径越界拒绝、命令工作目录/环境变量/退出码。本地、SSH（内存密钥 + 真实 SSH 服务端）、fake 跑同一套。
- `sandbox/conformance`：用真实子进程验证只读拒绝写入、workspace-write 允许工作区写入但拒绝外部写入和 `.git` 篡改、审批修正案生效、断网拦截、网络白名单拦截。macOS Seatbelt 与 fake 跑同一套；基础命令执行在 Windows 上改用 `cmd /c` 等价断言。

### 4. 多 OS 支持矩阵

`sandbox/host` 按 build tag 拆分平台实现（`seatbelt.go` / `bwrap.go` / `platform_windows.go` / `platform_other.go`），绝不把"非 macOS"笼统当作 Linux：

| 平台 | `environment` | `sandbox/host` | 说明与回退 |
| --- | --- | --- | --- |
| macOS | filesystem / ssh / browser 全支持 | Seatbelt（`sandbox-exec`） | 文件 + 断网 + `localhost`/`*` 端口白名单 |
| Linux | filesystem / ssh / browser 全支持 | bubblewrap（`bwrap`） | 文件 + `--unshare-net`；缺 `bwrap` 返回 `ErrUnavailable`，回退容器后端 |
| WSL2 | 同 Linux | bubblewrap（识别 `WSL_DISTRO_NAME` / 内核版本） | 架构 v2 §15 推荐的 Windows 过渡形态 |
| Windows 原生 | filesystem（本地）/ ssh / browser（自动探测 Program Files）可用 | 显式返回 `ErrUnavailable` | 原生 restricted token + DACL + WFP 防火墙驱动待实现；过渡期用 WSL2 或容器/云沙箱 |
| 其他 OS（BSD 等） | 纯 Go 部分可编译运行 | 显式返回 `ErrUnavailable` | 预留 Capsicum / 容器扩展位 |

## 平台约束的显式记录

- **macOS `/var` → `/private/var` 符号链接**：`sandbox-exec` 在内核态按真实路径匹配子路径。`Policy.Canonical` 必须解析符号链接，且对尚未创建的叶子路径（如未来的 `.git`）向上解析最近已存在祖先目录。
- **macOS Seatbelt 网络过滤器限制**：`(remote tcp ...)` 仅接受 `localhost` 或 `*`，任意域名/IP 会在编译 profile 时报错。域名级 egress 白名单在 macOS 上必须走本地 HTTP/SOCKS 代理（Anthropic SRT 架构），`host` 后端对非 localhost 白名单显式返回 `ErrUnsupported`。
- **bubblewrap 无 L7 域名过滤能力**：`bwrap` 只能做挂载命名空间与 `--unshare-net`；`NetworkAllowlist` 在没有外部代理时返回 `ErrUnsupported`。
- **临时目录豁免**：默认允许写系统临时目录（编译器与 shell 工具需要），`host.Options.NoTemp` 可关闭；conformance 的只读测试工作区因此放在 `$HOME` 下。
- **chromedp v0.24 泛型 API**：`Run`/`Do`/`Evaluate[T]` 取代了旧的 `Tasks` 与输出指针参数。
- **浏览器路径与远端 Shell**：macOS/Windows 的 Chrome 通常不在 `PATH`，`browser.DetectChrome` 按 OS 标准安装目录探测；`environment/ssh` 要求远端主机提供 POSIX `sh`（Linux/macOS/BSD/WSL），本地宿主不限制 OS。

## 后果

- 新增依赖：`github.com/chromedp/chromedp`（隔离在 `environment/browser`）、`golang.org/x/crypto`（白名单内，`environment/ssh`）。
- `capability/mcpclient.ServerConfig` 增加 `WorkDir` / `Env` / `Headers`，支持环境注入 stdio 工作目录与 HTTP 凭证头。
- `internal/process` 新增 `StartCmd(*exec.Cmd)`，沙箱包装后的命令与原生 Harness 子进程共享同一套优雅退出与进程组强杀逻辑。
- 后续接入点：Resource Binder 调用 `FileAccess` 物化资源，Host Supervisor 在启动 Harness 时根据 `Policy.Enforcement` 选择 `Translate` 或 `Backend.Wrap`。

## 后续待办清单（Backlog）

以下能力当前**未实现或仅部分实现**，统一在此登记，后续按优先级排期，避免遗漏：

| # | 待办项 | 涉及模块 | 当前行为 | 完成标准 | 优先级 / 阶段 |
| --- | --- | --- | --- | --- | --- |
| 1 | **Host / Binder 接线** | Host Supervisor、Resource Binder | 模块已就绪，尚未接入启动链路 | Binder 用 `FileAccess` 物化 skills/memory；Supervisor 按 `Policy.Enforcement` 选择 `Translate` 或 `Wrap` + `StartCmd` | P0 / Phase 02 |
| 2 | **审批 → 沙箱修正案联动** | gateway/approval、sandbox | `Policy.Apply(Amendment)` 已实现，未接审批事件 | `approval_resolved` 自动把批准的目录/域名追加到 Session `Policy` | P0 / Phase 02 |
| 3 | **凭证与沙箱出口隔离** | Credential Store、Capability Bridge | `ToolSource.Headers` 支持注入，未接 keyring | 凭证只在沙箱外由 Bridge 代持或按会话注入，绝不写入工作区 | P0 / Phase 02 |
| 4 | **本地域名 egress 代理** | sandbox（SRT 风格代理） | macOS 仅放行 `localhost`/`*`；bwrap 拒绝 `allowlist` | 本地 HTTP/SOCKS 代理按域名过滤，macOS/Linux 均支持任意域名白名单 | P1 / Phase 03 |
| 5 | **Windows 原生进程沙箱** | `sandbox/host`（`platform_windows.go`） | 返回 `ErrUnavailable`，提示用 WSL2/容器 | restricted token + 目录 DACL + WFP 防火墙规则，过 `sandbox/conformance` | P1 / 有 Windows 原生需求时 |
| 6 | **容器后端** | `sandbox/container`（Docker/Podman） | 未实现 | 实现 `sandbox.Backend`，支持 `filesystem`/`network`，过 conformance | P1 / Phase 03 |
| 7 | **托管云沙箱 + 快照** | `sandbox/cloud`（E2B/Daytona/Sprites） | 仅有 `Snapshotter` 接口预留 | 实现 `Backend` + `Snapshotter`，支持休眠/唤醒 | P2 / 产品化阶段 |
| 8 | **Linux 无 `bwrap` 回退** | `sandbox/host` | 缺 `bwrap` 返回 `ErrUnavailable` | 可选 Landlock（内核 ≥5.13）+ `no_new_privs` + seccomp 纯 Go 驱动 | P2 / 按需 |
| 9 | **Windows / Linux 真机浏览器测试** | `environment/browser` | macOS 真机已过；Win/Linux 仅交叉编译与候选路径单测 | 在 Windows 和 Linux CI 跑通 `browser_test.go` | P2 / CI 完善时 |
| 10 | **BSD 等其他 OS 沙箱** | `sandbox/host`（`platform_other.go`） | 返回 `ErrUnavailable` | 按需补 Capsicum 等实现 | P3 / 有需求时 |
