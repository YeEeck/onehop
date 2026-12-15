# onehop

从一份完整的 mihomo / Clash 订阅里挑出一个节点，在本机开一个 HTTP + SOCKS5 混合代理端口。

```bash
onehop list -c ./airport.yaml
onehop run  -c ./airport.yaml -p 7890
```

手里只有订阅链接时，先用 `onehop fetch` 下载成订阅（默认 `./subscription.yaml`），再把保存路径交给 `-c`。

设计上只做一件事：**把订阅里的节点平铺出来，让你选一个，然后只跑这一个节点。**

订阅里的 `rules`、`proxy-groups`、`rule-providers`、`dns`、`listeners` 一律忽略。生成的运行配置里只有全部节点、一个 `PROXY` 选择组（你选的那个排第一），和唯一一条 `MATCH,PROXY`。节点全部写进配置是为了切换时不必重启内核，但真正在用的永远只有 `PROXY` 里选中的那一个。

---

## 安装

### 从源码构建

```bash
git clone <repo> && cd onehop
make test        # 纯单元测试，不需要内核、不需要网络
make dist        # dist/onehop-linux-amd64、dist/onehop-linux-arm64
```

Windows 开发机没有 `make`，用等价的 PowerShell 脚本：

```powershell
./scripts/build.ps1 -Task all      # test + 交叉编译
./scripts/build.ps1 -Task dist     # 只交叉编译
```

产物是静态二进制（`CGO_ENABLED=0`），不依赖 glibc，直接 `scp` 到服务器就能跑。

### 自带内核的单文件版本

默认构建不包含内核，运行时向外查找 mihomo。如果你想**一个文件拷到服务器就能用、服务器上什么都不用装**：

```bash
make dist-bundled
# dist/onehop-linux-amd64-bundled
# dist/onehop-linux-arm64-bundled
```

内核会被 gzip 后编进二进制，首次运行时解压到 `~/.local/share/onehop/bin/mihomo`（0700），之后复用。校验用 `mihomo.stamp`，换版本会自动重新解压。

## mihomo 内核从哪来

`onehop` 不链接 mihomo，它始终把内核当**子进程**跑：

```text
mihomo -d <dataDir> -f <dataDir>/runtime.yaml
```

所以内核可以来自任何地方。查找顺序（先找自带，再找主机）：

| 顺序 | 位置 | 说明 |
| --- | --- | --- |
| 1 | `--core <path>` | 显式指定，优先级最高 |
| 2 | `$ONEHOP_CORE` / `$MIHOMO_BIN` | 环境变量 |
| 3 | onehop 同目录下的 `mihomo` | 解压即用的目录布局 |
| 4 | `~/.local/share/onehop/bin/mihomo` | 自带内核解压的位置 |
| 5 | `$PATH` | 主机已安装 |
| 6 | `./mihomo` | 当前目录 |
| 7 | `/usr/local/bin/mihomo`、`/usr/bin/mihomo` | 常见安装位置 |

**内核版本**：`v1.19.35`。

**获取方式**：`make core` / `scripts/fetch-core.sh` 通过 Go 模块代理 `github.com/metacubex/mihomo` **从源码构建**，而不是下载 GitHub Releases 资产。这样做的好处是：版本被 go.sum 的校验数据库钉死、在被墙的网络上也能拿到、并且编出来的内核和 onehop 目标架构完全一致。

> 注意：mihomo 采用 GPL-3.0。若分发 bundled 版本，请一并遵守其许可证（附带许可证文本并提供对应源码）。不放内核的默认构建不受此影响。

## 用法

`run`、`list`、`check` 只接受通过 `-c` 指定的本地订阅；远程 `proxy-providers` 仍按各自现有规则下载并展开（`--no-provider` 可禁用）。手里只有订阅链接时，先用 `onehop fetch` 下载成订阅，再把保存路径交给 `-c`。

### `onehop fetch`

```bash
onehop fetch https://example.com/subscription
onehop fetch -o ./airport.yaml --force https://example.com/subscription
```

把订阅链接指向的 mihomo/Clash 订阅保存成一份本地订阅，然后继续用现有的 `-c` 流程。下载不依赖内核，也不需要 root 权限。语法：

```text
onehop fetch [-o <文件路径>] [--force] <订阅链接>
```

- 只接受一个显式带 `http://` 或 `https://` 且包含主机名的订阅链接；缺少或多余的位置参数、以及无法解析、不是 http/https 或缺少主机名的链接，都按用法错误退出。
- 选项必须写在订阅链接之前；写在链接之后会按多余位置参数报用法错误。

| 选项 | 默认 | 说明 |
| --- | --- | --- |
| `-o, --output` | `./subscription.yaml` | 保存路径（不是目录）。相对路径相对当前工作目录解析，也可以是绝对路径或当前目录外的路径；成功输出原样显示你给出的路径文本，不补 `./`、不转成绝对路径。父目录必须已存在，不会自动创建。 |
| `--force` | `false` | 下载与结构校验都成功后原子替换已存在的目标；目标不能是目录。替换符号链接时只替换链接本身。 |

**成功输出与退出码。** 成功时 stdout 恰好两行（下例为默认路径），stderr 为空；带 `-o` 时两行都显示你给出的路径文本：

```text
已保存: ./subscription.yaml
下一步: onehop check -c ./subscription.yaml
```

`fetch` 只负责下载，不会自动执行 `check` 或 `run`，不启动内核，也不打印节点数量、provider 警告或其他内容。退出码：成功 `0`；用法错误（缺少/多余位置参数、订阅链接不合法、`-o` 为空、未知旗标或旗标值非法）`2`；运行失败（目标冲突、路径错误、下载/HTTP/超时/超限、结构校验失败、保存失败）`1`。错误写 stderr，成功信息写 stdout。

**校验范围。** 只看响应字节，不看 `Content-Type`：内容必须是一个 YAML 映射，且 `proxies` 是非空列表或 `proxy-providers` 是非空映射（满足一项即可）。空响应、无效 YAML、顶层不是映射、只有 `rules` 的文档、HTML 登录/错误页、base64 通用订阅，以及 `proxies` 或 `proxy-providers` 为空或类型不符，都会在保存前被拒绝；错误会说明 onehop 只接受 mihomo/Clash YAML 订阅，不回显响应正文或订阅链接。这是轻量结构校验：不检查节点字段，不展开、不下载、不解析 provider 目标，也不改写 provider 引用，所以只含非空 `proxy-providers` 的订阅也能通过。更严格的节点与 provider 校验由 `onehop check -c` 负责。`fetch` 不做 base64 或其他客户端订阅格式的转换。

**保存内容。** 原样保存响应字节：不重新序列化、不删除注释或未知字段、不裁剪空白、不改写 provider 引用；文件名也不从 `Content-Disposition` 或订阅链接推导，默认固定为 `subscription.yaml`。保存的文件权限为 `0600`，即使覆盖了权限更宽的旧文件也会收紧到 `0600`。

**目标路径与覆盖。** 默认目标是当前工作目录的 `subscription.yaml`，成功输出显示为 `./subscription.yaml`。目标是目录（不论是否带 `--force`）、父目录不存在或父路径不是目录时直接失败，且不发起网络请求；未带 `--force` 时任何已存在的目标条目（普通文件、目录、符号链接）都按冲突处理，同样在任何请求发出前失败。下载、校验或保存失败都不会创建或留下未完成的目标，也不会修改已有目标。带 `--force` 时先完整下载并通过结构校验，再把内容写入目标同目录的临时文件、设置权限 `0600`、关闭，最后重命名替换目标；只有替换前所有步骤都成功才会替换，下载、校验、写入（含关闭）失败都会保留旧目标并清理临时文件。替换是原子的：读取者看到的要么是旧目标，要么是完整的新目标。`--force` 替换符号链接时只替换链接本身，不写链接指向的文件；未带 `--force` 时符号链接同样算冲突。`--force` 下目标尚不存在时直接创建。

**下载边界。** 只使用 GET，固定发送 `User-Agent: clash.meta`，不支持自定义请求头；只接受 2xx，非 2xx 只报状态码，不回显响应体。整个请求（含重定向与读取响应体）20 秒超时，响应体超过 32 MiB 失败。onehop 自己不做应用层重试：超时、网络错误和 5xx 都不会触发它重新发送请求。但 onehop 沿用 Go 默认传输（环境中的 `HTTP_PROXY` / `HTTPS_PROXY` / `NO_PROXY` 及小写形式等代理设置依赖它继续生效，因此不会关闭 keep-alive 或替换默认传输），Go 的标准传输在复用的 keep-alive 连接失败等情况下可能透明地重放幂等 GET；这不是 onehop 的应用层重试，测试也只验证应用层不重试。最多跟随 10 跳重定向，允许 HTTP→HTTPS、同协议和跨主机重定向，但拒绝 HTTPS→HTTP 降级，且不会请求降级目标。TLS 证书按标准校验，没有跳过校验的开关。订阅链接（含查询参数与用户信息）不会出现在 stdout、stderr、错误信息或警告中。

**远程 provider 下载。** 现有 `proxy-providers` 的远程（`type: http` / `https`）下载也使用同一套下载规则（固定 `User-Agent: clash.meta`、20 秒超时、32 MiB 上限、不做应用层重试、URL 脱敏，并同样拒绝 HTTPS→HTTP 降级）。对用户可见的既有行为有三处变化：一是以前会继续跟随的 HTTPS→HTTP 降级重定向，现在会明确失败（失败发生在请求降级目标之前）；二是重定向上限从 Go 默认的最多跟随 9 跳（第 10 跳前停止）改为显式的 10 跳；三是 provider 的 URL 现在与订阅链接共用同一套 http(s) + 主机名校验，不合格（如非 http(s) 或缺少主机名）时在发请求前按 `provider URL 无效` 失败，而旧实现中部分这类地址会到请求阶段才以传输错误失败。除此之外，provider 行为保持原样：下载失败仍按既有 provider 措辞成为 warning 或最终错误（如 `provider URL 无效`、`下载 provider 失败: HTTP 401`、`读取 provider 响应失败`、`provider 超过 32 MiB 上限`），override、循环引用检测、去重与 provider URL 的 token 脱敏都不变。这里的 provider URL 是 `proxy-providers` 的下载地址，不是订阅链接。

**不提供。** 不自动更新或记住订阅链接，不批量下载，不从标准输入读取订阅链接，不把订阅链接作为 `run`/`list`/`check` 的输入（它们仍然只接受通过 `-c` 指定的本地订阅）；不支持自定义请求头或 User-Agent、跳过 TLS 校验（没有 `--insecure`）、可配置的超时/重试/大小上限；不提供 `--json` 或其他机器可读输出，不把响应写到 stdout；不转换 base64，`fetch` 本身不展开、下载、快照或改写 `proxy-providers`（`run`/`list`/`check` 仍会按各自规则下载并展开远程 provider），不自动创建父目录。

### `onehop list`

```bash
onehop list -c ./airport.yaml
onehop list -c ./airport.yaml --json
```

列出`proxies` 与 `proxy-providers`（inline / file / http）里的全部节点。输出只有名字、类型、`server:port` —— 不会打印密码、UUID 或订阅 token。

### `onehop check`

```bash
onehop check -c ./airport.yaml
```

只解析订阅并报告节点数量与警告，不启动任何东西。适合先确认订阅没坏；`fetch` 之后也用它做更严格的节点与 provider 校验。默认会下载并展开远程 provider（`--no-provider` 禁用，`--max-depth` 限制递归深度）。

### `onehop run`

```bash
onehop run -c ./airport.yaml -p 7890
```

进入全屏 TUI：

| 按键 | 作用 |
| --- | --- |
| `↑` `↓` / `j` `k` | 移动 |
| `PgUp` `PgDn` `g` `G` | 翻页 / 首尾 |
| `/` | 搜索（匹配名字、类型、服务器） |
| `Enter` | 未启动时启动；已启动时切换节点 |
| `s` | 停止 / 启动 |
| `r` | 重启 |
| `t` | 测光标所在的节点 |
| `T` | 测当前可见的全部节点（有搜索时就是搜出来的那些） |
| `o` | 在订阅原顺序与「按经节点延迟升序」之间切换 |
| `q` | 退出（默认停掉内核） |
| `Esc` | 搜索态下清除搜索；其余时候取消正在进行的批量测试 |

运行时中选中的节点前面有 `●`。切换节点走 mihomo 的 controller API（`PUT /proxies/PROXY`），**不会重启进程**。

### 两项延迟

按 `t` / `T` 测过的节点会得到两个数字，画在列表行右侧、按阈值着色：

| 列 | 测什么 | 需要内核 |
| --- | --- | --- |
| 握手 | 本机到节点 `server:port` 的 TCP 握手耗时，含域名解析 | 不需要 |
| 经节点 | 内核穿过该节点向测试目标发出一个 HTTP 请求的耗时 | 需要 |

握手延迟与内核无关：没启动也能测，停掉内核之后数字照样留着。经节点延迟只能问内核，所以内核没在跑时这一列是 `—`、状态栏写"需要先启动内核"，按测试键不会替你启动内核。测试目标默认 `https://www.google.com/generate_204`，经节点超时默认 `5s`，见 `--test-url` / `--test-timeout`；握手一侧固定 3 秒，不受它们影响。

`--test-timeout` 有一个内核侧的天花板：延迟端点把超时按 **16 位有符号整数**解析（上限 32767），所以 `60s` 与 `32.767s` 对内核是同一件事，再长它也不会等。onehop 按这个上限截断之后再发给内核，因此写超过约 32 秒的预算不会报错，只是不会更长。

着色：握手 < 50ms 绿、< 150ms 黄、其余红；经节点 < 100ms 绿、< 300ms 黄、其余红。`…` 正在测，`✗` 测失败（原因在状态栏），`—` 是还没有数字（没测过、内核没在跑，或这一列不适用）。停掉内核后已有的经节点数字变暗（失效），内核再启动时回到未测，握手数字不受影响。终端不足 100 列时只留经节点一列，节点名不会被压到 10 列以下。

状态栏是两段：左边是刚发生的事（`正在测试 42/300`、`已启动`、`已取消测试`、错误），右边常显**光标节点**的两个读数，形如 `握手 12ms · 经节点 245ms`，没测的格子写 `—`。用方向键换节点、按 `o` 排序、任何一个结果落地，右边都会跟着变，不必先按 `t`；这两个读数不依赖终端宽度，行不够宽时被截短的是左边那句提示。

UDP 传输节点（`hysteria2`、`tuic` 等）以 UDP 为唯一传输，TCP 握手对它说明不了任何事，所以握手一列是 `—` 而不是 `✗`：标成失败会冤枉一个可能好用的节点。它照常测经节点。名单在 `internal/probe` 里只有一处，是"onehop 不认识任何协议细节"的唯一例外；没列进去的类型一律照常拨一次 TCP，宁可多测一次，也不误判。

### 批量测试

`T` 测的是当前可见的那些行，所以先用 `/` 把范围缩小再按 `T`，就只有搜出来的节点会被测。握手与经节点分两阶段排队，同时最多 16 个握手、4 个经节点：经节点低得多，因为它的每一条都要让内核向真实机场节点开一条隧道，跑快了容易被机场限速。握手失败的节点不再测经节点。

进度写在状态栏（`正在测试 42/300`），`Esc` 取消，已经测出来的数字留着；再按一次测试键等于取消并重来。批量跑着的时候方向键、搜索、Enter 照常可用，测延迟不切换当前节点，也不启动或重启内核。

### 选项

| 选项 | 默认 | 说明 |
| --- | --- | --- |
| `-c, --config` | — | 订阅 YAML（必填） |
| `-p, --port` | `7890` | 混合代理端口；`0` = 自动分配 |
| `--listen` | `127.0.0.1` | 监听地址 |
| `--allow-lan` | `false` | 允许局域网访问 |
| `--core` | 自动 | mihomo 路径 |
| `--data-dir` | `~/.local/share/onehop` | 运行数据目录 |
| `--keep` | `false` | 退出 TUI 时保留内核，并打印 PID 与代理地址 |
| `--test-url` | `https://www.google.com/generate_204` | 经节点延迟的测试目标 |
| `--test-timeout` | `5s` | 经节点延迟的单次超时；内核按 16 位有符号整数解析，上限 32.767s |
| `--no-provider` | `false` | 不下载 http(s) provider |
| `--max-depth` | `4` | provider 递归深度 |

## 端口

| 端口 | 地址 | 用途 |
| --- | --- | --- |
| `7890`（可改） | `127.0.0.1` | **代理端口**，HTTP 与 SOCKS5 共用同一个口 |
| 随机 | `127.0.0.1` | mihomo controller，每次启动随机分配 |
| — | — | controller 的 secret 每次启动随机生成（24 字节 hex） |

controller 只监听回环、只用一次、secret 不落盘到用户可见处，用完即弃。

验证代理是否可用：

```bash
curl -x http://127.0.0.1:7890 https://ifconfig.me
curl -x socks5h://127.0.0.1:7890 https://ifconfig.me
```

## 在服务器上用，从本地走 SSH 隧道

服务器上的代理默认只监听 `127.0.0.1`，外部连不上 —— 这是有意的。要让本机浏览器/命令行用上它，走 SSH 隧道，不要把端口暴露到公网：

```bash
ssh -N -L 7890:127.0.0.1:7890 user@your-server
```

然后本地照常使用 `http://127.0.0.1:7890` 和 `socks5h://127.0.0.1:7890`。

常见客户端配置：

```bash
# git
git config --global http.proxy http://127.0.0.1:7890

# curl
export https_proxy=http://127.0.0.1:7890 http_proxy=http://127.0.0.1:7890
```

服务器上如果全程在 ssh 会话里操作，可以配合 `tmux`，这样断线不会带走 TUI：

```bash
tmux new -s onehop
onehop run -c ./airport.yaml
# Ctrl-b d 脱离
```

## 文件与清理

运行时数据都在一个目录里：

```text
~/.local/share/onehop/          # 0700（遵循 $XDG_DATA_HOME）
├── runtime.yaml                # 0600，生成的运行配置，停止时删除
├── mihomo.log                  # 0600，内核日志
└── bin/mihomo                  # 0700，仅 bundled 版本存在
```

- `runtime.yaml` 含节点凭据，权限 `0600`，**内核停止时立即删除**。
- 不写 `/etc`、不装 systemd unit、不需要 root。
- 卸载：`rm -rf ~/.local/share/onehop`，完事。
- `run`、`list`、`check` 对 `-c` 指向的订阅只读，永不修改；只有 `fetch --force` 会替换已有目标，且仅在下载与结构校验都成功后替换。
- `fetch` 默认不写入这个数据目录：订阅保存到当前目录的 `./subscription.yaml`，或用 `-o` 指定路径，权限 `0600`。

## 安全边界

- **代理端口没有认证。** mihomo 的 mixed-port 接受任何能连上它的客户端。默认只听回环正是因为这个。
- `--listen` 只要不是回环地址（`0.0.0.0`、具体网卡 IP、`::`），就必须显式给 `--allow-lan`，否则直接拒绝启动。这条不只是防手滑：mihomo 在 `allow-lan` 关闭时会忽略 `bind-address` 强行绑 `127.0.0.1`，不拦的话界面会显示一个实际没在监听的地址。
- controller API 只在 `127.0.0.1` 上、带随机 secret，不对外。
- 日志与终端输出都不打印节点密码、UUID、订阅 token；`fetch` 的订阅链接（含查询参数与用户信息）和远程 provider 的 URL（含 token）都不会出现在 stdout、stderr 或错误信息里。
- `fetch` 与远程 provider 下载共用同一套边界：固定 `User-Agent: clash.meta`、标准 TLS 校验（没有跳过校验的开关）、20 秒超时、32 MiB 上限、不做应用层重试（Go 标准传输对幂等 GET 的透明重放见上文“下载边界”）、最多 10 跳重定向，并拒绝 HTTPS→HTTP 降级；不支持自定义请求头。
- 退出时会发 `SIGTERM` 给整个进程组，超时再 `SIGKILL`；`SIGHUP`（比如 SSH 断线）也会触发停止，不留孤儿进程。

## 实现要点

- **只搬字段，不重拼协议。** 节点原始映射原样透传，onehop 不认识任何协议细节，所以 mihomo 支持什么它就能用什么。
- **重名去冲突。** 同名的第二个节点变成 `名字 #2`，第三个 `#3`。
- **provider override。** 支持 `additional-prefix` / `additional-suffix`（逐字拼接，不 trim），其余字段透传到节点上；provider 专属字段（如 `proxy-name`）不会污染节点。
- **后端抽象。** `internal/backend` 定义 `Backend` 与 `Instance` 两个接口，TUI 和 CLI 都不认识 mihomo。v1 只有 `internal/backend/mihomo` 一个实现；要接 sing-box，新增一个实现即可，不改上层。
- **延迟测量的两条路。** 握手延迟由 `internal/probe` 独立完成：与具体内核无关、不需要内核，换后端也不用改。经节点延迟走运行中内核的控制接口（`GET /proxies/<name>/delay`），是可选的 `backend.Relay` 能力，不实现它的后端只会让这一列显示"不支持"，而不是把 onehop 自己的限制写成节点的失败。
- **进程管理。** 启动后轮询 `GET /version`（`Authorization: Bearer <secret>`）判断就绪；失败时把内核日志尾部拼进错误信息。

## 测试

```bash
make test            # 单元测试，不需要内核
make integration     # 需要真实 mihomo
```

覆盖面：

- YAML 解析、provider（inline / file / http）、override、重名、循环引用、token 不外泄
- 订阅下载：`fetch` 的参数与退出码、结构校验的接受/拒绝、原样保存与 `0600` 权限、默认路径与 `-o`、冲突检查先于网络请求、`--force` 原子替换与失败保留旧目标、符号链接语义、成功输出、URL 与响应正文不外泄
- 共享下载边界：固定 UA `clash.meta`、2xx 判定、32 MiB 上限、超时、应用层不重试、10 跳重定向上限、HTTP→HTTPS 放行、HTTPS→HTTP 降级拒绝（不请求降级目标）、TLS 校验、错误不含 URL；远程 provider 同样拒绝降级并使用共享的 10 跳重定向上限，保留既有错误措辞（`下载 provider 失败`、`provider URL 无效`、`provider 超过 … MiB 上限`），override/循环引用/token 脱敏不回归
- 最小配置生成：只有 `MATCH,PROXY`、选中节点排第一、订阅端口被覆盖、协议字段原样保留
- TUI：渲染、搜索、光标、Enter/启动/切换、`q` 停内核、`--keep` 不停内核
- 会话状态机：启动/切换/停止/重启、运行配置清理
- 延迟：握手探测的耗时与三类失败、UDP 传输节点名单；控制接口延迟端点的参数与响应；会话层在无内核、后端不支持、握手失败三种情况下的取舍；批量的并发上限；TUI 的 `t` / `T` / `o` / `Esc` 与四个状态标记
- 真实 mihomo（需要 `MIHOMO_TEST_BIN` 或 `bin/mihomo`）：`mihomo -t` 校验生成的配置、真实进程启动 → 切换 → 停止、端口确实被占用再释放

## 非目标

v1 不做：规则引擎、TUN、systemd 服务、多节点同时运行、订阅自动更新、GUI。`fetch` 也不做：base64 或其他通用订阅格式转换、批量下载、从标准输入读取订阅链接、自定义请求头或 User-Agent、跳过 TLS 校验、`--json` 等机器可读输出；`fetch` 本身不展开、下载或改写 `proxy-providers`。`run`/`list`/`check` 仍只接受通过 `-c` 指定的本地订阅，不会直接下载订阅链接（远程 `proxy-providers` 仍按各自现有规则下载并展开）。

## 与交接文档的一处偏离

`HANDOFF.md` 原本要求"v1 只调用外部 mihomo，不要嵌入"。按后续明确的设计要求（尽量不依赖部署机上的 mihomo），onehop 增加了**自带内核**的能力：内核可以被压进二进制、运行时解压执行。

注意这仍然不是"嵌入"——onehop 从不用 Go 链接 mihomo，它始终管的是一个可观测、可发信号的子进程。改的只是内核**从哪来**，不是**怎么跑**。
