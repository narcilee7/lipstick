# ADR-0002：apps/ 交付层布局——CLI/TUI/Web 共享一套服务

- 日期：2026-12-12
- 状态：accepted
- 关联：[架构 v2](../../archirecture/2026-12-12-v2.md) §2/§13；TUI 组件的归属后来由 [ADR-0008](./0008-tui-components.md) 修订为根目录 `components/`

## 背景

骨架初版沿用了 Go 社区脚手架的默认习惯 `cmd/lipstick/`。这有两个问题：

1. **表达错了产品形态**。lipstick 交付的是 CLI 与 TUI 一体的 binary（`lipstick run` 交互终端 + `lipstick serve` daemon + 未来 `lipstick doctor` 等），`cmd/` 暗示"一个命令一个目录"的薄入口惯例，与"CLI/TUI 是同一份代码的两种呈现"不符。
2. **表达错了架构分层**。lipstick 的核心是**可被嵌入的框架**（Embeddable by Design）：host/gateway/领域包要被外部 Go 程序 import。`cmd/` 惯例把仓库暗示成"一个程序 + 内部库"，而 lipstick 是"一个框架 + 若干产品壳"。未来的 web 控制台也不应是独立后端，而是与 CLI 共享同一套 host/gateway 服务的另一种接入方式。

## 决策

**根目录 = 框架本体（领域与契约包，对外可 import）；`apps/` = lipstick 自己的产品交付层。**

- `apps/cli/`：CLI + TUI 的单一 binary（Cobra 子命令 + Bubble Tea TUI，均为此层依赖，不进核心白名单）。
- 未来的 `apps/web/`（控制台）与 CLI **不复制服务逻辑**：web 通过同一 host/gateway 的 HTTP/SSE 面（Gateway 的 httpapi）接入，或同进程内直接调用 host 包。禁止为 web 单开一套领域逻辑。
- 根目录包（`protocol`/`harness`/`storage`/`host`/...）不得 import `apps/` 下任何包——依赖方向单向：apps → 框架。
- 每个 `apps/<name>/` 是独立可构建的 main 包，共享 go.mod（单体 module 内）。

## 后果

正面：

- 仓库结构直接表达"框架 + 产品壳"，与 Monolith First 和 Embeddable by Design 两条原则一致。
- 第三方面程序嵌入 lipstick 时 import 路径干净（`lipstick/protocol`、`lipstick/host`），不被 `cmd/` 的暗示干扰。
- CLI/TUI/Web 天然共享会话、事件、审批逻辑——它们只是同一服务的不同 Channel/接入面。

代价与约束：

- `apps/` 下的 binary 变多后，构建矩阵要进 Makefile/CI 管理（当前仅一个，无成本）。
- 需要纪律维持"apps 薄、框架厚"：业务逻辑进根目录包，apps 只做参数解析、装配、渲染。Code review 时检查 import 方向。

## 替代方案（被否）

- **保留 `cmd/`，CLI/TUI 仍在其中**：接受了错误的语义暗示，且未来 web 接入时找不到自然的归处。
- **`apps/` 拆成独立 module**：违背 Monolith First；现阶段没有任何一个 app 需要独立发布节奏。
- **web 作为独立服务自带领域逻辑**（常见但错误的默认值）：复制出第二套会话/审批/路由逻辑，共享一套服务的承诺形同虚设。
