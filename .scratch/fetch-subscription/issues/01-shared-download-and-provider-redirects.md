# 01: 统一远程下载并收紧 provider 重定向

**What to build:** 远程下载收敛成一套实现，供现有 proxy-providers 下载与之后的 `fetch` 共用。用户通过 `run`/`list`/`check` 读取带远程 provider 的订阅时，正常 provider 继续按原规则下载；如果 provider 的 URL 从 HTTPS 重定向到 HTTP，命令不再跟随降级，而是给出明确失败或 warning，并且不会把请求发到降级后的 HTTP 地址。下载固定使用 `User-Agent: clash.meta`、整个请求 20 秒超时、32 MiB 响应上限、不自动重试、最多 10 跳重定向、标准 TLS 校验且没有跳过校验的选项；允许 HTTP 到 HTTPS 与同协议重定向，拒绝 HTTPS 到 HTTP；所有错误和 warning 都不包含 URL 及其查询参数。HTTP 环境代理保持生效。

**Blocked by:** None（可以立即开始）

**Status:** ready-for-agent

- [ ] 共享下载原语具备上述 HTTP 边界；`fetch` 之后的票直接复用它。
- [ ] 现有远程 provider 下载改走该原语；正常下载、override、循环引用、file/inline provider 与 token 脱敏不回归。
- [ ] provider 的 URL 遇到 HTTPS→HTTP 重定向时失败，不请求降级后的地址；初始 HTTP 或 HTTP→HTTPS 重定向仍可用。
- [ ] 默认下载客户端 20 秒超时、32 MiB 上限，不重试；不增加跳过 TLS 校验或自定义请求头的入口。
- [ ] 测试用注入的 HTTP 客户端与本机 TLS/HTTP 测试服务器覆盖：降级拒绝、正常重定向、UA、状态码、上限、超时、不重试、TLS 校验失败与 URL 脱敏。
- [ ] 错误与 warning 不泄漏 URL 中的 token 或响应正文。
- [ ] `make test` 全绿且不需要内核或外网。
