# ADR-0033：Transcript 矩阵 —— 用脚本化引擎跑真实 driver

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0029](./0029-harness-conformance.md)、[ADR-0014](./0014-capability-honesty.md)

## 背景

ADR-0029 建立了引擎无关的 conformance（能力声明、run 流形状、provider 生命周期），但 transcript 回放仍分散在各 driver 包内，且没有"版本"这个维度：脚本化的帧属于哪个引擎版本、driver 的版本探测是否与之一致，没有断言。

## 决策

`harness/conformance` 增加 transcript 矩阵测试：

1. 测试二进制自身作为脚本化引擎（`TestMain` + 环境变量选择 `pi`/`codex`），通过 `os.Executable()` 交给真实 driver 的 `Path`。
2. 引擎帧是最小但真实的线协议：
   - Pi：JSONL `prompt` 响应 + `message_update` + `agent_end` + `agent_settled`；
   - Codex：JSON-RPC `initialize` / `thread/start` / `turn/start` + `turn/started` / delta / `turn/completed`。
3. 每个引擎声明自己的版本（Pi 走 `--version`，Codex 走 `initialize.serverInfo`），测试断言 `system_init.HarnessVersion` 与脚本一致，且 `pong` delta 被解码。
4. 同一套 `RunProviderSuite` 再跑一遍生命周期。

Claude 暂不在矩阵内：其 control 握手正在本树中重构，包内测试继续覆盖当前帧；稳定后按同一模式加入。

## 非目标

- 不录制真实引擎的完整会话（需要 pin 的二进制与语料）；脚本矩阵只覆盖驱动解码与契约，不覆盖模型行为。
- 不做按 semver 区间的版本门控（`SupportedRange` 仍为空）；矩阵断言的是"版本如实上报"，这是门控的前提。
- 不模拟 CLI 的认证/模型选择。

## 后果

- "换一个版本引擎还成立吗"第一次有可执行的落点：脚本引擎版本与 driver 报告不一致时矩阵失败。
- 新增引擎的接入清单变成：实现 driver、写最小脚本帧、加入矩阵。
- 真实二进制仍由各自的 transcript 测试与手工联调覆盖，避免把 CI 绑在模型凭据上。
