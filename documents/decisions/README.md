# ADR 索引

lipstick 的架构决策记录。状态为 `accepted` 的决策对架构文档具有约束力；被替代的决策保留并标记 `superseded`（或注明被哪一条取代了哪一部分）。

按主题分组，组内按编号。编号一旦发布不再复用；作废的决策保留原文，只改状态。

## 协议与事件模型

| 编号 | 决策 | 状态 |
| --- | --- | --- |
| [0003](./0003-compose-not-build.md) | 网关与 Channel 的自研边界：契约自研，传输与适配复用成熟 SDK | accepted |
| [0026](./0026-event-model-v2.md) | 事件模型 v2：回合身份、步骤与因果对象 | accepted |
| [0011](./0011-turn-context-assembly.md) | 每轮上下文装配：`assembly` 契约 + memory 检索/记录闭环，静态投影之外的动态一半 | accepted |

## 存储与状态

| 编号 | 决策 | 状态 |
| --- | --- | --- |
| [0001](./0001-storage-interface.md) | 存储层按端口抽象，SQLite 仅为本地默认实现 | accepted；`RegistryStore` 单接口部分由 0007 替代 |
| [0007](./0007-storage-v2.md) | 存储 v2：端口按聚合拆分、DTO 与域分离、显式事务、生成式查询 | accepted |
| [0043](./0043-event-retention.md) | 事件保留：窗口决定删除，VACUUM 是独立一步 | accepted |
| [0044](./0044-redaction.md) | 遮蔽：已知值 + 形状兜底，挡事故不挡对抗 | accepted |
| [0018](./0018-session-resume.md) | 跨重启会话续接：持久化 driver handle | accepted |
| [0030](./0030-credentials-and-apiversion.md) | 凭证引用与定义版本：secret 不进 digest | accepted |
| [0032](./0032-keyring-backend.md) | 凭证后端：OS keyring 与文件后端同端口 | accepted |

## Harness 与驱动

| 编号 | 决策 | 状态 |
| --- | --- | --- |
| [0006](./0006-driver-everything.md) | 一切可变外部依赖统一 driver 化（端口 + 能力声明 + conformance） | accepted |
| [0014](./0014-capability-honesty.md) | 能力声明只写"已接线"，版本只报"在跑的" | accepted |
| [0021](./0021-mcp-placement-pi-codex.md) | Pi/Codex 的 MCP 放置：从"如实报 lossy"到真的接上 | accepted |
| [0022](./0022-codex-sandbox-policy.md) | 把策略翻译进 Codex：用真 schema 说话 | accepted |
| [0029](./0029-harness-conformance.md) | Harness 共享 conformance | accepted |
| [0031](./0031-harness-placement.md) | Placement 驱动 harness 位置（容器已实现，远端明确拒绝） | accepted |
| [0033](./0033-transcript-matrix.md) | Transcript 矩阵：用脚本化引擎跑真实 driver | accepted |
| [0035](./0035-cloud-harness-ssh.md) | Cloud harness：SSH 放置，协议不变 | accepted |
| [0036](./0036-harness-version-gate.md) | 引擎版本门控：`SupportedRange` 真正生效 | accepted |
| [0037](./0037-acp-both-roles.md) | ACP 双角色（client 委派向下 / server 集成向上）+ 事件与权限映射；不做人类协作 | accepted |

## 资源、上下文与组合

| 编号 | 决策 | 状态 |
| --- | --- | --- |
| [0010](./0010-resource-projection.md) | 资源投影：canonical 资源 + per-harness profile + 有损声明 | accepted |
| [0012](./0012-tool-plane.md) | 工具面闭环：环境 → 工具目录 → MCP ingress | accepted |
| [0025](./0025-composition-core.md) | 组合核心提升为根包 `compose` | accepted |
| [0027](./0027-policy-engine.md) | PolicyEngine：一个决策点，三种表面 | accepted |
| [0038](./0038-connectors.md) | 连接器是定义里的身份：声明、注入、可点名的审批、审计与收回 | accepted |
| [0040](./0040-connector-presets.md) | 连接器预设：`type:` 是受测试的启动描述，不是第二条实现路径 | accepted |
| [0041](./0041-oauth-first-authorization.md) | 首次 OAuth 授权：`connectors login`，刷新早就在凭证层 | accepted |

## 环境与沙箱

| 编号 | 决策 | 状态 |
| --- | --- | --- |
| [0009](./0009-environment-and-sandbox.md) | Environment 与 Sandbox：能力源与隔离执行分层 | accepted |
| [0013](./0013-sandbox-enforcement.md) | 把沙箱接进 run：后果控制从"记录"变成"强制" | accepted |
| [0042](./0042-process-tree-supervision.md) | 进程树监督：组终止 + 父死子亡（平台差异明写） | accepted |
| [0023](./0023-container-backend.md) | 容器后端：CLI 驱动的 OCI 隔离 | accepted |
| [0024](./0024-environments-and-amendment.md) | 环境即 driver：浏览器、SSH、Computer Use，以及原生修正案 | accepted |
| [0028](./0028-lazy-environments.md) | 环境按需启动：Open 不等于占用资源 | accepted |

## 交付面（CLI / TUI / 服务 / 网关）

| 编号 | 决策 | 状态 |
| --- | --- | --- |
| [0002](./0002-apps-layout.md) | apps/ 交付层布局：CLI/TUI/Web 共享一套服务，根目录为可嵌入框架 | accepted |
| [0004](./0004-gateway-has-no-model-layer.md) | Gateway 不含模型层：只记录模型偏好，不代理 | accepted |
| [0005](./0005-model-gateway-is-its-own-module.md) | 模型网关独立 module/进程，仅以 OpenAI 兼容端点接触 lipstick | accepted |
| [0008](./0008-tui-components.md) | TUI 组件独立于 apps/cli，组合 Charm 栈 | accepted |
| [0015](./0015-cli-layering.md) | CLI 分层：命令、组合、呈现、状态各归其位 | accepted；"pipeline 留在 apps/cli/internal" 由 0025 取代 |
| [0016](./0016-tui-surface.md) | TUI 接入：组件有了宿主 | accepted |
| [0017](./0017-serve.md) | serve：同一个 pipeline，换一个驱动方向 | accepted |
| [0019](./0019-dreaming.md) | daemon 里的 dreaming：用同一 pipeline 做后台整合 | accepted |
| [0039](./0039-dream-notifies-owner.md) | 记忆整合有变化时，先开口告诉主人 | accepted |
| [0020](./0020-http-face.md) | HTTP/SSE 面：状态、回放、发送、审批 | accepted |

## 编号说明

`0011` 曾同时被 ACP 与上下文装配使用，ACP 那条已重编为 [0037](./0037-acp-both-roles.md)（0034、0036 相继被并发决策占用）。旧编号下的 ACP 文档不再存在，代码与文档引用均已指向 0037。
