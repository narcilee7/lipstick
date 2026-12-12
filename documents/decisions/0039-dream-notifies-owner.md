# ADR-0039：记忆整合有变化时，先开口告诉主人

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0019](./0019-dreaming.md)、[竞品缺口对照](../research/2026-12-12-competitive-gaps.md) G2

## 背景

dreaming 会改记忆，但只写进文件和操作者日志。主人不在一轮对话里，所以看不到。品类里的「在世」是 Agent 先开口，而不是等人再问一句。

## 决策

1. `memory.DreamResult.Notice` 带着 dreamer 新写下的那一行摘要。没有新摘要时为空。
2. `gateway.NotifyPrincipal` 把一段文字推到该 principal 绑定的每个 handle。按 DM 寻址（终端绑定仍是终端面）。不能主动推的通道进现有 outbox，不报错。没有绑定的 principal 是安静，不是失败。
3. `serve` 的 dream 循环只在 `Changed` 时调用它。跳过和没有变化不发。正文优先用 `Notice`（前缀 `Memory:`），否则是 `Memory consolidated.`
4. 推送失败只记日志，不打断下一轮整合。

## 非目标

- 不在进程被杀之后补发「我回来了」。那需要启动时的重绑通知，不是这一轮。
- 不让 dream 自己决定什么时候找人。触发仍是 `--dream-every`，开口只是结果的投递。
- 不把整份 MEMORY.md 推出去。主人听到的是一行。

## 后果

- 开着 dreaming 的 daemon，记忆真正变了的时候，已配对的主人会在原来的通道上收到一句。
- 没配对、或这次没改到记忆，仍然安静。
