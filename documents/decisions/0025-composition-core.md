# ADR-0025：组合核心提升为根包 `compose`

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0002](./0002-apps-layout.md)、[ADR-0015](./0015-cli-layering.md)、[ADR-0017](./0017-serve.md)、[ADR-0016](./0016-tui-surface.md)

## 背景

ADR-0015 把组合层放进了 `apps/cli/internal/pipeline`，理由是"只有 CLI 一个消费者，等第二个消费者再提升"。这个判断在当时是合理的，但后来四个表面都依赖它：

```
run / tui / serve / acp ──► apps/cli/internal/pipeline
```

结果是三个具体问题：

1. **不可嵌入**：`internal` 只允许 `apps/cli/...` 导入。根目录包、外部 Go 程序、未来的 `apps/web` 都无法使用"一次运行"的组合。
2. **与愿景冲突**：`Embeddable by Design` 和 ADR-0002 说根目录是框架本体；事实上的应用核心却住在交付层内部。
3. **表面倒挂**：`serve` 在 `apps/cli/internal` 里 import 另一个 `apps/cli/internal`，任何新表面只能继续往 CLI 里塞。

这不是命名问题：最贵的一行代码是 import 路径本身。

## 决策

### 1. 提升为根包 `compose`

```
compose/            # 组合核心：definition → projection → sandbox
                    # → tool plane → memory → host
state/              # 状态目录 / DB 路径 / 名称消毒（compose 与命令共用）
apps/cli/           # 表面：cmd_*.go + render.go
apps/cli/internal/serve/   # 表面：daemon（gateway 驱动 compose）
```

- 包名 `compose` 对应项目 tagline（Compose intelligence），也准确描述语义：**组合已有契约，不编排 agent 行为**。
- `state` 一并上移，否则根包无法 import `apps/cli/internal/state`；它是路径约定，不是交付逻辑。

### 2. API 保持"准备 / 开始 / 会话"

```go
opts := compose.Options{AgentDir: ..., StateDir: ...}
prep, err := compose.Prepare(opts)      // 纯：读定义与资源
proj := prep.Projection()               // doctor / dry-run
sess, err := compose.Start(ctx, prep, opts) // 有副作用
sess.Events / Submit / Interrupt / Resolve
sess.Close(ctx)
```

四个表面现在都只是这个 API 的适配器；行为没有变化，测试从 `pipeline_test` 平移到 `compose_test`。

### 3. 依赖方向

```
apps/*  ──►  compose  ──►  agent / resource / sandbox / environment /
                           capability / gateway / memory / host / storage / state
```

`compose` 不 import 任何 `apps/` 包（已用 grep 校验），也不 import `components`。它是**唯一**知道具体 driver 的根包（chromedp、x/crypto、docker、sqlite、npx preset）；其余根包仍只依赖契约。

这符合 ADR-0003 的取舍：组合发生在边缘，契约在核心。如果将来某个 driver 需要可插拔，就把 `compose` 里的构造抽成 `Options` 注入，而不是把契约弄脏。

### 4. `serve` 暂时留在 apps

`serve` 是产品形态（IM 路由、pairing、HTTP 面），不是每个嵌入者都想要。等出现第二个 daemon 消费者或需要嵌入式 daemon 时再提升，理由与 ADR-0015 相同——只是这次不会再挡住根包。

## 非目标

- 不重命名或拆分 `compose` 内部的步骤文件（sandbox/tools/environments/session/delegate）；它们的边界已经清晰，先保持历史连续。
- 不把 `serve`、`render` 提升为根包。
- 不改任何运行时行为：这是一次边界移动，所有端到端测试保持原样通过。

## 后果

- 外部程序可以 `import "github.com/lipstick-dev/lipstick/compose"` 得到与 `lipstick run` 完全相同的组合。
- 未来 `apps/web` 不需要复制组合逻辑，也不需要 import CLI internal。
- `apps/cli` 进一步变薄：命令、终端呈现、daemon 装配。
- ADR-0015 的"分层"仍然成立，其"pipeline 留在 internal"的判断被本 ADR 取代。
