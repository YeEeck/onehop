package subscription

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

// ProxyGroupName is the single selector group onehop creates.
const ProxyGroupName = "PROXY"

// RuntimeOptions describes the mihomo config onehop generates at run time.
type RuntimeOptions struct {
	// Port is the mixed HTTP+SOCKS5 port.
	Port int
	// Listen is the address the mixed port binds to.
	Listen string
	// AllowLAN tells mihomo to accept non-loopback clients.
	AllowLAN bool
	// ControllerPort is the loopback port for the mihomo REST API.
	ControllerPort int
	// Secret authenticates the REST API.
	Secret string
	// Selected is the node to put first in the PROXY group.
	Selected string
}

type runtimeConfig struct {
	MixedPort          int              `yaml:"mixed-port"`
	AllowLAN           bool             `yaml:"allow-lan"`
	BindAddress        string           `yaml:"bind-address"`
	Mode               string           `yaml:"mode"`
	LogLevel           string           `yaml:"log-level"`
	ExternalController string           `yaml:"external-controller"`
	Secret             string           `yaml:"secret"`
	UnifiedDelay       bool             `yaml:"unified-delay"`
	TCPConcurrent      bool             `yaml:"tcp-concurrent"`
	FindProcessMode    string           `yaml:"find-process-mode"`
	Profile            profileConfig    `yaml:"profile"`
	Proxies            []map[string]any `yaml:"proxies"`
	ProxyGroups        []proxyGroup     `yaml:"proxy-groups"`
	Rules              []string         `yaml:"rules"`
}

type profileConfig struct {
	StoreSelected bool `yaml:"store-selected"`
}

type proxyGroup struct {
	Name    string   `yaml:"name"`
	Type    string   `yaml:"type"`
	Proxies []string `yaml:"proxies"`
}

// BuildConfig renders the minimal mihomo configuration: the chosen nodes, one
// PROXY select group, and the single rule MATCH,PROXY.
//
// Every rule, group, rule-provider, DNS and listener from the subscription is
// gone by construction — none of it was ever parsed. The subscription's own
// port settings are ignored too; the caller decides the port.
func BuildConfig(nodes []Node, opts RuntimeOptions) ([]byte, error) {
	if len(nodes) == 0 {
		return nil, fmt.Errorf("没有节点可写入配置")
	}
	if opts.Port < 1 || opts.Port > 65535 {
		return nil, fmt.Errorf("代理端口 %d 无效", opts.Port)
	}
	if opts.ControllerPort < 1 || opts.ControllerPort > 65535 {
		return nil, fmt.Errorf("controller 端口 %d 无效", opts.ControllerPort)
	}
	if opts.Secret == "" {
		return nil, fmt.Errorf("controller secret 不能为空")
	}

	listen := opts.Listen
	if listen == "" {
		listen = "127.0.0.1"
	}

	selected := opts.Selected
	if selected == "" {
		selected = nodes[0].Name
	}
	if !containsNode(nodes, selected) {
		return nil, fmt.Errorf("选中的节点 %q 不在节点列表中", selected)
	}

	// The selected node must sit first so the group starts on it; the rest keep
	// their subscription order behind it.
	ordered := make([]string, 0, len(nodes))
	ordered = append(ordered, selected)
	for _, node := range nodes {
		if node.Name != selected {
			ordered = append(ordered, node.Name)
		}
	}

	proxies := make([]map[string]any, 0, len(nodes))
	for _, node := range nodes {
		proxies = append(proxies, node.Raw)
	}

	cfg := runtimeConfig{
		MixedPort:          opts.Port,
		AllowLAN:           opts.AllowLAN,
		BindAddress:        listen,
		Mode:               "rule",
		LogLevel:           "warning",
		ExternalController: fmt.Sprintf("127.0.0.1:%d", opts.ControllerPort),
		Secret:             opts.Secret,
		UnifiedDelay:       true,
		TCPConcurrent:      true,
		FindProcessMode:    "off",
		Profile:            profileConfig{StoreSelected: true},
		Proxies:            proxies,
		ProxyGroups: []proxyGroup{{
			Name:    ProxyGroupName,
			Type:    "select",
			Proxies: ordered,
		}},
		Rules: []string{"MATCH," + ProxyGroupName},
	}
	return yaml.Marshal(&cfg)
}

func containsNode(nodes []Node, name string) bool {
	for _, node := range nodes {
		if node.Name == name {
			return true
		}
	}
	return false
}
