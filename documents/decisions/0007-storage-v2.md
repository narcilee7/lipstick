# ADR-0007：存储 v2 —— 端口按聚合拆分、DTO 与域分离、显式事务、生成式查询

- 日期：2026-12-12
- 状态：accepted
- 替代：[ADR-0001](./0001-storage-interface.md) 的 `RegistryStore` 单一接口部分（其余结论仍然有效）
- 关联：[ADR-0003](./0003-compose-not-build.md)（组合而非自研）、[ADR-0006](./0006-driver-everything.md)（driver 化）

## 背景

第一版 SQLite 实现暴露了五个问题，其中一个是 bug：

1. **域模型即持久化模型**：`storage.SessionRecord` 同时是端口类型和行结构，没有 DTO 与映射层，schema 变更直接冲击调用方。
2. **上帝接口**：`RegistryStore` 一个接口扛 sessions/principals/bindings/routes 四个聚合 10 个方法，每加一个实体所有后端都要改。
3. **没有事务**：`gateway.Router.Resolve` 先写 session 再写 route，两步不原子——失败会留下**没有路由的孤儿 session**，重启后该对话永久失联。这不是风格问题。
4. **手写 SQL + 手写 Scan** 散在各方法里，列名/类型错误只在运行期暴露；SQLite 与将来的 Postgres 无共享映射逻辑。
5. **迁移是 Go 字符串数组**：无版本文件、无 down、不可 review。

## 决策

### 1. 端口按聚合拆分，事务显式

域类型留在 `storage`（零 tag，不感知数据库）。端口拆成按聚合的仓储：

```go
type SessionRepo interface { Upsert / Get / ListByInstance }
type IdentityRepo interface { UpsertPrincipal / GetPrincipal / Bind / Lookup / ListByIdentity }
type RouteRepo   interface { Put / Get / BySession / ListByInstance }

// Tx 暴露同一组仓储，但写入在同一个事务里。
type Tx interface {
    Sessions() SessionRepo
    Identities() IdentityRepo
    Routes() RouteRepo
}

// Store 是后端的入口。
type Store interface {
    Sessions() SessionRepo
    Identities() IdentityRepo
    Routes() RouteRepo
    WithTx(ctx context.Context, fn func(Tx) error) error
}
```

`EventLog` / `BlobStore` / `CredentialStore` 保持独立接口（它们不是元数据 CRUD，语义不同）。

### 2. DTO 只在 backend 内，映射层薄且显式

```
storage/sqlite/
├── model/       # DTO：gorm tag 只出现在这里
├── repo/        # DTO ⇄ 域类型映射（每方法 10~20 行）
├── migrations/  # 版本化 .sql（goose 格式，含 down）
├── db.go        # 打开、迁移、Tx
└── eventlog.go  # 唯一保留显式 SQL 的文件
```

域类型**禁止**出现 `gorm:` / `sql:` tag。DTO 与域类型是两个类型，即使字段暂时一一对应——因为它们的变更理由不同。

### 3. 元数据用 GORM，事件日志与 Blob 用显式 SQL

- **GORM**（`gorm.io/gorm` + 纯 Go 驱动 `glebarez/sqlite`，即 modernc 后端）用于 sessions/principals/bindings/routes 这类 CRUD：省掉样板 Scan，`db.Transaction` 直接对应 `WithTx`。
- **事件日志保留显式 SQL**：seq 必须在单条语句内原子分配（`INSERT … SELECT COALESCE(MAX(seq),0)+1 … RETURNING seq`），GORM 帮不上忙，且这是 append-only 加审计语义，不能被框架的钩子/软删除干扰。
- **Blob / Credential 保留显式 SQL**：三个方法，GORM 只会增加反射开销。

### 4. 五条硬规则（review 必查）

1. 域类型禁止 `gorm:` / `sql:` tag。
2. 禁止 `gorm.AutoMigrate`：迁移只走版本化 `.sql`（goose），因为 AutoMigrate 不能安全删列/改名、没有 down、不可 review。
3. 禁止软删除：不引入 `gorm.DeletedAt`。对 append-only 的事件与审计表，"记录还在但查不到"是最糟的语义。
4. 禁止 GORM 钩子（`BeforeSave`/`AfterCreate` 等）：写入只发生在仓储方法里，否则原子性与审计边界都不可推理。
5. 事件日志不使用 GORM 模型。

### 5. 迁移工具

`pressly/goose` 作为库使用（不需要装二进制），迁移是 `//go:embed` 的 `.sql` 文件，每个 `-- +goose Up` / `-- +goose Down` 成对。

## 关于 SQLite 驱动：认下的代价

`gorm.io/driver/sqlite` 依赖 `mattn/go-sqlite3`（cgo），会毁掉"纯 Go 单二进制 + 容易交叉编译"这一架构选择。因此改用 `github.com/glebarez/sqlite`（modernc 后端的 GORM dialector）。

风险记录在案：它是第三方 shim，且声明的 modernc 版本（v1.23）低于我们直接使用的（v1.64）；Go 的最小版本选择会统一到 v1.64，需要保持 conformance 绿来验证兼容。若 shim 失修，退路是自建 dialector（约 200 行）或回到显式 SQL（ADR-0007 允许局部回退）。

## 后果

- `RegistryStore` 消失，`gateway`/`edge` 改调用仓储访问器（约 30 行）。
- `Router.Resolve` 的建会话 + 建路由进入 `WithTx`，**修掉孤儿 session 的 bug**。
- conformance 套件改为接收 `storage.Store`，mem 与 sqlite 跑同一份（含事务回滚语义）。
- 新增依赖：`gorm.io/gorm`、`github.com/glebarez/sqlite`、`pressly/goose/v3`。
- Postgres 后端将来实现同一组仓储接口 + 自己的 query/迁移，conformance 不变。
