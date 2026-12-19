package subscription

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

const defaultMaxDepth = 4

// ParseOptions controls how a subscription and its providers are read.
type ParseOptions struct {
	// BaseDir resolves relative provider paths. Defaults to the directory of
	// the subscription file.
	BaseDir string

	// FetchProviders enables downloading http(s) proxy-providers. When false
	// those providers are reported as a warning and skipped.
	FetchProviders bool

	// HTTPClient overrides the client used for proxy-provider downloads. The
	// shared download policy is still applied.
	HTTPClient *http.Client

	// MaxDepth bounds recursive proxy-provider expansion.
	MaxDepth int
}

func (o ParseOptions) withDefaults() ParseOptions {
	if o.MaxDepth <= 0 {
		o.MaxDepth = defaultMaxDepth
	}
	return o
}

// LoadFile reads a subscription from disk and flattens it into nodes.
func LoadFile(path string, opts ParseOptions) (Result, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return Result{}, fmt.Errorf("解析路径失败: %w", err)
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return Result{}, fmt.Errorf("读取订阅失败: %w", err)
	}
	if opts.BaseDir == "" {
		opts.BaseDir = filepath.Dir(abs)
	}
	return ParseBytes(data, opts)
}

// ParseBytes parses a mihomo/Clash document.
//
// Only proxies and proxy-providers are flattened into nodes. Top-level hosts
// and dns are retained as raw maps for resolutionForRuntime; every other
// unknown section (rules, proxy-groups, rule-providers, listeners) is dropped
// on the floor by the decoder.
func ParseBytes(data []byte, opts ParseOptions) (Result, error) {
	opts = opts.withDefaults()

	var doc document
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return Result{}, fmt.Errorf("解析 YAML 失败: %w", err)
	}

	nodes, warnings := collectDocument(doc, opts, map[string]bool{}, 0)
	nodes = dedupeNames(nodes)
	if len(nodes) == 0 {
		return Result{Warnings: warnings}, errors.New("订阅里没有找到任何可用节点")
	}
	return Result{
		Nodes:      nodes,
		Warnings:   warnings,
		Resolution: resolutionFromDocument(doc),
	}, nil
}

// document is the narrow slice of a subscription onehop cares about. Unknown
// top-level keys are simply not decoded, which is how rules and groups vanish.
type document struct {
	Proxies        []map[string]any         `yaml:"proxies"`
	ProxyProviders map[string]proxyProvider `yaml:"proxy-providers"`
	Hosts          any                      `yaml:"hosts"`
	DNS            any                      `yaml:"dns"`
}

type proxyProvider struct {
	Type     string           `yaml:"type"`
	URL      string           `yaml:"url"`
	Path     string           `yaml:"path"`
	Payload  []map[string]any `yaml:"payload"`
	Override map[string]any   `yaml:"override"`
}

func collectDocument(doc document, opts ParseOptions, visited map[string]bool, depth int) ([]Node, []string) {
	var nodes []Node
	var warnings []string

	for i, raw := range doc.Proxies {
		node, ok := nodeFromRaw(normalizeMap(raw))
		if !ok {
			warnings = append(warnings, skipWarning("proxies", i))
			continue
		}
		nodes = append(nodes, node)
	}

	if len(doc.ProxyProviders) == 0 {
		return nodes, warnings
	}

	// Providers are expanded in a stable order so repeated runs produce the
	// same node list, which keeps the TUI and the tests deterministic.
	names := make([]string, 0, len(doc.ProxyProviders))
	for name := range doc.ProxyProviders {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		if depth >= opts.MaxDepth {
			warnings = append(warnings, fmt.Sprintf("proxy-providers[%s]: 递归层级超过 %d，已跳过", name, opts.MaxDepth))
			continue
		}
		providerNodes, providerWarnings, err := collectProvider(name, doc.ProxyProviders[name], opts, visited, depth)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("proxy-providers[%s]: %v", name, err))
			continue
		}
		warnings = append(warnings, providerWarnings...)
		nodes = append(nodes, providerNodes...)
	}
	return nodes, warnings
}

func collectProvider(name string, provider proxyProvider, opts ParseOptions, visited map[string]bool, depth int) ([]Node, []string, error) {
	switch strings.ToLower(strings.TrimSpace(provider.Type)) {
	case "inline":
		var nodes []Node
		var warnings []string
		for i, raw := range provider.Payload {
			node, ok := nodeFromRaw(normalizeMap(raw))
			if !ok {
				warnings = append(warnings, skipWarning(fmt.Sprintf("proxy-providers[%s].payload", name), i))
				continue
			}
			nodes = append(nodes, applyOverride(node, provider.Override))
		}
		return nodes, warnings, nil

	case "file":
		if provider.Path == "" {
			return nil, nil, errors.New("file provider 缺少 path")
		}
		path := provider.Path
		if !filepath.IsAbs(path) {
			path = filepath.Join(opts.BaseDir, path)
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, nil, fmt.Errorf("解析 provider 路径失败: %w", err)
		}
		key := "file:" + abs
		if visited[key] {
			return nil, nil, errors.New("检测到 provider 循环引用")
		}
		visited[key] = true
		defer delete(visited, key)

		data, err := os.ReadFile(abs)
		if err != nil {
			return nil, nil, fmt.Errorf("读取 provider 文件失败: %w", err)
		}
		return expandProviderData(data, filepath.Dir(abs), provider.Override, opts, visited, depth)

	case "http", "https":
		if !opts.FetchProviders {
			return nil, []string{fmt.Sprintf("proxy-providers[%s]: 已禁用远程 provider 下载，已跳过", name)}, nil
		}
		if provider.URL == "" {
			return nil, nil, errors.New("http provider 缺少 url")
		}
		key := "url:" + provider.URL
		if visited[key] {
			return nil, nil, errors.New("检测到 provider 循环引用")
		}
		visited[key] = true
		defer delete(visited, key)

		data, err := downloadProvider(provider.URL, opts.HTTPClient, DefaultMaxDownloadBytes)
		if err != nil {
			return nil, nil, err
		}
		return expandProviderData(data, opts.BaseDir, provider.Override, opts, visited, depth)

	default:
		return nil, nil, fmt.Errorf("不支持的 provider 类型 %q", provider.Type)
	}
}

// downloadProvider fetches a remote proxy-provider with the shared HTTP policy
// but the provider-specific wording. Production callers pass
// DefaultMaxDownloadBytes; tests pass a smaller limit to exercise the over-limit
// message without a 32 MiB transfer.
func downloadProvider(rawURL string, client *http.Client, maxBytes int64) ([]byte, error) {
	return download(rawURL, DownloadOptions{HTTPClient: client, MaxBytes: maxBytes}, providerDownloadWording)
}

func expandProviderData(data []byte, baseDir string, override map[string]any, opts ParseOptions, visited map[string]bool, depth int) ([]Node, []string, error) {
	var doc document
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, nil, fmt.Errorf("解析 provider YAML 失败: %w", err)
	}
	inner := ParseOptions{BaseDir: baseDir, FetchProviders: opts.FetchProviders, HTTPClient: opts.HTTPClient, MaxDepth: opts.MaxDepth}
	nodes, warnings := collectDocument(doc, inner, visited, depth+1)
	for i := range nodes {
		nodes[i] = applyOverride(nodes[i], override)
	}
	return nodes, warnings, nil
}

// providerOnlyKeys are override fields that steer how a provider is expanded
// rather than describing a proxy. Copying them onto a proxy entry would hand
// mihomo a field it does not understand.
var providerOnlyKeys = map[string]bool{
	"additional-prefix": true,
	"additional-suffix": true,
	"proxy-name":        true,
}

// applyOverride renames a node per the provider override and forwards every
// other override field onto the raw entry untouched.
func applyOverride(node Node, override map[string]any) Node {
	if len(override) == 0 {
		return node
	}
	name := node.Name
	for key, value := range override {
		switch key {
		case "additional-prefix":
			// Applied literally: mihomo does not trim these, and airport
			// prefixes usually rely on their trailing space.
			name = verbatimString(value) + name
		case "additional-suffix":
			name = name + verbatimString(value)
		default:
			if !providerOnlyKeys[key] {
				node.Raw[key] = normalizeValue(value)
			}
		}
	}
	node.Name = name
	node.Raw["name"] = name
	return node
}

func nodeFromRaw(raw map[string]any) (Node, bool) {
	name := looseString(raw["name"])
	typeName := looseString(raw["type"])
	server := looseString(raw["server"])
	port := looseInt(raw["port"])
	if name == "" || typeName == "" || server == "" || port <= 0 {
		return Node{}, false
	}
	raw["name"] = name
	return Node{Name: name, Type: typeName, Server: server, Port: port, Raw: raw}, true
}

// dedupeNames guarantees unique proxy names, which mihomo requires. Collisions
// become "name #2", "name #3", and so on.
func dedupeNames(nodes []Node) []Node {
	used := make(map[string]bool, len(nodes))
	for i := range nodes {
		name := nodes[i].Name
		if !used[name] {
			used[name] = true
			continue
		}
		for n := 2; ; n++ {
			candidate := fmt.Sprintf("%s #%d", name, n)
			if !used[candidate] {
				used[candidate] = true
				nodes[i].Name = candidate
				nodes[i].Raw["name"] = candidate
				break
			}
		}
	}
	return nodes
}

func normalizeMap(input map[string]any) map[string]any {
	out := make(map[string]any, len(input))
	for key, value := range input {
		out[key] = normalizeValue(value)
	}
	return out
}

func normalizeValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		return normalizeMap(v)
	case map[any]any:
		out := make(map[string]any, len(v))
		for key, val := range v {
			out[fmt.Sprint(key)] = normalizeValue(val)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = normalizeValue(item)
		}
		return out
	default:
		return value
	}
}

func looseString(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(v)
	case fmt.Stringer:
		return strings.TrimSpace(v.String())
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

// verbatimString renders a value without trimming, for fields whose literal
// bytes matter (provider name prefixes and suffixes).
func verbatimString(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case fmt.Stringer:
		return v.String()
	default:
		return fmt.Sprint(v)
	}
}

func looseInt(value any) int {
	switch v := value.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case uint64:
		return int(v)
	case float64:
		return int(v)
	case string:
		var out int
		_, _ = fmt.Sscan(strings.TrimSpace(v), &out)
		return out
	default:
		return 0
	}
}
