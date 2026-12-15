# 04: 把订阅下载写进 README

**What to build:** 只看 README 的人能完整学会用 `onehop fetch <订阅链接>` 下载订阅：默认写入当前目录的 `./subscription.yaml`、`-o/--output`、`--force`、旗标写在 URL 之前、成功输出与下一步提示。README 还要说明：只接受 mihomo/Clash YAML 及轻量结构校验的范围；不做 base64 转换、不展开或下载 provider、更严格的校验用 `onehop check`；文件权限 0600、父目录必须存在、原子替换与符号链接处理；下载边界（固定 UA、http/https、重定向最多 10 跳且拒绝 HTTPS 降级、TLS 校验、20 秒、32 MiB、不重试、URL 脱敏、环境代理）；现有远程 provider 下载也遵循同一套降级规则；以及明确不做的功能（自动更新、批量下载、从 stdin 读取、自定义请求头、跳过 TLS 校验等）。术语与 `CONTEXT.md` 一致。

**Blocked by:** 01、02、03

**Status:** ready-for-agent

- [ ] README 用法部分包含 `fetch` 的语法、示例、选项表（`-o/--output`、`--force` 及其默认行为）。
- [ ] README 说明成功输出的两行、路径显示方式和不会自动执行 `check`/`run`。
- [ ] README 说明校验范围（YAML 映射 + 非空 `proxies` 或 `proxy-providers`；不展开 provider；不转换 base64；`check` 负责严格校验）。
- [ ] README 说明文件与覆盖安全：默认文件名、0600、不创建父目录、冲突时先于网络请求报错、`--force` 的原子替换与符号链接语义、失败保留旧文件。
- [ ] README 说明下载边界与 provider 下载收紧 HTTPS 到 HTTP 降级的现有行为变化。
- [ ] README 列出本次明确不做的事项，并与实现、help 输出逐项核对。
- [ ] 文档术语与 `CONTEXT.md` 一致（使用“订阅”“订阅链接”，不把它们与“配置文件”或 provider 的 URL 混用）。
- [ ] 不修改任何源码。
