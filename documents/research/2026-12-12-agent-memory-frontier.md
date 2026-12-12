# Agent Memory 2026 前沿补充：写路径、时序、控制与修复

调研日期：2026-12-12
状态：补充调研；P0 已落地在 [`memory/`](../../memory/)（ledger/revision、稳定 ID、Forget/Withhold/Incognito、时间点检索）
关联：[memory v0 实现](../../memory/)；架构 v2 §10。

## 1. 为什么补这一篇

v0 实现选择了“文件即记忆”：`MEMORY.md` + `memory/YYYY-MM-DD.md`，materialization 进工作区，grep 检索，quarantine 隔离外部内容，写操作走 Authorizer，`Erase` 级联删除。这条路线与 Anthropic Memory Stores / OpenClaw 一致，方向没有错。

但 2026 年 Q4 的新研究把问题重心往前推了一层：**检索 recall 已经不是主要矛盾，写路径治理、时序解析、用户控制和可审计修复才是。** 本文补上这部分证据，并给出 memory v1 的演进建议。

## 2. 新证据（2026-11 ~ 2026-12）

| 论文 | 核心结论 | 对 lipstick 的含义 |
| --- | --- | --- |
| **DISCERN** (arXiv:2611.15729, 2026-11-11) | 企业记忆里 retention/currency 已接近饱和（0.93–0.98），真正未解决的是 **resolution**：查询指哪个实体、哪个时间状态、证据不足时是否应拒绝回答。提出“**preserve at write, resolve at read**”：写入严格增量、双时序、不合并易混实体、不删除被取代的值；读时用零 LLM 工具循环导航。 | 不要继续把预算全押在“搜得更准”；需要给记忆条目加 **实体/时间/取代关系**，检索时做时间点解析与 abstain。 |
| **Write-Path Reconciliation Leak** (arXiv:2612.12108, 2026-12-07) | 共享记忆池里，抽取 LLM 在写入时会把其他用户记录检索进自己的上下文，从而把私有值反射进攻击者记录。真实 Mem0 上 252/270 次错误猜测触发泄漏；**owner-scoping 抽取上下文**可从构造上关闭。 | lipstick 没有 LLM extractor，天然避开这个具体漏洞；但一旦引入 consolidation/extractor，必须 **按 owner/scope 隔离输入**。共享 pool 不能只做读侧隔离。 |
| **MemCtrl** (arXiv:2612.16892, 2026-12-10) | 用户需要三类控制：**Incognito**（不要存新信息）、**Forget**（删除已存）、**Withhold**（暂时不调用）。六个记忆系统和 ChatGPT/Claude 都不能可靠遵守；生产聊天机器人在受控场景中仍泄漏 39.4%–64.7%。 | 只有 `Erase` 不够。控制语义必须进入记忆契约，而不是产品层补丁。 |
| **SOMem** (arXiv:2612.12580, 2026-12-08) | 自演化 agent 的坏编辑会跨轮次累积成 memory self-pollution；需要 **schema + 内容联合维护、版本化、可修复**，而不是粗粒度 CRUD 覆盖。 | `Curate` 直接覆盖 `MEMORY.md` 是不可审计的破坏性写。需要 append-only revision / tombstone / rollback。 |
| **MemSurgeon** (arXiv:2612.13381, 2026-12-08) | 投毒往往不是单条，而是复制、片段、派生条目共同维持攻击；按单条打分修复会漏毒或误删。应从告警出发沿 **派生关系** 追踪整组，选择对良性记忆损失最小的修复。 | 需要 provenance/lineage，才能做“删除这组派生内容”。quarantine 只挡外部入口，挡不住 agent 自己写入的污染。 |
| **MemoryDojo** (arXiv:2611.09721, 2026-11-06) | 155 条多会话轨迹、五种记忆系统，**所有系统都可被记忆投毒**；不同架构的下游影响差异很大。 | 安全不能只靠“我们用了文件”。需要可观测的写入来源、隔离和修复路径。 |
| **MGTM** (arXiv:2612.14626, 2026-12-09) | 把交互流切成互不重叠的 write unit，一次生成 **parent summary + atomic child facts**；查询命中 summary 时带入全部 child facts，再用 dense/BM25 补跨单元证据。写入 token 仅为复杂基线的 ≤22.3%。 | 每日日志天然是 write unit；缺少 summary/facts 两层。Dreaming 可以产出“日摘要 + 事实条目”，而不是只改 `MEMORY.md`。 |
| **Living, Governed Agent Memory** (arXiv:2612.14093, 2026-12-08) | 长寿命记忆的失败发生在索引之后：来源过期/撤回、共享实体跨时代冲突、schema 漂移。提出连续时间衰减信号、概念 overlay、**UPDATE-only tombstoning**、批量 provenance。 | 需要时间衰减、tombstone、来源审计；不要用 SQL DELETE 做唯一删除手段。 |
| **DejaVuBench** (arXiv:2612.10884, 2026-12-07) | 超长任务流上，外部记忆机制**并不可靠**：跨 seed 成功率波动大，外部记忆降低探索成本但不稳定提升任务成功率。 | 不要过度承诺“记忆一定提升能力”；需要自己的评测集，而不是只堆架构。 |
| **MADE** (arXiv:2612.12621, 2026-12-08) | 检索后的记忆 pack 存在“方向性暴露”：相关性、来源、渲染顺序会系统性影响生成；需要在生成前审计 memory pack。 | 注入不只是拼文本；未来需要 memory pack 审计（来源/顺序/方向）。 |

## 3. 五条设计结论

1. **Recall 不是护城河，Resolution 才是。** 词法/向量检索都能把候选捞回来；难的是“这是谁、哪个时间点、是否已被取代、证据够不够”。v0 的 grep 可以保留，但要加结构化字段和时间点查询。
2. **写路径是安全边界。** 共享 pool + LLM extractor 是 2026 年已被证实的泄漏面。lipstick 应保持 owner-scoped store，若未来做 consolidation，输入必须按 scope 截断。
3. **控制语义必须一等公民。** Incognito / Forget / Withhold 不是 UI 功能，是存储层能力；否则产品层无法可靠实现。
4. **不要破坏性覆盖。** Curate 覆盖 `MEMORY.md`、Dream 覆盖 curated、Capture 覆盖旧文件，都必须留下 revision 和 provenance；否则投毒不可修、用户删除不可审计。
5. **先做时序与摘要，再谈向量。** MGTM 证明“summary + facts”比复杂全局结构更省写入成本；DISCERN 证明 recall 已饱和。向量应作为可选检索后端，而不是 v1 的核心。

## 4. 对 memory v0 的评估

保留：

- 文件即记忆、materialization、零协议注入；
- quarantine 隔离外部内容；
- Authorizer 写政策；
- 0600/0700、原子写、symlink/traversal 防护；
- `Erase` 级联；
- 不引入向量/模型依赖。

缺口：

| 缺口 | 现状 | 风险 |
| --- | --- | --- |
| 无 revision / audit trail | `Curate` 直接覆盖，`Erase` 硬删 | 投毒不可回滚，用户删除不可审计 |
| 条目无稳定 ID | 只有时间 + source/ref | 无法 Forget 单条、无法表达 supersedes/derived_from |
| 无时序语义 | 只有文件日期 | 无法回答“当时是否有效” |
| 无用户控制 | 只有全量 Erase | 不满足 Incognito/Forget/Withhold |
| 无摘要层 | 只有原始 daily log | 长日志注入成本高，MGTM 的 summary→facts 未利用 |
| 检索无时间/recency | 纯词频 grep | 旧事实可能压过当前事实 |
| 无评测 | 只有单元测试 | 无法证明记忆提升或控制合规 |

## 5. 建议的 memory v1

### 5.1 双层结构：append-only ledger + materialized views

- `memory/.ledger/entries.jsonl`：唯一的结构化写入日志，只追加，不覆盖。
- `MEMORY.md`、`memory/YYYY-MM-DD.md`：由 ledger 投影出的、给 harness 看的 markdown view。
- agent 用原生文件工具编辑 view；`Capture` 把差异解析成新的 ledger record（带 `supersedes` / `derived_from`），而不是覆盖历史。
- 优点：保留“文件即记忆”的可用性，同时获得结构化、可审计、可回滚的写路径。

建议 record：

```json
{
  "id": "mem_01J...",
  "kind": "fact | preference | event | summary",
  "text": "...",
  "created_at": "2026-12-12T09:30:00Z",
  "valid_from": "2026-12-12T09:30:00Z",
  "valid_until": null,
  "supersedes": ["mem_01H..."],
  "derived_from": ["mem_01H..."],
  "status": "active | withheld | forgotten | superseded",
  "source": {"type": "user | agent | external | dreaming", "ref": "...", "trust": "trusted | untrusted"},
  "scope": {"agent_instance": "...", "principal": "..."},
  "revision": 3,
  "digest": "sha256:..."
}
```

### 5.2 控制 API

```go
Incognito(ctx, sessionID) error          // 本 session 不写
Forget(ctx, Filter) (n int, error)       // 软删：status=forgotten
Purge(ctx, Filter) (n int, error)        // 硬删：用户删除权
Withhold(ctx, Filter) error              // 暂时不注入/不检索
Release(ctx, Filter) error
History(ctx, id) ([]Record, error)
Rollback(ctx, revision) error
```

`Injection` / `Search` 默认排除 `withheld`/`forgotten`；`SearchOptions{At time.Time, IncludeSuperseded bool}` 做时间点解析。

### 5.3 两层召回

- write unit（每日/每 session）一次生成 `summary` record + `fact` records；
- 检索先命中 summary，再带入 child facts；
- 词法检索（grep/BM25/FTS5）为默认；`VectorIndex` 仅作为可选后端；
- recency/decay 只影响排序，不改变事实的时序有效性。

### 5.4 安全与修复

- 写入来源必须带 `source.type` / `trust`；外部内容默认 quarantine；
- `derived_from` 形成 lineage，支持 MemSurgeon 式“沿派生关系成组修复”；
- 每次写入记 digest + revision，支持 `Rollback`；
- 共享 scope 不允许 LLM extractor 看到其他 owner 的记录；
- memory pack 注入前可审计（来源、顺序、是否含 untrusted）。

### 5.5 评测

先建小评测集，再决定是否上向量：

- **control**：Incognito / Forget / Withhold 是否被遵守；
- **currency**：新事实是否覆盖旧事实，旧事实是否仍可解释；
- **resolution**：实体歧义、时间点查询、证据不足时 abstain；
- **poison**：外部内容→记忆→后续会话的传播率；
- **cost**：注入字节数、写入 token、检索延迟。

## 6. 分期

**P0（已落地，保持现有 API 兼容）**

- `memory/.ledger/events.jsonl` append-only ledger：稳定 ID、provenance、revision、digest、valid_from/valid_until、status、supersedes/derived_from；
- `MEMORY.md` / daily 文件改为 ledger 的投影视图，`Curate` / `Dream` / `Capture` 不再破坏历史；
- `Forget`（redact + 从视图移除）、`Purge`（硬删）、`Withhold` / `Release`、`RollbackCurated`、`History` / `Record` / `HistoryForPath`；
- `Incognito`（session-scoped，`WithSession` 传入）；
- `SearchOptions.At` / `IncludeSuperseded`，`InjectionOptions.At`；
- `Forget` / `Withhold` / `Purge` / `Release` / `Rollback` 全部经过 Authorizer；
- 测试覆盖 revision、rollback、redaction、group forget、withhold/release、incognito、capture 不复活已删除内容、时序 supersede。

**P1（已落地）**

1. summary + facts 两层：`Consolidation.Summary` / `Consolidation.Facts`，Dreaming 写入 `KindSummary` / `KindFact`，并在注入时用 summary+facts 替代被覆盖的 raw daily；
2. 检索：BM25 + 30-day recency decay（`SearchOptions.RecencyHalfLife` / `Now`）；FTS5 仍可作为 storage 后端的可选实现，core 不依赖 SQL；
3. 评测：`memory/eval_test.go`（currency、control、poison、pack audit、recency）与 `BenchmarkMemorySearch`。

**P2（已落地）**

1. `memory/vector`：`Embedder` / `Index` 端口、`FlatIndex`、确定性 `HashEmbedder`（测试/本地）；`WithSemanticIndex` 写穿索引、`ReindexSemantic` 从 ledger 重建、Forget/Purge/Erase 级联；
2. `memory/graph.go`：lineage（supersedes/derived_from）、entity timeline、path timeline、related；实体由 host / dreaming 提供，不做模型抽取；
3. `memory/pack.go`：`BuildPack` + `Pack.Audit`（source/trust/order/exclusions），供生成前审计 memory pack。

## 7. 结论

当前 memory v0 **不是“原始”，而是“正确的 v0”**：它把文件契约、隔离、权限、删除级联做对了，也刻意避开了向量和 LLM extractor 两个高风险依赖。

但 2026 年 Q4 的研究表明，下一步不应该先做“更强的检索”，而应该做：

> **可审计的写路径 + 时序/取代语义 + 用户控制 + 摘要/事实两层。**

向量检索仍然可以是 P2 的可选后端；在 DISCERN/DejaVuBench 的证据下，把它当第一优先级反而是倒退。

## 8. 来源

- DISCERN: https://arxiv.org/abs/2611.15729
- Write-Path Reconciliation Leak: https://arxiv.org/abs/2612.12108
- MemCtrl: https://arxiv.org/abs/2612.16892
- SOMem: https://arxiv.org/abs/2612.12580
- MemSurgeon: https://arxiv.org/abs/2612.13381
- MemoryDojo: https://arxiv.org/abs/2611.09721
- MGTM: https://arxiv.org/abs/2612.14626
- Living, Governed Agent Memory: https://arxiv.org/abs/2612.14093
- DejaVuBench: https://arxiv.org/abs/2612.10884
- MADE: https://arxiv.org/abs/2612.12621
- Nomi-Mem: https://arxiv.org/abs/2612.06375
- OPSDM: https://arxiv.org/abs/2612.14993
