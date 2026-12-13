# ADR-0043：事件保留由窗口决定，VACUUM 是独立一步

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0001](./0001-storage-interface.md)、[ADR-0007](./0007-storage-v2.md)、[ADR-0026](./0026-event-model-v2.md)

## 背景

事件日志是 append-only 的，这是它的优点（重放、审计），也是它的缺点：**没有删除路径**。

- 一次工具调用产生 2–3 条 durable 事件；一个真跑起来的 agent 一天几百次；
- `serve` 常驻，事件只进不出；
- SQLite 的 DELETE 不归还文件空间，只把页放进空闲列表；
- 于是"跑了一个月"= 一个只为最忙那一周准备的文件，而且没人知道该删什么。

WAL 模式还让这件事更容易看错：最近的写入在 `-wal` 里，只对主文件 VACUUM 可能让目录**变大**（实测 1.5 MB → 2.6 MB）。

## 决策

### 1. 保留由窗口决定，两个边界取并集

```go
type Retention struct {
    KeepSessions int           // 保留最新的 N 个会话
    OlderThan    time.Duration // 删除超过这个时间没动过的会话
}
```

一个会话**违反任一**边界就删。空策略（两个都是 0）被拒绝：`prune` 不带窗口的唯一合理解释是"什么都没说"，不是"全删"。

规则只有一份（`Retention.removes`），`Prune` 照它删、`Preview` 照它数，所以 `--dry-run` 不可能和真跑不一致（有测试）。

### 2. 端口上只加两个方法，不分叉后端

- `EventLog.DeleteSession(ctx, id) (int, error)` —— 删一个会话的事件，返回条数；
- `SessionRepo.List(ctx)` / `Delete(ctx, id)`。

三个后端实现（mem、sqlite），进同一套 conformance：删掉之后 `Latest` 归零、重新 append 从 1 开始、别的会话不受影响、删不存在的会话不算错（保留策略重试要能幂等）。

先删事件、再删会话记录：没有事件记录的会话是惰性的（重放为空、可以再删一次），没有会话记录的事件是泄漏。

### 3. VACUUM 先 checkpoint，且是独立命令

`sqlite.DB.Vacuum` 先 `PRAGMA wal_checkpoint(TRUNCATE)` 再 `VACUUM`。顺序不是装饰：WAL 里的内容不 checkpoint 的话，VACUUM 缩的是没有写入的那一半。

`lipstick state vacuum` 单独存在，`prune --vacuum` 也可以一次做完。分开的理由：VACUUM 需要整库重写（需要临时空间、会阻塞写），不该悄悄跟着一个"删几行"的命令跑。

### 4. 删除是不可逆的，所以说清楚

`prune` 删掉的会话**不能重放、不能 resume**。命令的 `Long` 里写了这句，并提示先 `state export`（ADR 已覆盖导出/导入）。审计需求大于体积需求的部署，用 `--older-than` 而不是 `--keep`。

## 非目标

- **不做自动归档到冷存储**。导出是整目录的 tar（`state export`），不是按会话的归档；等真有这个需求，再由 retention 生成归档文件，而不是现在发明一个格式。
- **不在 serve 里自动 prune**。什么时候删历史是运维决策；文档给出一条 cron/systemd 的用法，比内置一个默认值更诚实（默认值一旦写死，就是替用户删了他的审计）。
- **不按事件类型保留**。`tool_call` 和 `context` 的价值不同，但判断"哪个值钱"需要语义，这里只提供时间/数量两个客观边界。

## 后果

- 一次实测：3 个会话 → `prune --keep 1` → 1 个会话、10 条事件删除、文件 114688 → 98304 字节。
- `sessions ls` 的列表长度成为可控量，而不是运行时长。
- 事件日志的"append-only"变成"append-only 直到窗口外"，这个限定写进了命令帮助和 ADR，而不是留给人猜。
