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
