# ADR-0023：容器后端 —— CLI 驱动的 OCI 隔离

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0009](./0009-environment-and-sandbox.md)、[ADR-0013](./0013-sandbox-enforcement.md)、[ADR-0022](./0022-codex-sandbox-policy.md)

## 背景

ADR-0009 把 container 列为"后置"，`sandbox.Backend` 契约与共享 conformance 早已就位，但没有实现，所以 `enforcement: container` 在定义里是死的。

## 决策

### 1. 驱动容器 CLI，不嵌入 runtime

`docker` / `podman` / `nerdctl` 的 `run` argv 足够一致；成熟度、权限、网络都交给它们。`container.New` 用 `info --format '{{.ServerVersion}}'` 探测守护进程：装了 CLI 但 daemon 不在 → `ErrUnavailable`（启动即失败，不是第一条命令才失败）。

### 2. 策略映射

| policy | argv |
| --- | --- |
| workspace | `--mount type=bind,source=<ws>,target=/workspace[,readonly]` |
| read-only | 上面加 readonly + `--read-only` |
| workspace-write | 工作区 rw、根只读、`--tmpfs /tmp`、ReadOnlyPaths 覆盖为 ro 挂载 |
| full-access | 不加根只读 |
| network off | `--network none` |
| network allowlist | `ErrUnsupported`（需 egress 代理 sidecar） |
| — | `--cap-drop ALL`、`no-new-privileges`、`--pids-limit`、`--user uid:gid` |

只挂载存在路径：Docker 对缺失 bind source 直接 125，而一个不存在的 `.codex` 没有需要保护的内容。

代理环境变量不传入容器：宿主代理会让"网络隔离"看起来生效但走了代理，也会把 host 的代理配置泄漏进沙箱。

### 3. 容器里的 harness 按名字寻址

`enforcement: container` 包装的是 harness 进程；宿主路径（`/opt/homebrew/bin/claude`）在容器 rootfs 里不存在。因此容器模式下命令改为 basename，由镜像 PATH 解析，并且**必须显式提供 `sandbox.image`**（或 `$LIPSTICK_SANDBOX_IMAGE`），启动即校验。镜像里要有该 harness。

这是诚实的限制：容器后端适合"镜像自带引擎"的部署；没有镜像就不是容器隔离。

### 4. 验证

`container` 过 `sandbox/conformance` 全量套件（read-only、workspace-write、`.git` 保护、amendment 扩展、network off）。测试镜像默认 `curlimages/curl:8.10.1`（有 `sh` 和 `/usr/bin/curl`，正好满足套件对宿主命令路径的假设），本地不存在则 skip，CI 可预拉或用 `LIPSTICK_SANDBOX_IMAGE` 覆盖。

## 非目标

- 不做 egress 代理/域名 allowlist；不做 snapshot/pause（`Snapshotter` 已留接口）。
- 不自动拉镜像：需要时显式 `--pull` 由运维决定。
- Windows 原生容器路径/用户映射未验证（套件会 skip）。
- 不做容器内 MCP/tool 的额外挂载策略（工具面目前不走进程包装）。

## 后果

- `enforcement: container` 从死字段变成可用路径；同等 policy 在 macOS/Linux/无 bwrap 的机器上都可执行。
- 每次执行多一个容器启动开销；长会话应把容器保持而不是每命令一个（后续可加 warm pool）。
- 与 host/Codex 路径共享同一份 `sandbox.Policy` 与 conformance，不新增策略方言。
