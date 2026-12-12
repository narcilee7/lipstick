# ADR 索引

lipstick 的架构决策记录。新决策按递增编号加入，状态为 `accepted` 的决策对架构文档具有约束力；被替代的决策保留并标记 `superseded`。

| 编号 | 决策 | 状态 |
| --- | --- | --- |
| [0001](./0001-storage-interface.md) | 存储层按端口抽象，SQLite 仅为本地默认实现 | accepted |
| [0002](./0002-apps-layout.md) | apps/ 交付层布局：CLI/TUI/Web 共享一套服务，根目录为可嵌入框架 | accepted |
| [0003](./0003-compose-not-build.md) | 网关边界：只自研契约与治理，传输/适配一律组合成熟 SDK | accepted |
| [0004](./0004-gateway-has-no-model-layer.md) | Gateway 不含模型层：只记录模型偏好，不代理/不做 fallback | accepted |
| [0005](./0005-model-gateway-is-its-own-module.md) | 模型网关独立 module/进程，仅以 OpenAI 兼容端点接触 lipstick | accepted |
| [0006](./0006-driver-everything.md) | 一切可变外部依赖 driver 化：端口契约 + 能力声明 + conformance | accepted |
| [0007](./0007-storage-v2.md) | 存储 v2：端口按聚合拆分、DTO 与域分离、显式事务、生成式查询 | accepted |
| [0010](./0010-resource-projection.md) | 资源投影：canonical 资源 + per-harness profile + 有损声明（含真实引擎联调修订） | accepted |
| [0011](./0011-acp-both-roles.md) | ACP 双角色（client 委派向下 / server 集成向上）+ 事件与权限映射 + 落地顺序；不做人类协作 | accepted |
| [0008](./0008-tui-components.md) | TUI 组件独立为 components/：组合 Charm 栈，不自造终端轮子 | accepted |
| [0009](./0009-environment-and-sandbox.md) | Environment 与 Sandbox：能力源/Placement 分离、会话级策略与 enforcement 正交、双执行语境 | accepted |
| [0011](./0011-turn-context-assembly.md) | 每轮上下文装配：`assembly` 契约 + memory 检索/记录闭环，静态投影之外的动态一半 | accepted |
| [0012](./0012-tool-plane.md) | 工具面闭环：环境 → 工具目录 → MCP ingress，socket + stdio 桥，MCP 放置属 Profile 数据 | accepted |
| [0013](./0013-sandbox-enforcement.md) | 沙箱接进 run：definition 策略 + 进程包装强制，拒绝未强制运行，粒度是 runtime | accepted |
| [0014](./0014-capability-honesty.md) | 能力声明只写已接线、版本只报在跑的：移除假声明 + `--version`/握手探测 | accepted |
| [0015](./0015-cli-layering.md) | CLI 分层：命令 / pipeline 组合 / 终端呈现 / 状态路径四层，依赖单向 | accepted |
| [0016](./0016-tui-surface.md) | TUI 接入：`lipstick tui` 复用 pipeline，Session 即 Controller，屏幕模式属命令层 | accepted |
| [0017](./0017-serve.md) | `serve`：同一 pipeline 由 gateway 驱动，每会话一 Session，owner 引导 + pairing，回答必须送达 | accepted |
| [0018](./0018-session-resume.md) | 跨重启续接：持久化 driver SessionRef，Resume 失败可见回退 | accepted |
| [0019](./0019-dreaming.md) | dreaming 调度：daemon 定时调用 Store.Dream，默认 Dreamer 是同一 pipeline 的后台 run | accepted |
| [0020](./0020-http-face.md) | HTTP/SSE 面：状态、事件回放/订阅、发送、审批，token 或 loopback | accepted |
| [0021](./0021-mcp-placement-pi-codex.md) | Pi `.pi/mcp.json` + Codex `-c mcp_servers.*`：工具面三引擎接通 | accepted |
| [0022](./0022-codex-sandbox-policy.md) | Codex sandboxPolicy 注入：schema 取自 `generate-json-schema`，`SandboxConfigurable` 覆盖 resume | accepted |
| [0023](./0023-container-backend.md) | 容器后端：CLI 驱 OCI、挂载/网络/进程限制映射，过 conformance，需显式镜像 | accepted |
| [0024](./0024-environments-and-amendment.md) | 环境即 driver：browser/ssh/mcp 声明、Computer Use 走 Playwright MCP、修正案走 Codex 原生字段 | accepted |
| [0025](./0025-composition-core.md) | 组合核心提升为根包 `compose`（+ `state`）：框架可嵌入，表面只做适配 | accepted |
| [0026](./0026-event-model-v2.md) | 事件模型 v2：`turn_id`/`step`/`caused_by` + `context` 预算与 input tokens，持久化且向后兼容 | accepted |
| [0027](./0027-policy-engine.md) | PolicyEngine：规则 → mode → 人工升级的单一决策点，driver 与所有表面共用一个 broker | accepted |
| [0028](./0028-lazy-environments.md) | 环境按需启动：Open 不占重资源，首次工具调用才启动 Chrome/拨号 | accepted |
| [0029](./0029-harness-conformance.md) | Harness 共享 conformance：能力-实现校验、run 流形状、provider 生命周期 | accepted |
| [0030](./0030-credentials-and-apiversion.md) | 凭证引用 `${secret:name}` + `apiVersion`：secret 不进 digest，轮换不改身份 | accepted |
| [0031](./0031-harness-placement.md) | Placement 驱动 harness 位置：容器复用沙箱后端，SSH 明确拒绝，冲突报错 | accepted |
| [0032](./0032-keyring-backend.md) | 凭证后端：OS keyring 与文件后端同端口，`LIPSTICK_CREDENTIAL_BACKEND` 选择 | accepted |
| [0033](./0033-transcript-matrix.md) | Transcript 矩阵：脚本化引擎跑真实 driver，断言版本与解码路径 | accepted |
| [0034](./0034-cloud-harness-ssh.md) | Cloud harness：SSH 放置复用 ssh 客户端作为进程传输，资源投影，工具面明确缺席 | accepted |
| [0035](./0035-harness-version-gate.md) | 版本门控：`SupportedRange` 解析与强制，越界启动失败，`LIPSTICK_UNSAFE_HARNESS` 逃生口 | accepted |
