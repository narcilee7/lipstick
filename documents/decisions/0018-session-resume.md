# ADR-0018：跨重启会话续接 —— 持久化 driver handle

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0007](./0007-storage-v2.md)、[ADR-0015](./0015-cli-layering.md)、[ADR-0017](./0017-serve.md)

## 背景

daemon 重启后，路由表里的 session id 还在，但 host 每次 `OpenSession` 都 `NewSession`——同一个身份下开了一个全新的引擎会话。事件日志与 memory 还能提供部分连续性，但"它还是不是它"没有真正成立。

driver 已经能返回 `SessionRef`（Claude session id / Codex thread id / Pi session path），`Resumable` 接口也已实现，只是没有任何地方持久化这个 handle。

## 决策

1. `storage.SessionRecord` 增加 `RefDriver` / `RefValue`（migration 0002），conformance 覆盖 round-trip 与更新。
2. `host.OpenSession`：
   - 先读会话记录；有 handle 且 runtime 实现 `Resumable` → `Resume`；
   - Resume 失败 → 报告 `OnError` 并回退到新会话（不因过期 handle 拒绝服务）；
   - 打开成功后把 `bound.Ref()` 写回记录。
3. `CreatedAt` 跨 Upsert 保持不可变。
4. pipeline/serve 不需要改动：serve 用路由 id 启动会话，续接自动发生。

## 非目标与已知边界

- Pi 以 `--no-session` 启动，`switch_session` 需要 Pi 自己的 session path；当前 handle 是 lipstick id，续接会失败并回退。真实修复需要 per-session 的 Pi session 目录，属于 driver 层后续工作。
- Claude/Codex 的续接依赖引擎侧持久化（session 文件 / thread store），过期或被清理时回退。

## 后果

- daemon 重启后同一 conversation 的引擎会话被重新打开；失败可见且可降级。
- CLI `--session` 也走同一条路径（以前只是复用 id）。
