package mihomo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"onehop/internal/backend"
	"onehop/internal/state"
	"onehop/internal/subscription"
)

const (
	// readyTimeout is how long the control API gets to answer after spawn.
	readyTimeout = 15 * time.Second
	// terminateGrace is how long a SIGTERM gets before SIGKILL.
	terminateGrace = 5 * time.Second
	// killGrace bounds the wait after SIGKILL.
	killGrace = 2 * time.Second
	// logTailBytes is how much core log to attach to a startup failure.
	logTailBytes = 4096

	// RuntimeFileName and LogFileName are the files onehop manages in DataDir.
	RuntimeFileName = "runtime.yaml"
	LogFileName     = "mihomo.log"
)

// Backend runs an external mihomo process.
//
// v1 never links mihomo as a library: the binary is either carried alongside
// onehop or unpacked from an embedded core, and always invoked as a child
// process. That keeps onehop a static, dependency-free binary and keeps the
// failure surface where it can be seen.
type Backend struct {
	binary string
}

// New returns a Backend that will invoke the given mihomo binary.
func New(binary string) (*Backend, error) {
	if binary == "" {
		return nil, errors.New("mihomo 路径为空")
	}
	if err := CheckCore(binary); err != nil {
		return nil, err
	}
	return &Backend{binary: binary}, nil
}

// Binary reports the resolved core path.
func (b *Backend) Binary() string { return b.binary }

// Name identifies this backend in the UI.
func (b *Backend) Name() string { return "mihomo" }

// Start renders a minimal config, spawns mihomo, and waits for its control
// API before returning.
func (b *Backend) Start(ctx context.Context, spec backend.Spec) (backend.Instance, error) {
	if len(spec.Nodes) == 0 {
		return nil, errors.New("没有可用的节点")
	}
	if spec.DataDir == "" {
		return nil, errors.New("数据目录为空")
	}
	if _, err := state.EnsureDir(spec.DataDir); err != nil {
		return nil, err
	}

	selected := spec.Selected
	if selected == "" {
		selected = spec.Nodes[0].Name
	}

	runtimePath := filepath.Join(spec.DataDir, RuntimeFileName)
	cfg, err := subscription.BuildConfig(spec.Nodes, subscription.RuntimeOptions{
		Port:           spec.Port,
		Listen:         spec.Listen,
		AllowLAN:       spec.AllowLAN,
		ControllerPort: spec.ControllerPort,
		Secret:         spec.Secret,
		Selected:       selected,
		DNSPort:        spec.DNSPort,
		Resolution:     spec.Resolution,
	})
	if err != nil {
		return nil, err
	}
	if err := state.WritePrivateFile(runtimePath, cfg); err != nil {
		return nil, err
	}

	logPath := filepath.Join(spec.DataDir, LogFileName)
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, state.FileMode)
	if err != nil {
		return nil, fmt.Errorf("打开内核日志失败: %w", err)
	}

	cmd := exec.Command(b.binary, "-d", spec.DataDir, "-f", runtimePath)
	cmd.Dir = spec.DataDir
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	setProcessGroup(cmd)

	if err := cmd.Start(); err != nil {
		logFile.Close()
		return nil, fmt.Errorf("启动 mihomo 失败: %w", err)
	}

	inst := &instance{
		cmd:         cmd,
		controller:  newController(spec.ControllerPort, spec.Secret),
		proxyAddr:   displayAddr(spec.Listen, spec.Port),
		logPath:     logPath,
		runtimePath: runtimePath,
		done:        make(chan struct{}),
		group:       subscription.ProxyGroupName,
	}

	go func() {
		err := cmd.Wait()
		inst.mu.Lock()
		inst.waitErr = err
		inst.mu.Unlock()
		_ = logFile.Close()
		close(inst.done)
	}()

	if err := inst.controller.waitReady(ctx, readyTimeout, inst.exitErr); err != nil {
		_ = inst.Stop(context.Background())
		return nil, fmt.Errorf("%w\n--- mihomo 日志尾部 ---\n%s", err, tail(logPath, logTailBytes))
	}
	return inst, nil
}

// instance is one running mihomo process.
type instance struct {
	cmd         *exec.Cmd
	controller  *controller
	proxyAddr   string
	logPath     string
	runtimePath string
	group       string

	done chan struct{}

	mu       sync.Mutex
	waitErr  error
	stopping bool
}

// ProxyAddr is the address clients point at.
func (i *instance) ProxyAddr() string { return i.proxyAddr }

// PID is the OS process id of the core.
func (i *instance) PID() int {
	if i.cmd == nil || i.cmd.Process == nil {
		return 0
	}
	return i.cmd.Process.Pid
}

// LogPath is where the core writes its log.
func (i *instance) LogPath() string { return i.logPath }

// RuntimeConfigPath is the generated config the core was started with.
func (i *instance) RuntimeConfigPath() string { return i.runtimePath }

// Select switches the PROXY group to node without restarting the core.
func (i *instance) Select(node string) error {
	return i.controller.selectNode(context.Background(), i.group, node)
}

// MeasureRelay sends one request from the core through node to target and
// reports how long it took, implementing backend.Relay. It neither switches the
// selected node nor restarts the core: the running core has every node
// registered, so any of them can be measured as it is.
func (i *instance) MeasureRelay(ctx context.Context, node, target string, timeout time.Duration) (time.Duration, error) {
	return i.controller.measureDelay(ctx, node, target, timeout)
}

// WatchTraffic streams the core's 实时流量 samples, implementing
// backend.Traffic. The controller address and secret stay inside this package:
// the session only sees samples.
func (i *instance) WatchTraffic(ctx context.Context, emit func(backend.TrafficSample)) error {
	return i.controller.watchTraffic(ctx, emit)
}

// Exited reports whether the core process has ended.
func (i *instance) Exited() bool {
	select {
	case <-i.done:
		return true
	default:
		return false
	}
}

// Stop asks the core to exit, escalating to SIGKILL if it does not.
func (i *instance) Stop(ctx context.Context) error {
	i.mu.Lock()
	if i.stopping {
		i.mu.Unlock()
		return nil
	}
	i.stopping = true
	i.mu.Unlock()

	if i.cmd == nil || i.cmd.Process == nil {
		return nil
	}
	select {
	case <-i.done:
		return nil
	default:
	}

	if err := terminate(i.cmd); err != nil {
		// Fall through to the kill path rather than failing the shutdown.
		_ = i.cmd.Process.Kill()
	}

	select {
	case <-i.done:
		return nil
	case <-ctx.Done():
	case <-time.After(terminateGrace):
	}

	_ = i.cmd.Process.Kill()
	select {
	case <-i.done:
		return nil
	case <-time.After(killGrace):
		return errors.New("mihomo 未能在超时内停止")
	}
}

// exitErr reports a startup failure, or nil while the core is still running.
func (i *instance) exitErr() error {
	select {
	case <-i.done:
		i.mu.Lock()
		err := i.waitErr
		i.mu.Unlock()
		if err == nil {
			return errors.New("mihomo 提前退出")
		}
		return fmt.Errorf("mihomo 提前退出: %w", err)
	default:
		return nil
	}
}

func displayAddr(listen string, port int) string {
	host := listen
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	return host + ":" + strconv.Itoa(port)
}

// tail returns up to max trailing bytes of a file, for error reporting.
func tail(path string, max int64) string {
	file, err := os.Open(path)
	if err != nil {
		return "(无法读取内核日志)"
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return "(无法读取内核日志)"
	}
	start := info.Size() - max
	if start < 0 {
		start = 0
	}
	if _, err := file.Seek(start, 0); err != nil {
		return "(无法读取内核日志)"
	}
	data, _ := io.ReadAll(file)
	return string(data)
}
