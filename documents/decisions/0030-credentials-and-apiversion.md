# ADR-0030：凭证引用与定义版本 —— secret 不进 digest

- 日期：2026-12-12
- 状态：accepted
- 关联：[架构 v2](../../archirecture/2026-12-12-v2.md) §8、[ADR-0010](./0010-resource-projection.md)、[ADR-0027](./0027-policy-engine.md)

## 背景

定义里的 `env` 是明文字符串，两件事因此不成立：

1. **定义不可提交**：`TOKEN: xxxxx` 一旦写进 agent.yaml，它就在 git 里、在 digest 里；
2. **轮换会改变身份**：`Digest()` 哈希 env 值，换 token 等于换 agent——会话历史、审批规则、记忆作用域都在一个"新身份"下。

同时定义结构一直在长（model/workspace/env/approvals/isolation/sandbox/environments/approval_policy），却没有 schema 版本。

## 决策

### 1. `${secret:name}` 引用，值在 store 里

```yaml
env:
  GITHUB_TOKEN: ${secret:github}
```

- `credential` 包定义 `Store` 端口；默认实现 `FileStore`（`<state>/credentials.json`，文件 0600、目录 0700、原子 rename）。
- 解析发生在 compose 的边界（定义 → 进程）：`ResolveMap` 展开 env 值与 MCP 环境变量；缺 secret 直接报错，不把字面 `${secret:x}` 递给 harness。
- 工具面的 MCP server env 同样支持引用。
- `lipstick secrets set|list|rm` 管理本地 store；`list` 只输出名字，永不打印值。

### 2. digest 只包含引用，不包含值

`Definition.Digest()` 哈希的是 `env:TOKEN=${secret:github}` 这行字面量。因此：

- 轮换 `github` 的值 → 同一个 agent 身份；
- 把引用改成 `${secret:other}` → 不同身份（边界变了，必须可见）。

**注意**：直接写明文 env 值的旧定义仍然把值哈希进去；迁移到引用是消除这个问题的方式。

### 3. apiVersion

- `Definition.APIVersion`（YAML `apiVersion`），空等价于 `v1`；
- 未知版本加载失败，而不是按当前字段语义误读；
- 版本进入 digest（`api=v1`），未来新增字段时可以改变默认语义而不用猜。

## 非目标

- 不实现 OS keyring 后端（端口已就绪，`99designs/keyring` 依赖留到打包阶段）；文件后端不是最终形态，但权限与原子写是底线。
- 不做 secret 轮换通知 / 过期 / 审计读取；那属于凭证服务的范围。
- 不把 secret 注入到工具调用参数（MCP headers 由 env 引用间接解决）；未来可在 capability 层加显式 secret 参数。
- 不做定义 schema 的代码生成；`apiVersion` 只是拒绝误读的闸门。

## 后果

- `agent.yaml` 可以安全提交；仓库里不再需要占位符约定。
- 换 token 不再产生"新 agent"，会话与记忆的连续性不被凭证轮换打断。
- `lipstick secrets set` 从 stdin 读取（不进 shell history），`list` 不泄露值。
- 测试覆盖：文件权限、原子写、引用展开、缺失 secret、digest 对引用敏感而对值不敏感、apiVersion 校验。
