# ADR-0020：HTTP/SSE 面 —— 状态、回放、发送、审批

- 日期：2026-12-12
- 状态：accepted
- 关联：[架构 v2](../../archirecture/2026-12-12-v2.md) §3.2、[ADR-0017](./0017-serve.md)

## 背景

架构把 HTTP API 列为 Gateway 的四个面之一（REST + SSE），但一直没有实现：web/外部系统无法查询会话、订阅事件或从浏览器/脚本发送一回合。

## 决策

1. 新包 `gateway/httpapi`，只做传输：路由、身份、策略仍在 gateway；会话组合仍在 pipeline。依赖通过窄端口注入（Sink / Approver / Store / EventLog / Subscribe）。
2. 端点：
   - `GET /healthz`
   - `GET /api/sessions?agent=<id>`
   - `GET /api/sessions/{id}/events?from=<seq>`（回放 JSON）
   - `GET /api/sessions/{id}/events?from=<seq>&follow=1`（SSE：先回放 durable，再 live）
   - `POST /api/sessions/{id}/messages`（`{"text"}` → Sink）
   - `POST /api/sessions/{id}/approvals/{approvalID}`（`{"decision","reason"}` → Approver）
3. 安全默认：无 token 时只接受 loopback；绑定非 loopback 而无 token 在 `Listen` 阶段直接拒绝。有 token 时用 Bearer。
4. 回放是审计真相，live 是视图：hub 对每个订阅者非阻塞投递，拥塞时丢弃实时帧（durable 仍可从日志补），不允许慢客户端阻塞会话泵。
5. 先 `Listen` 再 `ServeListener`：端口冲突在启动时失败，不藏在 goroutine 里。

## 非目标

- 不做鉴权体系（token 之外）、不做 WebSocket、不做 CORS UI、不做 ACP（另一处 ingress）。
- 不做 live 流的多路复用连接：每会话一条 SSE。

## 后果

- `serve --http-addr 127.0.0.1:7777` 即可用 curl/浏览器观测与操作；`--http-token` 后可以跨机器暴露。
- SSE 的重复抑制按 seq 游标；回放与 live 的重叠不会双发。
