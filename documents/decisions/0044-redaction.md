# ADR-0044：遮蔽是安全带，不是防线

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0038](./0038-connectors.md)、[ADR-0030](./0030-credentials-and-apiversion.md)、[ADR-0026](./0026-event-model-v2.md)、[ADR-0041](./0041-oauth-first-authorization.md)

## 背景

事件日志是逐字存储的：`tool_call` 的结果、模型说的话、引擎的原始帧（`Raw`）、错误信息、网关审计的详情。这些都是**设计如此**——回放要能回答"它到底做了什么"。

问题是同一条设计让一个 shell 命令变成永久留痕：

```
#4 tool_call bash started  {"command":"printenv PANTRY"}
#5 tool_call bash completed banana-bread-42
```

模型不需要有恶意，它只需要"帮我确认这个变量设上了"。同一条路还通向 `env`、`cat ~/.aws/credentials`、用户贴进聊天的密码、以及连接器 token 被当作 curl 参数写进命令里。事件日志随后被 `sessions show`、`--json`、`state export`（导出包里还有 `credentials.json`）反复读取。

## 决策

### 1. 一个卡点，两处生效

遮蔽发生在 `host.publish`：**落库之前、广播之前**。落库和实时流不能对"说了什么"有两套答案，否则终端里已经打出去的值，日志里却看不见——排查时无法对应。

### 2. 已知值优先，形状兜底

- **已知值**：`credential.ResolveTracked` 在解析 `${secret:…}` 时报告"这个值来自哪个 secret"，compose 就地登记进 `redact.Redactor`（只在内存）。agent env、连接器 env/header、环境 MCP 的 env/header 都走这条路；**HTTP 连接器在建立时登记一次**，不是等第一个请求——值从会话开始就存在，早于第一帧的事件也必须被覆盖。刷新出来的新 token 在解析时同样登记。
- **形状兜底**：用户自己贴进 prompt 的密钥没有任何登记点，所以还有一组形状：`Bearer …`、`xox?-`、`ghp_/github_pat_`、`ntn_`、`sk_live_`、`AKIA…`、PEM 私钥。保留 `Bearer ` 前缀，让那行仍然读得出是什么。
- **base64 形态**：`printenv TOKEN | base64` 只差一个管道，所以已知值的 base64 也登记。这是**唯一**额外覆盖的变形。

替换成 `[redacted:pantry]`：保留**是哪个 secret**，丢掉值。事故里"哪个"是有用的，"是什么"不需要出现在日志里。

### 3. 网关审计用同一个 Redactor

IM 入站文本落在审计事件里，而人在聊天里贴密码。`serve` 因此**整进程一个** Redactor：会话登记的值，网关审计也认。两个 Redactor 会出现"对话里被遮蔽、关于它的审计条目里却印出来"的荒谬情况。

### 4. 明确它挡不住什么（写进 README 级的话）

实测过一次失败的尝试：

```
#8 tool_call bash completed 0000000 b a n a n a - b r e a d - 4 2 \n ...
```

`od -c` 用空格把值拆开，任何"值匹配"都抓不到。同理还有 hex、逐字符打印、加密后输出、写进图片再贴回来。

**所以：遮蔽挡事故，不挡对抗。** 对抗的答案是沙箱和策略引擎，不是日志后处理。以为"日志已经脱敏了"就可以随便分享，是对这条 ADR 最常见的误读，因此这句放在最前面。

其他不做的：不改用户的 memory 文件（那是用户数据，改就是损坏）；不加密落盘（那是另一个议题）；不遮蔽 `state export` 里的 `credentials.json`（导出本来就含密钥，命令和文档都写着）。

## 非目标

- **不做可逆脱敏/令牌化**：日志要能被人读懂，映射表本身就是新的密钥库。
- **不做熵检测**（"这看起来像随机串"）：误报会把正常文本变成洞，而人不会再看第二眼。
- **不在驱动层遮蔽**：驱动只管翻译协议；策略只有一个地方。
- **不追任意变形**：见 §4。

## 后果

- 定义里带 `${secret:…}` 的 agent，其值不会再以明文进入事件日志、实时流、回放输出或审计。
- 用户贴进聊天/命令的常见凭据形状会被替换成形状标签（`[redacted:github]`）。
- 一次实测（真 pi、真模型）：`printenv PANTRY` 的结果是 `[redacted:pantry]`，`sessions show` 干净，`grep -a` 数据库文件 **0 次**命中原值；`od -c` 那条仍然命中——限制被现场演示了一遍。

## 测试

| 不变量 | 位置 |
| --- | --- |
| 已知值、base64 形态、形状各自被替换，标签保留名称 | `redact/redact_test.go` |
| 无值时不动文本；短值不登记；nil Redactor 是 no-op | 同上 |
| 事件同时遮蔽 payload 与 `Raw`；**没命中时 payload 保持原类型**（消费者无感） | 同上 |
| 解析器报告哪些值来自 secret store | `credential/` |
| 一次真会话里：**SQLite 文件字节**不含值，事件里含标签 | `compose/redact_test.go`（grep 磁盘，不只查内存） |
| 连接器在建立时就登记（不等第一个请求） | 同上 |
| 网关审计条目被遮蔽，但判定（kind/outcome）不变 | `gateway/edge/audit_test.go` |
| `redact` 是契约包：传递依赖里没有第三方 | `internal/archtest` |
