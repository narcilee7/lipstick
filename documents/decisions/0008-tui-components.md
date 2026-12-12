# ADR-0008：TUI 组件独立于 apps/cli，组合 Charm 栈

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0002](./0002-apps-layout.md)（交付层布局）、[ADR-0003](./0003-compose-not-build.md)（组合不重造）、[ADR-0005](./0005-model-gateway-is-its-own-module.md)（独立 module 的先例）

## 背景

ADR-0002 把 CLI 与 TUI 一起放进 `apps/cli/`，并声明 Bubble Tea 是**该层**依赖。骨架阶段这是对的：
没有 TUI，只有 `cobra` 命令树。

当交互终端开始成为真实交付物后，这个归属暴露了两个问题：

1. **组件不是 binary 的一部分**。transcript（事件 → 时间线）、approval 动作面板、状态栏
   是"如何展示 lipstick"的知识，而不是"如何启动 lipstick"的知识。未来的 `apps/web`
   （同一套事件的另一种呈现）、测试夹具、以及把终端界面嵌进第三方程序，都需要这些组件；
   放在 `apps/cli` 下意味着复制或反向依赖。
2. **自造轮子的诱惑**。滚动、换行、光标、输入、markdown、spinner 都是终端里的成熟问题；
   一旦组件和命令装配混在一起，最容易的路径就是手写 viewport 和编辑器。

## 决策

1. **新增根目录 `components/`**：可复用的表达层。`apps/cli/` 只保留 Cobra 命令树、
   配置解析与装配（`run`/`serve`/`doctor`），把"终端长什么样"下沉到 `components/`。
2. **依赖方向单向**：`apps/*` → `components/*` → 根目录契约包。`components/*` 目前只依赖
   `protocol`；不 import `host`/`gateway`/`storage`/`apps`。根目录任何包不得 import
   `components`——它不是框架契约，是产品表达。
3. **组合 Charm 栈，不自造**（ADR-0003）：
   - 滚动 / 视口 → `bubbles/viewport`
   - 输入 / 光标 / 选择 / 粘贴 → `bubbles/textarea`
   - 忙碌动画 → `bubbles/spinner`；键位与帮助 → `bubbles/key`、`bubbles/help`
   - 布局与样式 → `lipgloss`
   - markdown → `glamour`
   - 事件循环与渲染 → `bubbletea`
   本仓库自写的只有 lipstick 特有语义：`protocol.Event` → 显示项的 reducer、审批动作集、
   状态栏字段、以及根模型的布局与焦点。
4. **主题按值传入**：组件接受 `theme.Theme`；`theme.Plain()` 产出零转义序列的输出，
   测试与未来的 `--no-color` 使用同一套代码路径。
5. **组件无 I/O**：事件由 host 注入，用户意图经 `tui.Controller`（Submit / Interrupt /
   Resolve）交回 host。审批面板只收集按键，不做策略判断。

## 后果

正面：

- 同一套事件投影可被 CLI、未来的 web shell、测试夹具复用，不复制会话/审批逻辑。
- 终端底座升级（bubbletea v2 → v3、lipgloss 迁移到 `charm.land`）只影响 `components/`。
- 组件可在无 TTY、无 harness 的测试里驱动，CI 不需要伪终端。

代价与约束：

- 依赖树变大：`glamour` 带入 chroma / bluemonday / SVG 相关间接依赖。已 pin 版本，
  且只在 `components/` 可见；核心包白名单不变。
- 多了一层 import 纪律：code review 检查 `components` 不 import `apps` 与领域实现包。
- `components` 不是独立 module。若未来第三方嵌入需求出现，按 ADR-0005 的先例再拆 module。

## 替代方案（被否）

- **留在 `apps/cli/`**：组件无法被复用，且继续把装配与呈现混在一起。
- **自写 viewport / textarea / markdown**：违背 ADR-0003，且终端边界行为（宽字符、粘贴、
  光标、ANSI 截断）是已知的坑。
- **引入现成的完整 chat TUI**：形态与事件模型不匹配（upsert 的 tool_call、审批生命周期、
  durable/ephemeral 分级），适配成本高于组合 Bubbles。
