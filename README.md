# lipstick

*Compose intelligence. Run it anywhere.*

The composable agent framework. Any harness, any environment, any interface.

架构见 [documents/archirecture/2026-12-12-v2.md](documents/archirecture/2026-12-12-v2.md)；调研见 [documents/research/](documents/research/)；决策记录见 [documents/decisions/](documents/decisions/)。

## 布局

根目录是框架本体（可被外部 Go 程序 import 的领域与契约包）；`apps/` 是 lipstick 自己的产品交付层，全部共享同一套服务：

```
compose/      # 组合核心（根包，可嵌入）：定义 → 投影 → 沙箱 → 工具面 → memory → host
state/        # 状态目录、DB 路径、名称消毒（compose 与命令共用）
apps/cli/     # CLI binary：cmd_*.go 只管解析，render.go 负责终端呈现
apps/cli/internal/serve/    # daemon：gateway 驱动 compose，每会话一个 Session
components/   # 可复用 TUI 组件（theme/transcript/composer/approval/status/tui）
```

## 安装

macOS / Linux（默认安装到 `~/.local/bin`，不依赖 sudo）：

```bash
curl -fsSL https://raw.githubusercontent.com/narcilee7/lipstick/main/scripts/install.sh | sh
```

安装指定版本或自定义目录：

```bash
curl -fsSL https://raw.githubusercontent.com/narcilee7/lipstick/main/scripts/install.sh | sh -s -- v0.1.0
curl -fsSL https://raw.githubusercontent.com/narcilee7/lipstick/main/scripts/install.sh | LIPSTICK_INSTALL_DIR="$HOME/bin" sh -s -- v0.1.0
```

Windows 从 [GitHub Releases](https://github.com/narcilee7/lipstick/releases) 下载对应架构的 `.zip`，解压后将 `lipstick.exe` 加入 `PATH`。每个 Release 同时提供六个平台的压缩包、`checksums.txt`（SHA-256）和 GitHub 构建来源证明；Unix 安装脚本会自动核对校验和。

```bash
lipstick version
```

## 开发

```bash
make build      # 编译 ./lipstick（-trimpath）
make test       # 运行测试
make test-race  # race detector
make cover      # 覆盖率（coverage.out）
make vet        # go vet
make lint       # golangci-lint（需先 go install，见 .golangci.yml）
make fmt        # gofmt -w
make fmt-check  # 校验格式
make tidy       # go mod tidy 并校验未产生 diff
make modelgw    # 模型网关：测试 + 编译（独立 module）
make ci         # fmt-check + tidy + vet + lint + test-race + build + modelgw
make dist       # GoReleaser 快照：在 dist/ 构建六平台制品，不发布
make release-check # 校验 GoReleaser 配置
```

`make help` 可列出全部目标。本地快照与校验需要先安装 [GoReleaser v2](https://goreleaser.com/install/)。

## 发布

CI 在 PR 和 `main` 上运行 Ubuntu / macOS / Windows 测试、格式与依赖检查、lint、模型网关测试，并上传六平台快照制品。正式版本使用语义化标签，推送后由 `Release` workflow 重跑质量门禁并发布：

```bash
git tag -a v0.1.0 -m "lipstick v0.1.0"
git push origin v0.1.0
```

标签 `v0.1.0` 会生成版本号 `0.1.0`；`v0.2.0-rc.1`、`v0.2.0-beta.1` 等标签自动发布为 prerelease。发布结果包含 darwin / linux / windows 的 amd64 与 arm64 压缩包、SHA-256 校验和、自动变更日志和构建来源证明。workflow 只需仓库自带的 `GITHUB_TOKEN`，无需额外密钥。

当前进度：

- **Phase 01 骨架**：`protocol`（事件/输入模型）、`harness`（契约接口 + fake/pi driver）、`storage`（端口 + mem 实现 + 共享 conformance）。
- **Gateway 契约层**：`channel`（双工 Channel 契约 + 能力梯度 + 共享 conformance）、`channel/terminal|telegram|feishu`（薄适配器，SDK 组合）、`gateway`（确定性路由、出站降级队列、审批生命周期）、`gateway/edge`（pairing / allowlist / 审计）。
- **Memory 契约层**：`memory`（append-only ledger + `MEMORY.md`/daily materialization、修订/来源/时序、Forget/Withhold/Incognito、BM25+recency、summary/facts、lineage graph、可选 vector index、pack audit、`memory_search/get/write` 工具）。
- **Capability Bridge**：`capability`（工具目录）、`capability/mcpclient`（上游 MCP server → 工具目录）、`gateway/mcp`（MCP ingress，stdio / Unix socket）。
- **Connector presets**（[ADR-0040](documents/decisions/0040-connector-presets.md)、[ADR-0041](documents/decisions/0041-oauth-first-authorization.md)）：`type: github|linear|stripe|notion|figma|sentry|atlassian|slack|brave-search` 让"我签进了这个系统"变成三行定义——启动方式、注入点（env 或 header）与版本钉在 `connector` 目录里并有测试。9 个里 7 个是托管端点（3 个静态 token、4 个 OAuth）；`lipstick connectors login <type>` 走 MCP 标准的发现（RFC 9728/8414）+ 动态注册（RFC 7591）+ PKCE S256 + loopback 回调，存下的凭证由 `credential.WithOAuth` 自动续期，并在**每个 MCP 请求**上重新解析 header，所以长会话跨 token TTL 也不掉线；`--no-browser` 支持粘贴重定向（SSH/容器）；`lipstick connectors status` 一次看清每个连接是未签、静态 token、可续期（还剩多久）还是已过期。签不进去的系统（文件型凭证、argv 里的连接串）列在 `lipstick connectors list` 的 not-ready 一节并说明原因；`doctor` 区分"可续期"与"会静默过期"。
- **Capability honesty**（[ADR-0014](documents/decisions/0014-capability-honesty.md)）：driver 的 `CapabilitySet` 只声明已接线的实现（移除 fork/model switch/compaction/approval observe/未接的 custom tools 与 sandbox 注入等假声明）；`internal/probe` 在 Start 时执行 `--version`，system_init 报告真实引擎版本，Codex 以 `initialize` 的 `serverInfo` 为准。
- **三引擎工具面**（[ADR-0021](documents/decisions/0021-mcp-placement-pi-codex.md)）：Claude `.mcp.json`、Pi `.pi/mcp.json`、Codex `-c mcp_servers.*`（均按已安装 CLI 实测），`customTools` 相应为 true。
- **Cloud harness**（[ADR-0035](documents/decisions/0035-cloud-harness-ssh.md)）：`placement: ssh` 把引擎放到远端（本地 ssh 客户端即进程传输），资源投影到远端；工具面因 MCP ingress 本地性明确缺席并报 lossy。
- **版本门控**（[ADR-0036](documents/decisions/0036-harness-version-gate.md)）：`SupportedRange` 解析/强制，越界启动失败，`LIPSTICK_UNSAFE_HARNESS=1` 显式覆盖。
- **Placement**（[ADR-0031](documents/decisions/0031-harness-placement.md)）：环境可请求 `placement: container`（含 harness 的镜像）把引擎放进容器；SSH 执行明确拒绝；与宿主 sandbox 冲突报错。
- **凭证后端**（[ADR-0032](documents/decisions/0032-keyring-backend.md)）：`LIPSTICK_CREDENTIAL_BACKEND=keyring` 用 OS 钥匙串，缺省 0600 文件，同一 Store 端口。
- **Transcript 矩阵**（[ADR-0033](documents/decisions/0033-transcript-matrix.md)）：脚本化 Pi/Codex 引擎跑真实 driver，断言版本上报与解码路径。
- **按需环境**（[ADR-0028](documents/decisions/0028-lazy-environments.md)）：`Open` 只建会话，Chrome/SSH 在首次工具调用时启动；失败是 in-band 工具错误，不拖垮会话。
- **Harness conformance**（[ADR-0029](documents/decisions/0029-harness-conformance.md)）：`VerifyClaims` + `CheckRunStream` + provider 生命周期套件，四个 driver 共用。
- **凭证与版本**（[ADR-0030](documents/decisions/0030-credentials-and-apiversion.md)）：`${secret:name}` 引用、本地 0600 store、`lipstick secrets`；`apiVersion` 校验；digest 只含引用不含值。
- **PolicyEngine**（[ADR-0027](documents/decisions/0027-policy-engine.md)）：`policy` 规则（deny 优先）→ `approvals` mode → 人工升级；compose 把一个 broker 同时交给 driver 与所有表面，终端/TUI/IM/HTTP 只负责“怎么问人”。
- **事件模型 v2**（[ADR-0026](documents/decisions/0026-event-model-v2.md)）：每个事件带 `turn_id`（Submit 时分配）、`step`（durable 计数，ephemeral 搭载）与 `caused_by`（item/approval 等领域 id）；`context` 事件记录预算字节与引擎报告的 input tokens，按回合聚合与因果审计成为可能。
- **Environments**（[ADR-0024](documents/decisions/0024-environments-and-amendment.md)）：definition 的 `environments:` 声明 browser / ssh / mcp / computer；tool plane 把每个环境绑定进同一 registry，经一个 MCP ingress 暴露。Computer Use 组合 Playwright MCP（不手写坐标点击）；Codex 的 `allow_session` 映射到引擎原生 execpolicy/network 修正案。
- **Sandbox 完整性**：Codex 原生 `sandboxPolicy` 注入（[ADR-0022](documents/decisions/0022-codex-sandbox-policy.md)，schema 取自 `codex app-server generate-json-schema`）；容器后端（[ADR-0023](documents/decisions/0023-container-backend.md)，docker/podman/nerdctl，过共享 conformance，`enforcement: container` + `sandbox.image`）。
- **Sandbox enforcement**（[ADR-0013](documents/decisions/0013-sandbox-enforcement.md)）：definition 的 `sandbox:` 块成为真实约束——`resolveSandbox` 选执行层，经 `RuntimeSpec.Wrap → process.Spec.Wrap` 包装 harness 子进程；后端不可用或 harness 原生翻译未验证时拒绝启动，不静默降级。
- **Tool Plane**（[ADR-0012](documents/decisions/0012-tool-plane.md)）：`lipstick run` 为每次运行打开环境会话、把原生工具绑定进目录、在 Unix socket 上起 MCP ingress，并通过 `Profile.MCPFile` 写进引擎配置；harness 侧用 `lipstick mcp --stdio --upstream <socket>` 桥接。无工作区级 MCP 配置的引擎在 loss report 中标记 `lossy`，不伪造配置。
- **Environment 与 Sandbox**（[ADR-0009](documents/decisions/0009-environment-and-sandbox.md)）：`environment`（会话级能力源 + Placement + 文件/命令/工具桥接，含 `filesystem` / `ssh` / `browser` / `fake` 驱动）、`sandbox`（会话级策略 + 修正案 + Codex/Claude 配置翻译 + `host` Seatbelt/bwrap 进程包装），全部跑共享 conformance。多 OS 支持矩阵与未实现待办（Windows 原生沙箱、域名 egress 代理、容器/云沙箱等）见 ADR-0009 末尾清单。
- **TUI 组件层**：`components/`（[README](components/README.md)）——事件→时间线投影、审批面板、输入、状态栏与根模型，组合 Bubble Tea v2 / Bubbles / Lipgloss / Glamour，无 TTY 可测（[ADR-0008](documents/decisions/0008-tui-components.md)）。
- **Daemon 完整性**：跨重启续接（[ADR-0018](documents/decisions/0018-session-resume.md)，持久化 driver `SessionRef`）；dreaming 调度（[ADR-0019](documents/decisions/0019-dreaming.md)，默认 Dreamer 走同一 pipeline 的后台 run）；HTTP/SSE 面（[ADR-0020](documents/decisions/0020-http-face.md)，回放 + live + 发送 + 审批，token/loopback）。
- **Serve**（[ADR-0017](documents/decisions/0017-serve.md)）：`lipstick serve` 由 gateway 驱动同一套 pipeline——IM 入站变 turn、回答与审批经 channel 出站、按钮/`/pair` 回执解析审批；`--owner` 预绑定、未知身份走 pairing、超时自动 decline。
- **TUI 接入**（[ADR-0016](documents/decisions/0016-tui-surface.md)）：`lipstick tui` 与 `run` 共用根包 `compose`；`compose.Session` 结构上满足 `tui.Controller`（Submit/Interrupt/Resolve），事件流是同一条 `protocol.Event`，命令层只做 alt-screen 与提示输出。
- **Context Assembly**（[ADR-0011](documents/decisions/0011-turn-context-assembly.md)）：`assembly`（每轮世界状态：Fragment/优先级/字节预算/确定性排序/截断与丢弃可审计，provider 失败降级不失败 turn）；`memory.Provider` + `memory.Recorder` 把检索与 turn 落库接成闭环；`protocol.Input.Context` + `harness.PromptText` 让上下文经各引擎原生 prompt 通道进入；`context` durable 事件记录本轮装配了什么、丢了什么。
- **存储**：`storage`（按聚合拆分的端口 + 显式事务）、`storage/mem`、`storage/sqlite`（GORM 管元数据、事件日志显式 SQL、goose 迁移，纯 Go 无 cgo），全部跑同一套 conformance。

> 自研边界见 [ADR-0003](documents/decisions/0003-compose-not-build.md)：契约与治理自研，传输与平台适配复用成熟 SDK。
> 模型边界见 [ADR-0004](documents/decisions/0004-gateway-has-no-model-layer.md)：gateway 记录模型偏好，绝不代理模型流量。
> 模型网关是独立 module/进程（[ADR-0005](documents/decisions/0005-model-gateway-is-its-own-module.md)）：见 [modelgw/](modelgw/)，与 lipstick 只以 OpenAI 兼容端点接触。

> ⚠️ go.mod 中 module path `github.com/lipstick-dev/lipstick` 为占位，完成命名核查后统一替换。
