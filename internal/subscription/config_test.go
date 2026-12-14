package subscription

import (
	"encoding/json"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func buildFromSample(t *testing.T, opts RuntimeOptions) ([]byte, []Node) {
	t.Helper()
	res := loadSample(t)
	if len(res.Nodes) == 0 {
		t.Fatal("样例订阅没有解析出节点")
	}
	if opts.Port == 0 {
		opts.Port = 7890
	}
	if opts.ControllerPort == 0 {
		opts.ControllerPort = 12345
	}
	if opts.Secret == "" {
		opts.Secret = "test-secret"
	}
	out, err := BuildConfig(res.Nodes, opts)
	if err != nil {
		t.Fatalf("BuildConfig: %v", err)
	}
	return out, res.Nodes
}

func decodeConfig(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("生成的配置不是合法 YAML: %v", err)
	}
	return doc
}

func TestBuildConfigContainsOnlyMatchProxyRule(t *testing.T) {
	data, _ := buildFromSample(t, RuntimeOptions{})
	doc := decodeConfig(t, data)

	rules, ok := doc["rules"].([]any)
	if !ok || len(rules) != 1 {
		t.Fatalf("rules 应当只有一条，实际: %#v", doc["rules"])
	}
	if rules[0] != "MATCH,PROXY" {
		t.Fatalf("唯一的规则应当是 MATCH,PROXY，实际: %v", rules[0])
	}

	text := string(data)
	for _, banned := range []string{
		"订阅选择", "自动测速", "DOMAIN-SUFFIX", "GEOIP",
		"rule-providers", "listeners", "dns", "nameserver", "redir",
	} {
		if strings.Contains(text, banned) {
			t.Fatalf("生成的配置不应包含订阅内容 %q", banned)
		}
	}
}

func TestBuildConfigDropsSubscriptionPortSettings(t *testing.T) {
	data, _ := buildFromSample(t, RuntimeOptions{Port: 7891})
	doc := decodeConfig(t, data)

	// sample.yaml declares mixed-port 9999 and allow-lan true; both must be
	// overridden by onehop, not inherited.
	if got := doc["mixed-port"]; toInt(got) != 7891 {
		t.Fatalf("mixed-port = %v, want 7891", got)
	}
	if doc["allow-lan"] != false {
		t.Fatalf("allow-lan 应当由 onehop 决定，实际: %v", doc["allow-lan"])
	}
	if doc["bind-address"] != "127.0.0.1" {
		t.Fatalf("bind-address = %v, want 127.0.0.1", doc["bind-address"])
	}
	if doc["mode"] != "rule" {
		t.Fatalf("mode = %v, want rule", doc["mode"])
	}
}

func TestBuildConfigPutsSelectedNodeFirst(t *testing.T) {
	data, nodes := buildFromSample(t, RuntimeOptions{Selected: "SG-01", Port: 7890})
	doc := decodeConfig(t, data)

	groups, ok := doc["proxy-groups"].([]any)
	if !ok || len(groups) != 1 {
		t.Fatalf("应当只有一个 proxy-group，实际: %#v", doc["proxy-groups"])
	}
	group := groups[0].(map[string]any)
	if group["name"] != ProxyGroupName || group["type"] != "select" {
		t.Fatalf("unexpected group: %#v", group)
	}
	names := group["proxies"].([]any)
	if len(names) != len(nodes) {
		t.Fatalf("PROXY 组应当包含全部 %d 个节点，实际 %d", len(nodes), len(names))
	}
	if names[0] != "SG-01" {
		t.Fatalf("选中节点应当排第一，实际: %v", names[0])
	}
	// Every node appears exactly once.
	seen := map[string]int{}
	for _, name := range names {
		seen[name.(string)]++
	}
	for _, node := range nodes {
		if seen[node.Name] != 1 {
			t.Fatalf("节点 %q 在 PROXY 组中出现 %d 次", node.Name, seen[node.Name])
		}
	}
}

func TestBuildConfigKeepsProxyFieldsIntact(t *testing.T) {
	data, _ := buildFromSample(t, RuntimeOptions{})
	doc := decodeConfig(t, data)

	proxies := doc["proxies"].([]any)
	var vmess map[string]any
	for _, entry := range proxies {
		proxy := entry.(map[string]any)
		if proxy["name"] == "JP-01" {
			vmess = proxy
		}
	}
	if vmess == nil {
		t.Fatal("生成的配置里缺少 JP-01")
	}
	if vmess["uuid"] != "11111111-2222-3333-4444-555555555555" {
		t.Fatalf("uuid 未原样透传: %v", vmess["uuid"])
	}
	if vmess["cipher"] != "auto" || vmess["tls"] != true || toInt(vmess["alterId"]) != 0 {
		t.Fatalf("协议字段未原样透传: %#v", vmess)
	}
}

func TestBuildConfigRejectsUnknownSelectedNode(t *testing.T) {
	res := loadSample(t)
	if _, err := BuildConfig(res.Nodes, RuntimeOptions{Port: 7890, ControllerPort: 9000, Secret: "x", Selected: "不存在的节点"}); err == nil {
		t.Fatal("未知的选中节点应当报错")
	}
}

func TestBuildConfigValidatesInputs(t *testing.T) {
	res := loadSample(t)

	cases := []struct {
		name  string
		opts  RuntimeOptions
		nodes []Node
	}{
		{"no nodes", RuntimeOptions{Port: 7890, ControllerPort: 9000, Secret: "x"}, nil},
		{"bad port", RuntimeOptions{Port: 0, ControllerPort: 9000, Secret: "x"}, res.Nodes},
		{"bad controller port", RuntimeOptions{Port: 7890, ControllerPort: 70000, Secret: "x"}, res.Nodes},
		{"no secret", RuntimeOptions{Port: 7890, ControllerPort: 9000}, res.Nodes},
	}
	for _, tc := range cases {
		if _, err := BuildConfig(tc.nodes, tc.opts); err == nil {
			t.Errorf("%s: 应当报错", tc.name)
		}
	}
}

func TestBuildConfigNeverLeaksControllerOutsideLoopback(t *testing.T) {
	data, _ := buildFromSample(t, RuntimeOptions{})
	doc := decodeConfig(t, data)
	controller, _ := doc["external-controller"].(string)
	if !strings.HasPrefix(controller, "127.0.0.1:") {
		t.Fatalf("controller 必须只监听回环地址，实际: %q", controller)
	}
	if doc["secret"] != "test-secret" {
		t.Fatalf("secret 未写入配置")
	}
}

func TestSummaryHasNoCredentialFields(t *testing.T) {
	res := loadSample(t)
	summaries := Summarize(res.Nodes)

	raw, err := json.Marshal(summaries)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, secret := range []string{"secret-hk-01", "secret-us-01", "11111111-2222"} {
		if strings.Contains(text, secret) {
			t.Fatalf("JSON 摘要泄漏了凭据 %q: %s", secret, text)
		}
	}
}

func toInt(value any) int {
	switch v := value.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return -1
	}
}
