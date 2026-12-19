// Command onehop picks one node out of a mihomo/Clash subscription and runs it
// as a local HTTP + SOCKS5 proxy.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/x/ansi"

	"onehop/internal/backend"
	"onehop/internal/backend/mihomo"
	"onehop/internal/core"
	"onehop/internal/state"
	"onehop/internal/subscription"
	"onehop/internal/tui"
)

// version is a var, not a const, so -ldflags "-X main.version=..." can
// actually take effect. (A const silently ignores -X.)
var version = "0.1.1"

// exitCode lets command functions choose a process exit status.
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit %d", int(e)) }

func main() {
	if err := dispatch(os.Args[1:]); err != nil {
		var code exitCode
		if errors.As(err, &code) {
			os.Exit(int(code))
		}
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
}

func dispatch(args []string) error {
	if len(args) == 0 {
		usage()
		return exitCode(2)
	}

	command, rest := args[0], args[1:]
	switch command {
	case "run":
		return cmdRun(rest)
	case "list":
		return cmdList(rest)
	case "check":
		return cmdCheck(rest)
	case "fetch":
		return cmdFetch(rest)
	case "version", "-v", "--version":
		fmt.Printf("onehop %s (%s/%s)\n", version, runtime.GOOS, runtime.GOARCH)
		return nil
	case "help", "-h", "--help":
		usage()
		return nil
	default:
		// Allow "onehop -c sub.yaml" as shorthand for run.
		if strings.HasPrefix(command, "-") {
			return cmdRun(args)
		}
		fmt.Fprintf(os.Stderr, "未知命令 %q\n\n", command)
		usage()
		return exitCode(2)
	}
}

const usageText = "onehop — 从 mihomo/Clash 订阅里挑一个节点，在本机开一个混合代理端口\n\n" +
	"用法:\n" +
	"  onehop run    -c <订阅.yaml> [-p 7890] [选项]   全屏选择节点并启动代理\n" +
	"  onehop list   -c <订阅.yaml> [--json]           列出解析到的全部节点\n" +
	"  onehop check  -c <订阅.yaml>                    只解析、不启动\n" +
	"  onehop fetch  [-o <文件路径>] [--force] <订阅链接>  下载订阅（默认 ./subscription.yaml）\n" +
	"  onehop version                                  显示版本\n\n" +
	"run 选项:\n" +
	"  -c, --config <path>      订阅 YAML 文件（必填）\n" +
	"  -p, --port <n>           混合代理端口（默认 7890；0 = 自动分配）\n" +
	"      --listen <addr>      监听地址（默认 127.0.0.1）\n" +
	"      --allow-lan          允许局域网访问；仅在明确需要时开启\n" +
	"      --core <path>        mihomo 内核路径（默认自动查找，含随包内核）\n" +
	"      --data-dir <path>    运行数据目录（默认 ~/.local/share/onehop）\n" +
	"      --keep               退出时保留内核，并打印 PID 与代理地址\n" +
	"      --test-url <url>     经节点延迟的测试目标（默认 https://www.google.com/generate_204）\n" +
	"      --test-timeout <d>   经节点延迟的单次超时（默认 5s）\n" +
	"      --no-provider        不下载 http(s) proxy-providers\n" +
	"      --max-depth <n>      proxy-providers 递归深度（默认 4）\n\n" +
	"list / check 选项:\n" +
	"  -c, --config <path>      订阅 YAML 文件（必填）\n" +
	"      --json               输出 JSON\n" +
	"      --no-provider        不下载 http(s) proxy-providers\n" +
	"      --max-depth <n>      proxy-providers 递归深度（默认 4）\n\n" +
	"fetch 选项:\n" +
	"  -o, --output <path>      保存路径（默认 ./subscription.yaml；可以为相对路径、绝对路径或当前目录外路径；父目录须已存在，不会自动创建）\n" +
	"      --force              覆盖已存在的目标（下载与校验成功后才会原子替换；目标不能是目录，符号链接替换链接本身）\n\n" +
	"fetch 说明:\n" +
	"  只接受一个显式带 http:// 或 https:// 的订阅链接；选项写在订阅链接之前\n" +
	"  只接受 mihomo/Clash YAML 订阅（YAML 映射，且 proxies 为非空列表或 proxy-providers 为非空映射）\n" +
	"  原样保存响应字节，权限 0600；默认不覆盖任何已存在目标（普通文件、目录、符号链接）\n" +
	"  带 --force 时先完整下载并通过结构校验，再替换目标；网络、校验或写入失败时保留旧目标且不残留临时文件\n" +
	"  不自动执行 check 或 run；成功后打印保存路径与下一步命令提示（-o 时显示用户给出的路径文本）\n\n" +
	"示例:\n" +
	"  onehop fetch https://example.com/subscription\n" +
	"  onehop fetch -o ./airport.yaml --force https://example.com/subscription\n" +
	"  onehop list -c ./airport.yaml\n" +
	"  onehop run  -c ./airport.yaml -p 7890\n"

func usage() { fmt.Print(usageText) }

// commonFlags are shared by every command that reads a subscription.
type commonFlags struct {
	config     string
	noProvider bool
	maxDepth   int
}

func addCommonFlags(fs *flag.FlagSet, c *commonFlags) {
	fs.StringVar(&c.config, "c", "", "订阅 YAML 文件")
	fs.StringVar(&c.config, "config", "", "订阅 YAML 文件")
	fs.BoolVar(&c.noProvider, "no-provider", false, "不下载 http(s) proxy-providers")
	fs.IntVar(&c.maxDepth, "max-depth", 4, "proxy-providers 递归深度")
}

func (c commonFlags) load() (subscription.Result, error) {
	if strings.TrimSpace(c.config) == "" {
		return subscription.Result{}, usageError("必须用 -c/--config 指定订阅 YAML 文件")
	}
	result, err := subscription.LoadFile(c.config, subscription.ParseOptions{
		FetchProviders: !c.noProvider,
		MaxDepth:       c.maxDepth,
	})
	for _, warning := range result.Warnings {
		fmt.Fprintln(os.Stderr, "warning:", warning)
	}
	return result, err
}

func usageError(message string) error {
	fmt.Fprintln(os.Stderr, "错误:", message)
	return exitCode(2)
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	var common commonFlags
	addCommonFlags(fs, &common)

	port := fs.Int("p", 7890, "混合代理端口")
	fs.IntVar(port, "port", 7890, "混合代理端口")
	listen := fs.String("listen", "127.0.0.1", "监听地址")
	allowLAN := fs.Bool("allow-lan", false, "允许局域网访问")
	corePath := fs.String("core", "", "mihomo 内核路径")
	dataDir := fs.String("data-dir", "", "运行数据目录")
	keep := fs.Bool("keep", false, "退出时保留内核")
	relayTarget := fs.String("test-url", core.DefaultRelayTarget, "经节点延迟的测试目标 URL")
	relayTimeout := fs.Duration("test-timeout", core.DefaultRelayTimeout, "经节点延迟的单次超时")

	_ = fs.Parse(args)

	// Safety rail: anything outside loopback must be explicit.
	//
	// This also keeps the UI honest. mihomo ignores bind-address while
	// allow-lan is off and forces 127.0.0.1, so accepting "--listen 192.168.x.x"
	// without --allow-lan would leave the header advertising an address nothing
	// is listening on.
	if !*allowLAN && !core.IsLoopbackListen(*listen) {
		return usageError("--listen " + *listen + " 不是回环地址；代理端口没有认证，且 mihomo 在未开启 allow-lan 时会强制绑到 127.0.0.1。若确实要监听该地址，请显式加 --allow-lan")
	}

	result, err := common.load()
	if err != nil {
		return err
	}

	dir := *dataDir
	if dir == "" {
		dir, err = state.DefaultBaseDir()
		if err != nil {
			return err
		}
	}
	if _, err := state.EnsureDir(dir); err != nil {
		return err
	}

	resolvedCore, err := mihomo.FindCore(*corePath, dir)
	if err != nil {
		return err
	}
	engine, err := mihomo.New(resolvedCore)
	if err != nil {
		return err
	}

	if *port == 0 {
		*port, err = core.FreePort()
		if err != nil {
			return fmt.Errorf("无法分配代理端口: %w", err)
		}
	}
	if err := core.CheckPort(*listen, *port); err != nil {
		return err
	}

	configPath, err := filepath.Abs(common.config)
	if err != nil {
		configPath = common.config
	}

	session, err := core.NewSession(core.Options{
		Backend: engine,
		Spec: backend.Spec{
			DataDir:    dir,
			Listen:     *listen,
			Port:       *port,
			AllowLAN:   *allowLAN,
			Nodes:      result.Nodes,
			Resolution: result.Resolution,
			Selected:   result.Nodes[0].Name,
		},
		RuntimeConfigPath: filepath.Join(dir, mihomo.RuntimeFileName),
		RelayTarget:       *relayTarget,
		RelayTimeout:      *relayTimeout,
	})
	if err != nil {
		return err
	}

	// Anything that ends this process without going through the TUI must still
	// take the core down with it, otherwise a dropped SSH session leaves an
	// orphan proxy holding the port.
	stopOnSignal(session, *keep)
	defer func() {
		if *keep {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = session.Stop(ctx)
	}()

	outcome, err := tui.Run(tui.Options{
		Session:    session,
		ConfigPath: configPath,
		Listen:     *listen,
		Port:       *port,
		CoreName:   engine.Name(),
		AllowLAN:   *allowLAN,
		KeepOnExit: *keep,
		Warnings:   result.Warnings,
	})
	if err != nil {
		return fmt.Errorf("TUI 出错: %w", err)
	}

	if outcome.Running && outcome.Kept {
		fmt.Printf("代理仍在运行: http://%s  socks5://%s\n", outcome.State.ProxyAddr, outcome.State.ProxyAddr)
		if outcome.State.PID > 0 {
			fmt.Printf("PID: %d\n", outcome.State.PID)
		}
		if outcome.State.LogPath != "" {
			fmt.Printf("日志: %s\n", outcome.State.LogPath)
		}
		if outcome.State.PID > 0 {
			fmt.Printf("停止: kill %d\n", outcome.State.PID)
		}
	}
	return nil
}

// stopOnSignal tears the core down when the process is asked to go away.
func stopOnSignal(session *core.Session, keep bool) {
	if keep {
		return
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-signals
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		_ = session.Stop(ctx)
		os.Exit(130)
	}()
}

func cmdList(args []string) error {
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	var common commonFlags
	addCommonFlags(fs, &common)
	asJSON := fs.Bool("json", false, "以 JSON 输出")
	_ = fs.Parse(args)

	result, err := common.load()
	if err != nil {
		return err
	}
	// Summaries carry no credentials, so printing them is always safe.
	summaries := subscription.Summarize(result.Nodes)

	if *asJSON {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(summaries)
	}

	nameWidth, typeWidth := 0, 0
	for _, node := range result.Nodes {
		nameWidth = maxInt(nameWidth, ansi.StringWidth(node.Name))
		typeWidth = maxInt(typeWidth, ansi.StringWidth(node.Type))
	}

	fmt.Printf("共 %d 个节点\n", len(result.Nodes))
	for i, node := range result.Nodes {
		fmt.Printf("%3d  %s  %s  %s\n",
			i+1,
			padRight(node.Name, nameWidth),
			padRight(node.Type, typeWidth),
			node.Address(),
		)
	}
	return nil
}

func cmdCheck(args []string) error {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	var common commonFlags
	addCommonFlags(fs, &common)
	_ = fs.Parse(args)

	result, err := common.load()
	if err != nil {
		return err
	}
	fmt.Printf("OK: 解析到 %d 个节点；rules / proxy-groups / rule-providers / listeners 已忽略（hosts/dns 仅在节点 server 依赖时沿用）\n", len(result.Nodes))
	return nil
}

func padRight(text string, width int) string {
	text = ansi.Truncate(text, width, "…")
	if gap := width - ansi.StringWidth(text); gap > 0 {
		return text + strings.Repeat(" ", gap)
	}
	return text
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
