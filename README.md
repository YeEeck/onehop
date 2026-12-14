# onehop

从一份完整的 mihomo / Clash 订阅里挑出一个节点，在本机开一个 HTTP + SOCKS5 混合代理端口。

```bash
onehop list -c ./airport.yaml
onehop run  -c ./airport.yaml -p 7890
```

设计上只做一件事：**把订阅里的节点平铺出来，让你选一个，然后只跑这一个节点。**

订阅里的 `rules`、`proxy-groups`、`rule-providers`、`dns`、`listeners` 一律忽略。生成的运行配置里只有你选的节点、一个 `PROXY` 选择组，和唯一一条 `MATCH,PROXY`。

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

只解析、只报告节点数量与警告，不启动任何东西。适合先确认订阅没坏。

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
| `q` | 退出（默认停掉内核） |
| `Esc` | 清除搜索 |

运行时中选中的节点前面有 `●`。切换节点走 mihomo 的 controller API（`PUT /proxies/PROXY`），**不会重启进程**。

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

一切都在一个目录里：

```text
~/.local/share/onehop/          # 0700（遵循 $XDG_DATA_HOME）
├── runtime.yaml                # 0600，生成的运行配置，停止时删除
├── mihomo.log                  # 0600，内核日志
└── bin/mihomo                  # 0700，仅 bundled 版本存在
```

- `runtime.yaml` 含节点凭据，权限 `0600`，**内核停止时立即删除**。
- 不写 `/etc`、不装 systemd unit、不需要 root。
- 卸载：`rm -rf ~/.local/share/onehop`，完事。
- 原始订阅文件只读，永不修改。

## 安全边界

- **代理端口没有认证。** mihomo 的 mixed-port 接受任何能连上它的客户端。默认只听回环正是因为这个。
- `--listen` 只要不是回环地址（`0.0.0.0`、具体网卡 IP、`::`），就必须显式给 `--allow-lan`，否则直接拒绝启动。这条不只是防手滑：mihomo 在 `allow-lan` 关闭时会忽略 `bind-address` 强行绑 `127.0.0.1`，不拦的话界面会显示一个实际没在监听的地址。
- controller API 只在 `127.0.0.1` 上、带随机 secret，不对外。
- 日志与终端输出都不打印节点密码、UUID、订阅 token；provider URL 里的 token 也被从错误信息里剥掉。
- 退出时会发 `SIGTERM` 给整个进程组，超时再 `SIGKILL`；`SIGHUP`（比如 SSH 断线）也会触发停止，不留孤儿进程。

## 实现要点

- **只搬字段，不重拼协议。** 节点原始映射原样透传，onehop 不认识任何协议细节，所以 mihomo 支持什么它就能用什么。
- **重名去冲突。** 同名的第二个节点变成 `名字 #2`，第三个 `#3`。
- **provider override。** 支持 `additional-prefix` / `additional-suffix`（逐字拼接，不 trim），其余字段透传到节点上；provider 专属字段（如 `proxy-name`）不会污染节点。
- **后端抽象。** `internal/backend` 定义 `Backend` 与 `Instance` 两个接口，TUI 和 CLI 都不认识 mihomo。v1 只有 `internal/backend/mihomo` 一个实现；要接 sing-box，新增一个实现即可，不改上层。
- **进程管理。** 启动后轮询 `GET /version`（`Authorization: Bearer <secret>`）判断就绪；失败时把内核日志尾部拼进错误信息。

## 测试

```bash
make test            # 单元测试，不需要内核
make integration     # 需要真实 mihomo
```

覆盖面：

- YAML 解析、provider（inline / file / http）、override、重名、循环引用、token 不外泄
- 最小配置生成：只有 `MATCH,PROXY`、选中节点排第一、订阅端口被覆盖、协议字段原样保留
- TUI：渲染、搜索、光标、Enter/启动/切换、`q` 停内核、`--keep` 不停内核
- 会话状态机：启动/切换/停止/重启、运行配置清理
- 真实 mihomo（需要 `MIHOMO_TEST_BIN` 或 `bin/mihomo`）：`mihomo -t` 校验生成的配置、真实进程启动 → 切换 → 停止、端口确实被占用再释放

## 非目标

v1 不做：规则引擎、TUN、systemd 服务、多节点同时运行、订阅自动更新、GUI。

## 与交接文档的一处偏离

`HANDOFF.md` 原本要求"v1 只调用外部 mihomo，不要嵌入"。按后续明确的设计要求（尽量不依赖部署机上的 mihomo），onehop 增加了**自带内核**的能力：内核可以被压进二进制、运行时解压执行。

注意这仍然不是"嵌入"——onehop 从不用 Go 链接 mihomo，它始终管的是一个可观测、可发信号的子进程。改的只是内核**从哪来**，不是**怎么跑**。
