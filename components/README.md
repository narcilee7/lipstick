# components

lipstick 的终端表达层：可复用的 TUI 组件，以及把它们装配成 `lipstick tui` 的 shell。

归属与取舍见 [ADR-0008](../documents/decisions/0008-tui-components.md)（独立于 `apps/cli`、
组合 Charm 栈而不自造终端轮子）。这一层只做投影与交互，不含 agent 逻辑、不碰 I/O、
不 import `host`/`gateway`/`storage`。
输入是 `protocol.Event`（与事件日志、Gateway 看到的同一条流），输出是用户意图
（submit / interrupt / resolve approval），交给 host 实现的 `Controller`。

## 包

| 包 | 职责 | 复用的轮子 |
| --- | --- | --- |
| `theme` | 样式与字形 token（`New` 彩色 / `Plain` 无 ANSI） | lipgloss |
| `transcript` | 事件 → 显示项 + 滚动视口 | bubbles viewport、glamour |
| `composer` | 多行输入、历史、Enter 发送 / Alt+Enter 换行 | bubbles textarea |
| `approval` | 审批动作面板，把按键映射为 `protocol.ApprovalDecision` | lipgloss |
| `status` | 单行状态栏（run 状态、harness、模型、token、成本） | bubbles spinner |
| `tui` | 根模型：布局、焦点、全局键位、事件泵 | bubbletea、bubbles help/key |

边界规则：`apps/*` 可以 import `components/*`；`components/*` 只能 import 根目录契约包
（目前只有 `protocol`）与 Charm 栈；根目录任何包不得 import `components`。

接入方式见 [ADR-0016](../documents/decisions/0016-tui-surface.md)：`lipstick tui` 用
`internal/pipeline` 打开会话，把 `pipeline.Session` 适配成 `tui.Controller`
（Submit / Interrupt / Resolve），事件流直接来自同一条 `protocol.Event` 通道。

## 事件投影

transcript 是 `protocol.Event` 的纯投影，规则与事件日志/Gateway 一致：

| 事件 | 显示项 | 语义 |
| --- | --- | --- |
| `text_delta` | assistant | 连续的 delta 追加到同一个 item |
| `thought_delta` | thought | 与正文分项，dim + italic |
| `tool_call` | tool | 按 `tool_call_id` upsert；Args/Result/Error 取并集 |
| `approval_request` | approval | 新增待决项；shell 同时打开动作面板 |
| `approval_resolved` | approval | 标记决策；迟到/重复事件幂等 |
| `error` | error | |
| `system_init` | notice | harness / 版本 / 模型 / 能力数 |
| `session_state` | notice | `settled` 会结束 busy 状态 |
| `turn_completed` | notice | run 结束，清空 progress |
| `usage` | status bar | 不产生时间线 |
| `progress` | status bar | 瞬态心跳，不落时间线 |
| `audit` | — | 审计留在事件日志，不进 UI |

replay 与 live 走同一套 reducer：`protocol.PayloadAs[T]` 同时接受 typed payload 和
`Raw` JSON，因此重放一个会话与观看实时流得到同一时间线。

## 键位

| 键 | 行为 |
| --- | --- |
| `enter` | 发送 |
| `alt+enter` / `ctrl+j` | 换行 |
| `ctrl+c` / `ctrl+q` | busy 时 interrupt；空闲时退出 |
| `esc` | busy 时 interrupt；审批面板中为 cancel |
| `pgup` / `pgdown` | 翻页 |
| `alt+up` / `alt+down` | 单行滚动 |
| `alt+end` | 回到尾部并恢复跟随 |
| `ctrl+g` | 帮助 |
| `1`-`4` / `a` `s` `d` | 审批决策（面板激活时模态接管） |

`KeyMap` 可整体替换：`tui.Config.KeyMap`。

## 渲染与节流

- 流式期间渲染按 50ms 节流：delta 先累积，`View` 保持上一帧，tick 到了才重排。
  否则每个 token 都会重建整条 content。
- 正在流式写入的 assistant item 按纯文本渲染，`closeLive`（下一个结构事件或 turn 结束）
  时才跑一次 markdown。流式解析半截 markdown 是每轮 O(n²)。
- 结构事件（tool_call / 审批 / system_init / usage）立即 flush，不等 tick。
- 终端小于 40×12 时只渲染一行提示，不溢出；rule 与 help 在矮终端自动让位。

## 状态与审批

- run 状态：`idle → thinking → streaming/tool → idle`；等待审批时是 `waiting approval`，
  错误是 `error` 并保留到下一个事件。
- 审批面板激活时独占按键，输入不会漏进 composer。
- 决策先本地乐观落定（transcript 立即显示结果），随后 `approval_resolved` 事件幂等收敛；
  真正是否放行由 host / PolicyEngine 决定，面板不做策略判断。
- 乐观落定失败会回滚：`Resolve` 报错时 item 恢复未决、面板重新打开、错误进时间线。
- run 结束 / session settled / 不可重试错误 / 事件流关闭时，未决审批统一标为 `cancel`
  并关闭面板，避免模态输入被悬挂的审批卡死。

## 失败语义

- `Submit` 失败：草稿放回 composer（不覆盖用户已重新输入的内容），且不留在历史里。
- `Resolve` 失败：见上，回滚审批。
- 历史与提交内容只裁掉尾部换行，粘贴代码的缩进原样保留。

## 主题

- 调用方不传主题时（`Config.Theme` 零值），shell 发 `tea.RequestBackgroundColor`
  并跟随 `tea.BackgroundColorMsg` 切换明暗；显式传入的主题不会被覆盖。
- `SetTheme` 在组件间就地换样式，时间线、草稿和审批选择都不丢。

## 装配

```go
app := tui.New(tui.Config{
    Theme:      theme.New(true),   // 或 theme.Plain()
    Controller: host,              // 实现 Submit / Interrupt / Resolve
    Events:     bus.Subscribe(),   // protocol.Event 流
    SessionID:  "s-1",
    Harness:    "pi",
    Model:      "claude-sonnet-4",
})
if _, err := tea.NewProgram(app).Run(); err != nil {
    return err
}
```

`Controller` 只有三个方法；其余一切通过事件观察。事件流关闭时 shell 会显示
`event stream closed`，不会自行退出——退出由 host 或用户决定。

## 测试

组件不依赖 TTY：

- `theme.Plain()` 保证渲染无转义序列，测试可以直接断言字节；
- `tui.App` 接受 `tea.WindowSizeMsg` 与合成按键，`Events` 用普通 channel 驱动；
- `transcript` 的 reducer 用表驱动测试覆盖 live 事件与 replay（`Raw` JSON）两种形态。

`go test ./components/...`（含 `-race`）不需要伪终端或 harness 进程。

## 版本纪律

Charm 栈属于产品依赖（ADR-0003/0008），pin 在根 `go.mod`：

- `charm.land/bubbletea/v2`
- `charm.land/bubbles/v2`
- `charm.land/lipgloss/v2`
- `charm.land/glamour/v2`（markdown；带 chroma，仅此层可见）
