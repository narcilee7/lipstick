# lipstick

*Compose intelligence. Run it anywhere.*

The composable agent framework. Any harness, any environment, any interface.

架构见 [documents/archirecture/2026-12-12-v2.md](documents/archirecture/2026-12-12-v2.md)；调研见 [documents/research/](documents/research/)；决策记录见 [documents/decisions/](documents/decisions/)。

## 布局

根目录是框架本体（可被外部 Go 程序 import 的领域与契约包）；`apps/` 是 lipstick 自己的产品交付层，全部共享同一套服务：

```
apps/cli/     # CLI + TUI binary（lipstick run / serve / doctor ...）
```

## 开发

```bash
make build      # 编译 ./lipstick（-trimpath）
make test       # 运行测试
make test-race  # race detector
make cover      # 覆盖率（coverage.out）
make vet        # go vet
make lint       # golangci-lint（需先 go install，见 .golangci.yml）
make fmt        # gofmt -w
make fmt-check  # 校验格式
make tidy       # go mod tidy 并校验未产生 diff
make ci         # fmt-check + tidy + vet + lint + test-race + build
```

`make help` 可列出全部目标。

当前为 Phase 01 骨架：`protocol`（事件/输入模型）、`harness`（契约接口 + fake driver）、`storage`（端口 + mem 实现 + 共享 conformance）。

> ⚠️ go.mod 中 module path `github.com/lipstick-dev/lipstick` 为占位，完成命名核查后统一替换。
