package subscription

import (
	"reflect"
	"strings"
	"testing"
)

func loadSample(t *testing.T) Result {
	t.Helper()
	res, err := LoadFile("../../testdata/sample.yaml", ParseOptions{FetchProviders: false})
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	return res
}

func TestLoadSampleFlattensProxiesAndProviders(t *testing.T) {
	res := loadSample(t)

	got := make([]string, 0, len(res.Nodes))
	for _, node := range res.Nodes {
		got = append(got, node.Name)
	}

	want := []string{
		// top-level proxies, in subscription order
		"HK-01",
		"JP-01",
		// the duplicate HK-01 came third and gets a disambiguating suffix
		"HK-01 #2",
		"SG-01",
		// providers expand in sorted name order: sub-file before sub-inline
		"[文件] DE-01",
		"[文件] DE-02",
		"[机场] US-01 ✈",
		"[机场] US-02 ✈",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("node names mismatch\n got: %#v\nwant: %#v", got, want)
	}
}

func TestLoadSampleSkipsIncompleteEntries(t *testing.T) {
	res := loadSample(t)

	var sawBroken, sawRemote bool
	for _, warning := range res.Warnings {
		if strings.Contains(warning, "proxies[3]") {
			sawBroken = true
		}
		if strings.Contains(warning, "sub-remote") {
			sawRemote = true
		}
	}
	if !sawBroken {
		t.Errorf("期望对缺 server 的 proxies[3] 给出 warning，实际: %#v", res.Warnings)
	}
	if !sawRemote {
		t.Errorf("期望对禁用的远程 provider 给出 warning，实际: %#v", res.Warnings)
	}

	for _, node := range res.Nodes {
		if node.Name == "broken-no-server" {
			t.Fatalf("缺 server 的节点不应出现在结果里")
		}
	}
}

func TestProviderNamesCarryNoSubscriptionToken(t *testing.T) {
	res := loadSample(t)

	// The remote provider URL embeds ?token=DO-NOT-LEAK. It must never surface.
	for _, warning := range res.Warnings {
		if strings.Contains(warning, "DO-NOT-LEAK") || strings.Contains(warning, "token=") {
			t.Fatalf("warning 泄漏了订阅 token: %q", warning)
		}
	}
}

func TestParseBytesRejectsDocumentWithoutNodes(t *testing.T) {
	_, err := ParseBytes([]byte("rules:\n  - MATCH,DIRECT\n"), ParseOptions{})
	if err == nil {
		t.Fatal("只有 rules 的文档应当报错")
	}
	if !strings.Contains(err.Error(), "没有找到任何可用节点") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestParseBytesRejectsInvalidYAML(t *testing.T) {
	if _, err := ParseBytes([]byte("proxies: [oops"), ParseOptions{}); err == nil {
		t.Fatal("非法 YAML 应当报错")
	}
}

func TestDedupeNamesAppendsOrdinalSuffixes(t *testing.T) {
	nodes := []Node{
		{Name: "A", Raw: map[string]any{"name": "A"}},
		{Name: "A", Raw: map[string]any{"name": "A"}},
		{Name: "A", Raw: map[string]any{"name": "A"}},
		{Name: "A #2", Raw: map[string]any{"name": "A #2"}},
	}
	got := dedupeNames(nodes)

	want := []string{"A", "A #2", "A #3", "A #2 #2"}
	for i, node := range got {
		if node.Name != want[i] {
			t.Fatalf("node[%d] = %q, want %q", i, node.Name, want[i])
		}
		if node.Raw["name"] != want[i] {
			t.Fatalf("node[%d].Raw[name] = %v, want %q", i, node.Raw["name"], want[i])
		}
	}
}

func TestNodeRawIsPassedThroughUnchanged(t *testing.T) {
	res := loadSample(t)
	for _, node := range res.Nodes {
		if node.Name != "JP-01" {
			continue
		}
		// Protocol fields onehop knows nothing about must survive verbatim.
		if node.Raw["uuid"] != "11111111-2222-3333-4444-555555555555" {
			t.Fatalf("vmess uuid 未透传: %v", node.Raw["uuid"])
		}
		if node.Raw["cipher"] != "auto" || node.Raw["tls"] != true {
			t.Fatalf("vmess 字段未透传: %#v", node.Raw)
		}
		if node.Type != "vmess" || node.Server != "203.0.113.20" || node.Port != 443 {
			t.Fatalf("unexpected node: %#v", node)
		}
		return
	}
	t.Fatal("没找到 JP-01")
}
