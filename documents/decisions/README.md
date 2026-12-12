# ADR 索引

lipstick 的架构决策记录。新决策按递增编号加入，状态为 `accepted` 的决策对架构文档具有约束力；被替代的决策保留并标记 `superseded`。

| 编号 | 决策 | 状态 |
| --- | --- | --- |
| [0001](./0001-storage-interface.md) | 存储层按端口抽象，SQLite 仅为本地默认实现 | accepted |
| [0002](./0002-apps-layout.md) | apps/ 交付层布局：CLI/TUI/Web 共享一套服务，根目录为可嵌入框架 | accepted |
