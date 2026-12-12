# ADR-0021：Pi/Codex 的 MCP 放置 —— 从"如实报 lossy"到真的接上

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0010](./0010-resource-projection.md)、[ADR-0012](./0012-tool-plane.md)、[ADR-0014](./0014-capability-honesty.md)

## 背景

ADR-0012 只给 Claude 写了 `.mcp.json`，Pi/Codex 在 loss report 里被标为 lossy，能力声明里 `customTools=false`。工具面因此只在 Claude 上可用。

本轮对已安装的 CLI 做了实测：

- `pi mcp add <name> -- <cmd>` 在项目内写 `.pi/mcp.json`，结构与 Claude 的 `mcpServers` 完全一致；Pi 也读全局 `~/.pi/agent/mcp.json`。
- `codex mcp list -c 'mcp_servers.<name>.command=...' -c 'mcp_servers.<name>.args=[...]'` 能列出该 server，说明 `-c` 覆盖是被支持的配置路径。

## 决策

1. `Profile` 增加 `MCPArg`（CLI 配置覆盖开关）与 Pi 的 `MCPFile: ".pi/mcp.json"`。
2. `placeMCP`：
   - 有 `MCPFile` → 写 JSON（0600），报告 native；
   - 有 `MCPArg` → 生成 `-c mcp_servers.<name>.command="..."` / `.args=[...]` 追加到 Plan.Args，报告 native；
   - 两者都没有 → lossy（明确说"server 起了但没接上"）。
3. 值用 TOML 引号转义（路径含空格/引号不会变成两个 key）；strict isolation 仍对文件型配置报 emulated。
4. `customTools` 在 Pi/Codex 上改为 true——现在有接线，测试里也有对应 binder 断言。

## 非目标

- 不写全局配置（`~/.pi/agent/mcp.json`、`~/.codex/config.toml`）：daemon 不应悄悄改用户环境。
- Pi 的"trusted project"限制未验证：`.pi/mcp.json` 写了但项目未受信时 Pi 可能不读。这是引擎策略，loss report 的 note 会保留原文位置。

## 后果

- 三个引擎现在都通过同一套 Profile 数据接工具面；`customTools` 与实现一致。
- 后续加引擎只需要声明"从哪读 MCP"，不需要改 binder 分支。
