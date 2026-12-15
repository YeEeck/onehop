# onehop

onehop 从一份完整的 mihomo / Clash 订阅里挑出一个节点，在本机开一个 HTTP + SOCKS5 混合代理端口。这个文件是本项目的词汇表：只记录本项目特有的概念，不记录通用编程概念。

## Language

### 订阅

**订阅**：
一份完整的 mihomo/Clash YAML 文档，onehop 从中读取节点；它不同于 onehop 为内核生成的运行配置，其中的 rules、proxy-groups 等不属于 onehop 的节点模型。
_Avoid_: 配置文件、订阅配置

**订阅链接**：
指向一份完整订阅的 HTTP(S) URL。它是订阅的来源，不是订阅本身，也不同于只提供部分节点的 proxy-provider URL。
_Avoid_: 机场链接、订阅地址、provider URL

### 基础

**节点**：
订阅里一条可选的出站条目，来自订阅的 `proxies` 或 `proxy-providers` 并被平铺成一行。
_Avoid_: 线路、服务器、代理

**内核**：
真正建立连接的那个 mihomo 进程。onehop 始终把它当可发信号的外部子进程跑，从不链接它。
_Avoid_: 引擎、core 进程（`backend` 是包名，不是领域词）

**控制接口**：
内核对回环暴露的 REST 接口，端口与 secret 每次启动重新生成，用完即弃。
_Avoid_: API、controller（在代码里是包名，不是领域词）

### 度量

**握手延迟**：
从本机向节点 `server:port` 建立 TCP 连接、完成三次握手的耗时，包含域名解析。
_Avoid_: ping、节点延迟、TCP 延迟、RTT

**经节点延迟**：
内核穿过某个节点向测试目标发出一个 HTTP 请求所测得的耗时。它不改变当前选中的节点，也不重启内核。
_Avoid_: 测速、真实延迟、url-test、实际延迟

**测试目标**：
经节点延迟所请求的那个 URL。
_Avoid_: 测速地址、探测地址、target URL

**UDP 传输节点**：
以 UDP/QUIC 为唯一传输的节点类型，对它做 TCP 握手没有意义，因此握手延迟不适用。
_Avoid_: UDP 节点、特殊协议节点

**失效**：
一条经节点延迟结果是由一个已经停止的内核产出的，因此不再代表当前内核。
_Avoid_: 过期、陈旧、stale
