# ADR-0022：把策略翻译进 Codex —— 用真 schema 说话

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0009](./0009-environment-and-sandbox.md)、[ADR-0013](./0013-sandbox-enforcement.md)、[ADR-0014](./0014-capability-honesty.md)

## 背景

ADR-0013 只实现了 host 级进程包装，`enforcement: harness` 一律报错。Codex 的 `turn/start` 有 `sandboxPolicy`，但没人传；同时 `sandbox.TranslateCodex` 输出的形状是猜的（`mode: "workspace-write"`、`network_access`），从未与真引擎对过——这正是"声明但未接线"的另一面。

## 决策

### 1. schema 来自引擎，不来自记忆

用已安装的 codex 生成协议 schema：

```
codex app-server generate-json-schema --out /tmp/codex-schema
```

`SandboxPolicy` 是 tagged enum：

```json
{"type":"readOnly","networkAccess":bool}
{"type":"workspaceWrite","networkAccess":bool,"writableRoots":["/abs/path"]}
{"type":"dangerFullAccess"}
```

`TranslateCodex` 按此重写（旧形状删除）。**没有** domain allowlist 字段：`NetworkAllowlist` 返回 `ErrUnsupported`，而不是把 allowlist 丢掉后变成 `networkAccess=true`。`ReadOnlyPaths` 同样无法表达；Codex 在 workspaceWrite 下自己保护 `.git`，这是实践上真正需要的限制。

### 2. 注入点：SessionSpec.Sandbox + 能力接口

- `harness.SessionSpec.Sandbox map[string]any`：已翻译的引擎原生策略。
- 新增可选接口 `SandboxConfigurable { SetSandbox(map[string]any) error }`；host 在打开会话后调用它。
- 这一点是为 **resume** 设计的：`Resume` 没有 spec 参数，若只靠 `NewSession` 传递，重启后续接的 thread 会沿用旧策略。Codex session 实现该接口，`turn/start` 每轮携带 `sandboxPolicy`。
- `CapabilitySet.SandboxPolicyInjection` 在 Codex 上改为 true，并有测试断言"声明 ⇒ 实现接口"。

### 3. 产品路径

```yaml
sandbox:
  filesystem: workspace-write
  network: off
  enforcement: harness   # 仅 codex 支持；其他引擎明确报错
```

pipeline 的 `resolveSandbox` 返回三选一的执行方式：进程包装（host/container）、引擎原生策略（codex）、或不存在（无 sandbox 块）。不允许同时包装又注入。

## 非目标

- 不把 `Amendment` 与审批联动进 `sandboxPolicy`（`thread/shellCommand` 之外的 execpolicy amendment 还没验证）。
- 不为 Claude 写 SRT settings：`TranslateClaude` 已有，但写入哪个文件、`--bare` 下是否生效未验证。
- 不支持 Codex 的 domain allowlist（schema 无此维度）。

## 后果

- Codex 现在有真正的会话级隔离，且策略随每轮下发；resume 后也生效。
- 任何引擎无法表达的策略维度会在启动前失败，不会静默放宽。
- 能力声明、翻译器、driver 三处一致，并有 transcript 级测试（turn/start 携带 `sandboxPolicy`）。
