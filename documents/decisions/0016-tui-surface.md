# ADR-0016：TUI 接入 —— 组件终于有了宿主

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0008](./0008-tui-components.md)、[ADR-0015](./0015-cli-layering.md)、[components/README](../../components/README.md)

## 背景

`components/` 有 3387 行、五个包、412 行根模型测试，且从 ADR-0008 起就是"可复用 TUI 组件 + 把它们装配成 `lipstick run` 的 shell"。但**没有任何 app import 它**：

- `lipstick run` 是一次性输出，永远走不到根模型；
- 组件的 `Controller` 契约（Submit / Interrupt / Resolve）没有实现者；
- 事件投影、审批面板、状态栏、输入历史全部是死代码。

这正是前几轮反复出现的同一类缺陷（记忆、工具面、沙箱）：契约与能力造好，主链路没接线。

## 决策

### 1. 新增 `lipstick tui`，而不是改造 `run`

- `run` 保持"一问一答、可脚本化、可 --dry-run"的语义，管道与退出码友好；
- `tui` 是交互表面：同一条 pipeline，全屏渲染，多轮对话、审批面板、interrupt。

两个表面共用 `internal/pipeline`（ADR-0015），所以"一次运行是什么"只有一份实现。

### 2. `pipeline.Session` 就是 Controller

组件的 `tui.Controller` 只有三个方法。pipeline 增加对应签名：

```go
func (s *Session) Submit(ctx, in protocol.Input) error
func (s *Session) Interrupt(ctx) error
func (s *Session) Resolve(ctx, approvalID, decision, reason) error
```

命令层用一个 10 行的 `tuiController` 适配器把 shell 的 `sessionID` 参数丢掉（一个 Session 就是一个会话），并加编译期断言 `var _ tui.Controller = tuiController{}`。

**没有**让 pipeline import `components/tui`：依赖方向仍是 apps → components，组合层不依赖任何渲染。

### 3. `Start` 允许空 prompt

批处理 `run` 在 Start 时提交第一条消息；交互表面自己提交。因此 `prompt == ""` 表示"打开会话但先不跑"。这是行为参数化，不是特例分支：两者都是"打开会话，可能带首轮输入"。

### 4. 屏幕模式与提示属于命令层

- alt-screen 由命令层的 `fullScreen` 包装器设置；`components` 不决定是否占用整屏。
- loss report / sandbox notice / resume 提示在**接管屏幕之前**写到 stderr；进入 alt screen 后用户不会在对话里被技术细节打断。需要细节时仍有 `run --dry-run` 这个 doctor 表面。

### 5. 事件流不加壳

`tui.Config.Events` 直接接 `pipeline.Session.Events`——与 `run`、事件日志、gateway 看到的是同一条 `protocol.Event`。没有为 UI 另造事件类型，也没有把渲染状态塞回 pipeline。

## 非目标

- 不做 TUI 内的会话切换器 / 多标签；一次 `tui` 对应一个会话。
- 不做鼠标交互与图片渲染。
- 不把 TUI 的审批策略内置：审批由 host/PolicyEngine 决定，面板只提交决策（ADR-0008 已定）。

## 后果

- `components/` 第一次有真实宿主；`tui` 命令的冒烟测试在无 TTY 下也能退出（Ctrl+C 走组件自身的键位）。
- 交互与批处理共享同一条组合路径，能力面的接线（上下文、记忆、工具、沙箱）自动对两者生效。
- 待办：会话内事件回放（`sessions show` 的 live 版）、多会话切换、TUI 下 dreaming/通知的呈现。
