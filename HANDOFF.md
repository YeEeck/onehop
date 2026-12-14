# onehop 开发交接提示词

你接手的是一个新项目：**onehop**。

项目目录：`D:\project\onehop`（Windows；当前只有 README、HANDOFF、.gitignore，等待搭建代码）。
已有原型参考：`D:\Code\chore\normal\mihomo-tui`，这是之前写的可运行原型，包含订阅解析、最小配置生成、mihomo 进程管理、Bubble Tea TUI 和测试。请把它当作参考实现，不要直接无脑复制；按下面的规格重构到 `D:\project\onehop`。

## 1. 产品目标

做一个面向 Linux 服务器的迷你 Go 工具：读取一份完整的 mihomo/Clash 订阅 YAML，平铺出其中所有代理节点，忽略订阅里的规则和分组；用户在终端里选择一个节点，程序在指定端口启动一个本地 HTTP + SOCKS5 混合代理（mihomo 的 `mixed-port`）。

核心命令：

```bash
onehop list -c ./airport.yaml
onehop run  -c ./airport.yaml -p 7890
```

`onehop run` 进入全屏 TUI：

- 平铺显示所有节点名称、类型、服务器地址
- `/` 搜索
- `Enter`：未启动时启动；已启动时切换节点
- `s`：停止 / 启动
- `r`：重启
- `q`：退出（默认停止 mihomo；`--keep` 时保留）
- 默认代理监听 `127.0.0.1:7890`，支持 `--listen`、`--port`、`--allow-lan`

`onehop list` 是非交互模式，输出所有节点；`--json` 输出机器可读格式。
`onehop check` 只解析并检查订阅，不启动代理。

## 2. 技术栈

- Go 1.22+（原型使用 Go 1.25.2 编写，可以向下调整依赖版本）
- YAML：`gopkg.in/yaml.v3`
- TUI：`github.com/charmbracelet/bubbletea` + `github.com/charmbracelet/lipgloss`
- 宽度处理：`github.com/mattn/go-runewidth`
- 目标：Linux amd64 / arm64，`CGO_ENABLED=0` 静态二进制
- 开发机是 Windows；可以用 `GOOS=linux GOARCH=amd64` 交叉编译，但 Windows 上无法直接交互测试 TUI

## 3. 必须遵守的设计

### 3.1 只提取节点，不保留规则

解析完整 YAML 后，只保留：

- 顶层 `proxies`
- `proxy-providers` 里的节点
  - `type: inline`：读 `payload`
  - `type: file`：相对主配置文件目录解析，读 provider 文件
  - `type: http/s`：下载并解析，带超时和大小限制
  - 应用 `override` 里的 `additional-prefix` / `additional-suffix`，其他字段透传
- 节点重名时追加 ` #2`、` #3`，保证 mihomo 配置里名字唯一
- 缺 `name` / `type` / `server` / `port` 的条目跳过并给出 warning

明确忽略：

- `rules`
- `proxy-groups`
- `rule-providers`
- `dns`
- `listeners`
- 订阅里的 `mixed-port` / 端口设置
- provider 的 `filter` / `exclude-filter`（目标是“所有可用节点”，默认不筛）

节点原始字段必须原样保留，不要逐个协议重新拼装；这样所有 mihomo 协议都能直接工作。

### 3.2 生成最小运行配置

写一个独立的 `BuildConfig`，生成类似：

```yaml
mixed-port: 7890
allow-lan: false
bind-address: 127.0.0.1
mode: rule
log-level: warning
external-controller: 127.0.0.1:<随机空闲端口>
secret: <随机字符串>
profile:
  store-selected: true
proxies:
  - <原始节点 1>
  - <原始节点 2>
proxy-groups:
  - name: PROXY
    type: select
    proxies: [<选中的节点名>, <其他节点名>...]
rules:
  - MATCH,PROXY
```

要求：

- 唯一规则是 `MATCH,PROXY`，不出现订阅里的任何规则名
- 选中节点放在 `PROXY.proxies` 第一位
- controller 只监听 `127.0.0.1`，随机 secret，不要暴露
- 运行配置写入 `~/.local/share/onehop/runtime.yaml`，权限 `0600`
- 数据目录权限 `0700`

### 3.3 后端抽象

v1 只实现外部 mihomo 进程，但代码里要留 backend 接口，方便以后加 sing-box：

```go
type Backend interface {
    Start(ctx context.Context, spec Spec) (Instance, error)
}

type Instance interface {
    ProxyAddr() string
    Select(node string) error
    Stop(ctx context.Context) error
}
```

v1 启动方式：

```text
mihomo -d <dataDir> -f <runtime.yaml>
```

- 查找 mihomo：`--core` 优先，其次 `MIHOMO_BIN`、`PATH`、`./mihomo`、`/usr/local/bin/mihomo`、`/usr/bin/mihomo`
- 启动后轮询 `GET http://127.0.0.1:<controller>/version`，带 `Authorization: Bearer <secret>`，超时 10–15 秒
- 切换节点用 `PUT /proxies/PROXY`，body `{"name": "..."}`
- 退出时默认发 SIGTERM 并等待，超时再 kill
- 启动失败时把 mihomo 日志尾部带进错误信息

v1 不要嵌入 mihomo，也不要引入 sing-box；只预留接口。

### 3.4 TUI

- 全屏 alternate screen
- 顶部：标题、节点数、配置文件路径、端口、监听地址
- 中间：平铺节点列表，显示序号、节点名、类型、`server:port`
- 当前运行中的节点用 `●` 标记
- 底部：状态行 + 快捷键
- 搜索模式：`/` 进入，输入过滤，`Enter` 完成，`Esc` 清除
- 操作过程中显示“正在启动 / 正在切换 / 正在停止”，不要让 UI 卡住
- 用 `tea.Cmd` 异步执行 mihomo 启停和切换
- 退出时如果没有 `--keep`，先停止 mihomo 再退出

### 3.5 安全与边界

- 默认只监听 `127.0.0.1`
- `--allow-lan` 必须显式开启；不要默认监听 `0.0.0.0`
- 代理端口没有认证；文档里要明确风险
- 不要打印节点密码、UUID、订阅 token
- 运行配置包含凭据，权限必须 `0600`
- 不修改用户的原始订阅文件

## 4. 验收标准

- `onehop list -c testdata/sample.yaml` 能列出全部节点，包括 provider 节点
- `onehop run -c testdata/sample.yaml -p 7890` 能打开 TUI
- 选中节点后，`http://127.0.0.1:7890` 和 `socks5://127.0.0.1:7890` 都可用
- 生成配置里只有 `MATCH,PROXY`，没有订阅的规则和分组
- 切换节点不需要重启 mihomo
- `q` 退出后 mihomo 停止；`--keep` 时保留并打印 PID / 地址
- `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build` 成功
- 至少覆盖：
  - YAML 解析
  - provider 文件 / inline / 重名处理
  - 最小配置生成
  - 真实 mihomo `-t` 校验（有 `MIHOMO_TEST_BIN` 时）
  - 进程启动 / 切换 / 停止（有 `MIHOMO_TEST_BIN` 时）

## 5. 当前可参考的原型

路径：`D:\Code\chore\normal\mihomo-tui`

已有：

- `internal/subscription/parse.go`：解析 `proxies` / `proxy-providers`，支持 inline/file/http、override、重名处理
- `internal/subscription/config.go`：生成最小配置
- `internal/core/core.go`：mihomo 启停、controller 就绪检测、节点切换
- `internal/tui/tui.go`：Bubble Tea 列表、搜索、启动/切换/停止
- `main.go`：`run` / `list` / `check` 命令
- `testdata/sample.yaml`：示例订阅
- 测试：解析、provider、配置生成、TUI 渲染、真实 mihomo `-t` 和进程集成测试

原型的测试结果：

- Windows 上编译通过
- `mihomo -t` 用 mihomo 1.19.35 校验通过
- `core.Start` / `Select` / `Stop` 在 Windows 上实测通过
- Linux 二进制尚未交叉编译

注意：原型模块名是 `mtui`，目录和命令名都要改成 `onehop`；原型的 `go.mod` 一开始用了较高的 Go 版本，接管时请改成 `go 1.22` 并降低依赖版本到兼容版本。

## 6. 第一步做什么

1. 在 `D:\project\onehop` 初始化 `go mod init onehop`
2. 按上面结构建立 `cmd/onehop`、`internal/subscription`、`internal/backend`、`internal/backend/mihomo`、`internal/tui`、`internal/core`
3. 把原型里的解析、配置生成、进程管理、TUI 重构迁移过来，命令名改为 `onehop`
4. 补 `Makefile` / 构建脚本，交叉编译 linux-amd64 / linux-arm64
5. 跑测试，生成 `dist/onehop-linux-amd64`、`dist/onehop-linux-arm64`
6. 写 README（安装、mihomo core 来源、端口、SSH 隧道、安全边界）
7. 不要修改 `D:\Code\chore\normal\proxy-split` 或用户现有代理配置

## 7. 不要做的事

- 不要实现规则引擎
- 不要做 systemd 服务
- 不要做 TUN
- 不要在 v1 嵌入 mihomo 或 sing-box
- 不要把代理端口默认开到 `0.0.0.0`
- 不要把节点密码 / token 写进日志
- 不要在未确认的情况下删除原型目录

沟通语言：中文。先给可运行的骨架和测试，再迭代体验。
