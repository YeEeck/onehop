# 02: onehop fetch 把订阅存到当前目录

**What to build:** 新增 `onehop fetch <订阅链接>`：从订阅链接下载并做轻量结构校验，确认是 mihomo/Clash 订阅后，把原始响应字节保存为当前目录的 `./subscription.yaml`（权限 0600）。合法结构是 YAML 映射，且 `proxies` 为非空列表或 `proxy-providers` 为非空映射；HTML 登录/错误页、base64 通用订阅、空响应、仅 `rules` 的 YAML 等都失败，不产生目标文件。目标已存在时，在发出任何 HTTP 请求前拒绝；本票还没有 `-o` 和 `--force`。成功后 stdout 打印“已保存: ./subscription.yaml”与“下一步: onehop check -c ./subscription.yaml”两行，不自动运行 `check` 或 `run`，不展开 provider，也不打印节点数量或 provider warning。命令恰好接受一个位置 URL，显式带 `http://` 或 `https://`；缺少/多余参数或 URL 非法为用法错误退出 2，运行期失败退出 1，成功退出 0。usage/help 增加 `fetch` 用法。

**Blocked by:** 01

**Status:** ready-for-agent

- [ ] `onehop fetch` 子命令与 help 文案上线；`run`/`list`/`check` 依然只接受本地 `-c`。
- [ ] 位置 URL 恰好一个且显式带 http(s)；缺少、多余或非法 URL 返回用法错误退出 2。
- [ ] 成功时把原始响应字节原样保存为当前目录的 `./subscription.yaml`，权限 0600；stdout 恰好输出约定的两行，路径提示正确，不自动执行 `check` 或 `run`。
- [ ] 结构校验只检查 YAML 映射和 `proxies`/`proxy-providers` 的非空结构；不展开或下载 provider，不解析节点字段，不转换 base64。
- [ ] 非 YAML、空响应、HTML 页面、base64 通用订阅、仅 `rules` 的 YAML、两项为空或类型不符时失败，错误说明只接受 mihomo/Clash YAML 订阅，不留下文件。
- [ ] 下载、非 2xx、超时、超限、校验或写入失败返回运行期错误（退出 1），不留下目标文件；错误与输出不含 URL、token 或响应正文。
- [ ] 默认目标已存在时在发起网络请求前报错，不覆盖已有内容。
- [ ] 从 CLI 入口用本机 `httptest` 服务器、临时当前目录与捕获的 stdout/stderr 覆盖上述行为；`make test` 全绿且不访问外网。
