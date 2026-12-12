# ADR-0031：Placement 驱动 harness 位置（容器已实现，远端明确拒绝）

- 日期：2026-12-12
- 状态：accepted（其中“ssh 明确拒绝”被 [ADR-0034](./0034-cloud-harness-ssh.md) 取代：ssh 现已实现，工具面缺席）
- 关联：[ADR-0009](./0009-environment-and-sandbox.md)、[ADR-0023](./0023-container-backend.md)、[ADR-0028](./0028-lazy-environments.md)

## 背景

`Environment.Placement()` 一直只是提示：环境可以声明 `local / ssh / container`，但没有任何代码消费它。于是"agent 在世界所在的地方运行"只是文档里的说法，实际上 harness 永远在本机进程里。

ADR-0023 已经有容器执行后端（把进程包进 OCI 容器）；缺的是"什么时候用它"的决策。

## 决策

### 1. 环境可以请求 harness placement

```yaml
environments:
  - kind: browser
    name: web
    placement: container
    image: agent-image:1   # 必须包含 harness
```

- 会话只有一个 harness，因此多个环境的 placement 会被折叠：
  - 全部 `local`/缺省 → 本机；
  - `container` → 容器（镜像必须提供）；
  - `container` 镜像冲突 → 错误；
  - `ssh` → **明确错误**：远端执行需要把 harness 与协议管道搬过去，尚未实现；静默在本机跑会制造"agent 在远端"的假象。

### 2. 复用容器后端，不新建执行层

容器 placement 就是 `sandbox/container` 的进程包装（`byName` 按 PATH 找到镜像里的 harness）。没有新的 RuntimeBackend 抽象：执行层已经存在，placement 只是"谁来用"。

### 3. 与 sandbox enforcement 的关系

| sandbox.enforcement | placement | 结果 |
| --- | --- | --- |
| 无 | container | 容器即隔离（workspace-write / network off 默认） |
| container | container | 同一层，notice 合并 |
| host / harness | container | 错误：不能把容器嵌套进宿主包装或引擎原生策略 |
| 任意 | local/缺省 | 不变 |

### 4. 可观测

`--dry-run` 与运行期 notice 都会显示 `harness placement: container (image …)`；`resolvePlacement` 的错误在启动前发生。

## 非目标

- 不做远端（SSH）harness 执行、协议管道、产物回传。
- 不做按环境分别放置工具进程：工具仍由 lipstick 进程桥接。
- 不做 placement 驱动的镜像构建/拉取；镜像必须已存在且含 harness。
- 不做 host/container 运行时策略重启（已启动进程无法修改策略）。

## 后果

- Placement 第一次有实际效果：声明容器 placement 会在容器里跑引擎，而不是继续在本机。
- 不支持的 placement 会在启动前失败，而不是给出错误的运行位置。
- 冲突（宿主 sandbox + 容器 placement）显式报错，避免"以为隔离了"。
