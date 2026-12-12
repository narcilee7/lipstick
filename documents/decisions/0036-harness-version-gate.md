# ADR-0036：引擎版本门控 —— SupportedRange 真正生效

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0014](./0014-capability-honesty.md)、[ADR-0033](./0033-transcript-matrix.md)

## 背景

`ProviderInfo.PinnedVersion` / `SupportedRange` 一直存在，也一直是空字符串：driver 在文档里"pin"了版本，代码从不检查。transcript 矩阵能断言脚本引擎版本，但没有门控：真实引擎版本越界时仍会静默启动。

## 决策

1. `harness/version.go`：最小 semver 解析与范围匹配，无外部依赖。
   - `ParseVersion` 从引擎 banner 中取第一个版本形状的 token（`pi 1.2.3`、`codex-cli 0.167.0`、`2.1.0 (Claude Code)`）。
   - `ParseRange` 支持空格分隔的合取：`>=1.2.0 <2.0.0`、`=1.2.3`、`!=1.2.3`、`*`；不做 `^`/`~` 语法糖。
   - 预发布/构建元数据在比较时忽略；不因此接受未知版本。
2. `harness.EnforceVersion(banner, pinned, range)`：
   - 空 range = 未测量，不门控；
   - 越界 → `Start` 失败，错误里包含实际版本、范围与 pin；
   - 显式逃生口 `LIPSTICK_UNSAFE_HARNESS=1`（用户可能知道得比 pin 多，但不能是静默行为）。
3. 三个 driver 在探测版本后、spawn/握手前调用它；失败时终止已启动的子进程。
4. 当前生产的 `PinnedVersion`/`SupportedRange` 仍为空：范围是**测量数据**，在矩阵覆盖到更多引擎版本之前不虚构。机制、测试与矩阵断言已经就位。

## 非目标

- 不引入 semver 库（依赖白名单）。
- 不做按能力项（steering/compaction）的版本差异矩阵；先做整包范围。
- 不做自动降级或自动选择旧引擎。

## 后果

- 填上范围后，越界引擎会在启动时失败，而不是在会话中途以奇怪的方式失败。
- 矩阵测试可以断言"脚本版本落在声明范围内"，使范围与 transcript 同步演进。
- 空范围是显式的"未测量"，不是假装支持。
- 探测的时限可配（`LIPSTICK_PROBE_TIMEOUT`），缺省 15s：5s 是在空闲机器上量出来的，一旦同时跑三个引擎就会误报"引擎坏了"。超时的错误会说明是哪个时限用尽，而不是丢一个 `signal: killed` 让人去怀疑引擎。调用方自带 deadline 时以它为准。
