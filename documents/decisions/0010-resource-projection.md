# ADR-0010：资源投影层 —— canonical 资源、per-harness profile、有损声明

- 日期：2026-12-12
- 状态：accepted
- 关联：[愿景](../vision/vision-first.md)、[架构 v2](../../archirecture/2026-12-12-v2.md) §8、[harness 协议调研](../../research/2026-12-12-harness-protocols.md)、[ADR-0006](./0006-driver-everything.md)

## 背景

此前隐含的模型是"definition + driver adapter 就能跨 harness"。这是错的，证据就是三个引擎对同一批概念的落点完全不同：

| | Pi | Codex | Claude Code |
| --- | --- | --- | --- |
| 系统指令 | RPC 可设 | `thread/start` instructions / AGENTS.md | `--append-system-prompt` / CLAUDE.md |
| Skills | workspace 文件 + `get_commands` 发现 | **无原生概念**，只能进 AGENTS.md 文本 | `.claude/skills/<name>/SKILL.md`，`--bare` 可关闭发现 |
| 知识 | 进 workdir，agent 自己读 | AGENTS.md 指路 | CLAUDE.md 层级 + 文件 |
| 上下文控制 | `bash` 可 `excludeFromContext`、contextUsage 统计 | item/turn 结构，重连补 20000 字符 | hooks + 进程内 MCP |
| MCP | 引擎配置 | 引擎配置 | `.mcp.json` |

更要紧的是当时的状态：三个 driver 都声明了 `SkillInjection: true`，但**没有任何一行注入代码**。假的能力声明比没有声明更糟——上层会据此做决策。

## 决策

### 1. canonical 资源模型 + 不可变快照

资源按 Kind 分类：`skill / knowledge / context / memory / tool / policy / environment`。每个资源带内容寻址 digest（skill 的 digest 覆盖整个目录，因为附属脚本是它能力的一部分），快照再对整个集合算一个 digest。

Session 绑定的是**快照**，不是活目录：会话进行中编辑 skill 不能悄悄改变底下的 agent。

### 2. canonical skill 格式 = `skills/<name>/SKILL.md` + 可选同级文件

选它是因为它已经是事实标准（生态有现成内容，无需转换）。定义目录布局：

```
<definition>/
  skills/<name>/SKILL.md      (+ 同级文件)
  knowledge/**
  context/*.md
```

`skills/` 下出现普通文件、或 skill 目录缺 `SKILL.md`，都是错误而非忽略——静默忽略会让 agent 悄悄变笨。

### 3. 每个 harness 一份 profile（数据，不是代码分支）

```go
type Profile struct {
    Harness         string
    Skills          SkillMode   // native-dir | workspace-dir | inline-text
    SkillDir        string
    ContextFile     string      // CLAUDE.md / AGENTS.md
    SystemPromptArg string      // --append-system-prompt
    BareFlags       []string    // --bare：关闭引擎隐式发现
    MCPFile         string
}
```

差异住在数据里：加一个引擎 = 加一份 profile，binder 不改。符合 ADR-0006（driver 只做协议翻译 + 能力声明）。

默认 profile：

- **claude**：`native-dir` → `.claude/skills/`，persona 走 `--append-system-prompt`，并**强制 `--bare`**。
- **pi**：`workspace-dir` → `skills/`，persona 进 `AGENTS.md`（无 system prompt flag）。
- **codex**：`inline-text` → 正文内联进 `AGENTS.md`。

### 4. Binder 产出 Plan + 有损报告

`Bind(srcDir, snapshot, profile) (Plan, error)`，Plan 含要写入的文件、命令行参数、system prompt。`Bind` 本身**不碰文件系统**（`Write` 才写），因此可以在 `doctor` 里预览"这份定义在这个引擎上会变成什么"。

每条资源都有一个 placement：`native` / `emulated` / `lossy`，附**人话原因**。报告是一等产物，不是日志行：

```
codex:
  - skill/review [lossy] this engine has no skill discovery; the body is inlined into AGENTS.md,
    so it is always in context and cannot be loaded on demand; 1 sibling file(s) are NOT available
```

判定规则（重要）：**丢掉同级文件 = lossy，不只是 emulated**，因为那改变了 skill 能做什么。

### 5. 为什么 `--bare` 是必须的

Claude Code 默认会加载 hooks、plugins、用户级 skills 和 home 目录的 CLAUDE.md。那意味着会话里会出现定义从未声明的资源——"同一份定义跨引擎一致"就不成立了。`--bare` 让 binder 的注入成为唯一真相。

## 后果

- 新增 `resource`（canonical 模型 + 加载 + 摘要）与 `resource/binder`（profile + 投影 + 报告），全部纯数据、可离线测试。
- 验收标准（尚未完成，是下一步）：同一份定义在 claude 与 pi 上跑，**loss report 必须不同**，且声明为 native 的资源必须真的挂上。
- 待接线：`harness.SessionSpec` 目前只有 ID/Name，需要携带 WorkDir / Args / Env / SystemPrompt / snapshot digest；driver 消费 Plan；`apps/cli` 在 run 前展示报告。
- MCP 目前只报告不注入（各引擎配置文件格式不同，需要单独一步）；这一条在报告里如实标注为 emulated。
- 已知有损边界：Codex 无 skills 发现机制，多文件 skill 必然 lossy；Pi 无 system prompt 参数，persona 只能进上下文文件。

## 修订（真实引擎联调后）

用 `claude 2.1.318`、`pi 1.10.0`、`codex 0.167.0` 实跑同一份定义后，本文有两处需要修正：

### 1. `--bare` 不能默认开

实测：同一份 `CLAUDE.md`，不加 `--bare` 时模型遵守了 persona（输出 `BANANA-42`），加了 `--bare` 就不遵守。`--bare` 的官方描述还包括：跳过 CLAUDE.md 自动发现、LSP、插件同步、keychain 读取，且 **auth 只认 `ANTHROPIC_API_KEY` 或 apiKeyHelper**。

所以"为了确定性必须加 `--bare`"这个判断是错的代价结构：它同时丢掉了 CLAUDE.md（我们的上下文投放入口）和用户的 OAuth/keychain 登录。改为**定义级开关**：

```yaml
isolation: ambient   # 默认：引擎保留自己的配置与登录状态
isolation: strict    # --bare：只有 binder 注入的东西存在
```

strict 下 binder 必须把上下文索引折进 `--append-system-prompt`（因为文件不再被读），并在报告里声明 skill 从 native 降为 emulated。

### 2. Codex 支持 `developerInstructions`，persona 是原生的

之前判定 codex"没有 system prompt 机制、persona 只能写进 AGENTS.md"是错的。codex 0.167 的 `thread/start` 参数包含 `developerInstructions` 与 `baseInstructions`，`turn/start` 的输入也从旧的 `userInput` 字符串改成了 `input: [{type:"text",text:...}]` 数组（旧写法直接被 schema 拒绝）。

profile 相应加入 `SystemPromptNative`，与 `SystemPromptArg`（CLI flag）区分：**谁需要 flag、谁走协议参数，是 driver 的事，binder 只负责内容**。

### 联调验证结果

同一份定义（persona + 一个含暗号的 skill + 一份 knowledge），三个引擎：

| 引擎 | projection | 结果 |
| --- | --- | --- |
| claude | `.claude/skills/`，persona 走 `--append-system-prompt` | 读到暗号 |
| pi | `skills/` + `AGENTS.md` 索引 | 读到暗号，persona 生效 |
| codex | skill 内联进 `AGENTS.md`（报 lossy） | 读到暗号，persona 经 `developerInstructions` 生效 |
