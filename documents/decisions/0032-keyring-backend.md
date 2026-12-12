# ADR-0032：凭证后端 —— OS keyring 与文件后端同端口

- 日期：2026-12-12
- 状态：accepted
- 关联：[ADR-0030](./0030-credentials-and-apiversion.md)

## 背景

ADR-0030 落地了 `${secret:name}` 与本地 0600 文件 store，但架构原本指定 OS keyring 为默认后端。文件 store 是底线，不是终点。

## 决策

1. `credential.KeyringStore` 实现同一个 `Store` 端口，底层用 `99designs/keyring`（macOS Keychain、Linux Secret Service/keyctl、Windows Credential Manager）。
2. 选择方式：`LIPSTICK_CREDENTIAL_BACKEND=keyring|file`（缺省 file）。一个环境变量而不是新配置文件：后端是部署属性，不是 agent 定义。
3. `credential.Open(stateDir)` 是唯一入口；compose 与 `lipstick secrets` 都走它，不各自选择后端。
4. 测试用 `keyring.NewArrayKeyring` 注入，不在 CI 里触碰真实系统钥匙串（会弹窗/依赖桌面会话）。
5. 错误映射：`keyring.ErrKeyNotFound` → `credential.ErrNotFound`，端口不泄露后端错误。

## 非目标

- 不改变 secret 引用的语义与 digest 规则（仍见 ADR-0030）。
- 不做 keyring 的解锁/超时交互处理：失败原样上报。
- 不做多后端回退（keyring 不可用时不悄悄退回文件）。

## 后果

- 桌面/笔记本部署可以把 token 放进系统钥匙串；服务器部署继续用 0600 文件。
- 两种后端共享同一套测试形态与调用点，切换不需要改定义或代码。
