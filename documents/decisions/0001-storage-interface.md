# ADR-0001：存储层按端口（interface）抽象，SQLite 仅为本地默认实现

- 日期：2026-12-12
- 状态：accepted；`RegistryStore` 单一接口部分由 [ADR-0007](./0007-storage-v2.md) 替代（端口按聚合拆分 + 显式事务 + DTO 分层），其余结论仍然有效
- 关联：[架构 v2](../../archirecture/2026-12-12-v2.md) §8/§13；[事件模型调研](../../research/2026-12-12-event-models.md)（CursorEventLog 模式）；[Go 轮子调研](../../research/2026-12-12-go-wheels.md)

## 背景

v1 技术栈表把 Persistence 定为 "SQLite + Filesystem"，v2 目录树也只有 `storage/sqlite`。这隐含一个矛盾：lipstick 的设计原则是 **Local First, Remote Ready**——Daemon 在本地跑时用嵌入式 SQLite 是正确选择，但远端/云上部署（团队 Agent、多副本 Daemon、托管形态）不能假设有本地 SQLite 文件，需要 PostgreSQL 等外部存储。如果 core 包里散落 SQL 和 SQLite 特有特性（FTS5、WAL、JSON1），上云就是一次重写。

同时，事件模型调研确立了 CursorEventLog 模式：日志后端可替换（JSONL / SQLite / Redis / 远程 gRPC），所有后端跑同一套共享 conformance 测试。存储抽象不是新发明，是该模式推广到全部存储域。

## 决策

**core 只依赖存储接口，不依赖任何具体数据库。SQLite（纯 Go 的 `modernc.org/sqlite`）是本地默认实现，通过依赖注入装配。**

### 存储域划分

按数据访问模式拆成四个端口，而不是一个万能 Store：

```go
// 1. 事件日志：追加式、游标读取、per-session 顺序（durable 事件）
type EventLog interface {
    Append(ctx, sessionID string, ev Event) (seq int64, err error)
    Read(ctx, sessionID string, from Cursor, limit int) ([]Event, error)
    Subscribe(...) // live 流 + 空洞补齐
}

// 2. 注册表/元数据：CRUD + 查询（agent definition、instance、session 元数据、路由表）
type RegistryStore interface {
    Put/Get/Delete/List/Query...  // 按领域对象定型，不暴露 KV
}

// 3. 文件/快照存储：内容寻址 blob（ResourceSnapshot、memory 物化产物、transcript）
type BlobStore interface {
    Put(ctx, digest Digest, r io.Reader) error
    Get(ctx, digest Digest) (io.ReadCloser, error)
    Exists(ctx, digest Digest) (bool, error)
}

// 4. 凭证存储：已在设计内（OS keyring 默认后端），同样保持接口
type CredentialStore interface { ... }
```

### 装配规则

- core（host/session/policy/resource）只 import 这四个接口；**任何 SQL、SQLite 特有 API、FTS 语法不得出现在 core 包**。
- SQLite 实现全部隔离在 `storage/sqlite/`，自己拥有 schema 与迁移（embedded migrations）。
- 云上后端（如 `storage/postgres/`）是实现细节：同一接口、同一套共享 conformance 测试（CursorEventLog 模式的推广——所有 EventLog 后端跑同一份行为测试，包括游标空洞、顺序、重放）。
- 选型时机：SQLite 实现随 Phase 01 落地；第二个后端（Postgres）只在真实远端部署需求出现时实现——接口先行，实现后置。

## 后果

正面：

- Local First, Remote Ready 从口号变成装配问题：本地 `lipstick serve` 用 SQLite，云上同一份二进制换注入。
- 测试可以跑内存实现（`storage/mem/`），core 的单测零 I/O 依赖。
- 事件日志的 conformance 文化扩展到全部存储域。

代价与约束：

- core 不能使用 SQLite 特有特性。全文检索（memory search）走接口方法（`Search(ctx, query)`），FTS5 只存在于 sqlite 实现内部。
- 跨域一致性（如"注册 Session 元数据 + 追加首个事件"）没有跨域事务可用；采用最终一致 + 启动时自检修复，或在接口层定义幂等契约。
- 每个新后端要实现四端口的 conformance 套件，后端作者的门槛高于"连上数据库就行"——这是有意为之。

## 替代方案（被否）

- **core 直接用 SQLite，上云时再抽象**：重写成本最高，且 abstract-after-fact 在 Go 里几乎必然漏抽象。
- **单一通用 Store 接口（KV 万物）**：把查询语义推给调用方，core 会散落查询逻辑；按访问模式分端口才能各自演进（事件日志要游标，blob 要内容寻址）。
