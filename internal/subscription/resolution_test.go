package subscription

import (
	"strings"
	"testing"
)

func TestBuildConfigCarriesHostsAndRemapsDNSForNodeServer(t *testing.T) {
	doc := []byte(`
proxies:
  - name: HK-01
    type: ss
    server: old-entry.example.com
    port: 443
    cipher: aes-128-gcm
    password: secret
    plugin: obfs
    plugin-opts:
      mode: http
      host: fake.example.net
hosts:
  old-entry.example.com: new-entry.example.net
dns:
  enable: true
  listen: 0.0.0.0:7874
  use-hosts: true
  enhanced-mode: fake-ip
  fake-ip-filter:
    - '+.new-entry.example.net'
  nameserver:
    - https://223.5.5.5/dns-query
  default-nameserver:
    - 180.184.1.1
  proxy-server-nameserver:
    - udp://127.0.0.1:7874
  direct-nameserver:
    - tcp://127.0.0.1:7874
    - tcp://1.1.1.1:7874
  fallback:
    - 127.0.0.1:7874
  nameserver-policy:
    '+.new-entry.example.net':
      - udp://127.0.0.1:7874#PROXY
      - https://doh.pub/dns-query
`)
	res, err := ParseBytes(doc, ParseOptions{})
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	if len(res.Nodes) != 1 {
		t.Fatalf("expected 1 node, got %d", len(res.Nodes))
	}

	const dnsPort = 17874
	out, err := BuildConfig(res.Nodes, RuntimeOptions{
		Port:           7890,
		ControllerPort: 9000,
		Secret:         "s",
		DNSPort:        dnsPort,
		Resolution:     res.Resolution,
	})
	if err != nil {
		t.Fatalf("BuildConfig: %v", err)
	}
	got := decodeConfig(t, out)

	hosts, ok := got["hosts"].(map[string]any)
	if !ok {
		t.Fatalf("generated config missing hosts: %s", out)
	}
	if hosts["old-entry.example.com"] != "new-entry.example.net" {
		t.Fatalf("hosts mapping changed: %#v", hosts)
	}

	dns, ok := got["dns"].(map[string]any)
	if !ok {
		t.Fatalf("generated config missing dns: %s", out)
	}
	wantListen := "127.0.0.1:17874"
	if dns["listen"] != wantListen {
		t.Fatalf("dns.listen = %v, want %s", dns["listen"], wantListen)
	}
	assertStrings(t, dns["proxy-server-nameserver"], []string{"udp://127.0.0.1:17874"})
	assertStrings(t, dns["direct-nameserver"], []string{"tcp://127.0.0.1:17874", "tcp://1.1.1.1:7874"})
	assertStrings(t, dns["fallback"], []string{"127.0.0.1:17874"})
	assertStrings(t, dns["nameserver"], []string{"https://223.5.5.5/dns-query"})
	assertStrings(t, dns["default-nameserver"], []string{"180.184.1.1"})

	policy, ok := dns["nameserver-policy"].(map[string]any)
	if !ok {
		t.Fatalf("nameserver-policy missing: %#v", dns["nameserver-policy"])
	}
	assertStrings(t, policy["+.new-entry.example.net"], []string{"udp://127.0.0.1:17874#PROXY", "https://doh.pub/dns-query"})
	assertStrings(t, dns["fake-ip-filter"], []string{"+.new-entry.example.net"})

	// The node itself is passed through untouched: hosts only changes how the
	// core resolves the server name, not what name it sends as SNI/Host.
	proxies := got["proxies"].([]any)
	proxy := proxies[0].(map[string]any)
	if proxy["server"] != "old-entry.example.com" {
		t.Fatalf("node server changed: %v", proxy["server"])
	}
	opts, _ := proxy["plugin-opts"].(map[string]any)
	if opts["host"] != "fake.example.net" {
		t.Fatalf("plugin-opts changed: %#v", proxy["plugin-opts"])
	}

	text := string(out)
	if strings.Contains(text, "0.0.0.0:7874") {
		t.Fatalf("original DNS listener leaked into runtime config:\n%s", text)
	}
}

func TestBuildConfigLeavesUnrelatedHostsAndDNSAlone(t *testing.T) {
	res, err := ParseBytes([]byte(`
proxies:
  - name: HK-01
    type: ss
    server: node.example.com
    port: 443
    cipher: aes-128-gcm
    password: secret
hosts:
  '*.other.example': new-entry.example.net
dns:
  enable: true
  listen: 0.0.0.0:7874
  use-hosts: true
  proxy-server-nameserver:
    - udp://127.0.0.1:7874
`), ParseOptions{})
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	out, err := BuildConfig(res.Nodes, RuntimeOptions{
		Port: 7890, ControllerPort: 9000, Secret: "s", DNSPort: 17874,
		Resolution: res.Resolution,
	})
	if err != nil {
		t.Fatalf("BuildConfig: %v", err)
	}
	got := decodeConfig(t, out)
	if _, ok := got["hosts"]; ok {
		t.Fatal("unrelated hosts must not be carried into the runtime config")
	}
	if _, ok := got["dns"]; ok {
		t.Fatal("dns must not be carried when no node server is covered by hosts")
	}
}

func TestBuildConfigCarriesHostsWithoutDNSAndMatchesWildcards(t *testing.T) {
	res, err := ParseBytes([]byte(`
proxies:
  - name: HK-01
    type: ss
    server: a.entry.example.com
    port: 443
    cipher: aes-128-gcm
    password: secret
hosts:
  '*.entry.example.com': new-entry.example.net
`), ParseOptions{})
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	out, err := BuildConfig(res.Nodes, RuntimeOptions{
		Port: 7890, ControllerPort: 9000, Secret: "s", Resolution: res.Resolution,
	})
	if err != nil {
		t.Fatalf("BuildConfig: %v", err)
	}
	got := decodeConfig(t, out)
	if _, ok := got["hosts"]; !ok {
		t.Fatalf("wildcard hosts should cover the node server: %s", out)
	}
	if _, ok := got["dns"]; ok {
		t.Fatal("no dns section should be invented when the subscription has none")
	}
}

func TestBuildConfigRequiresDNSPortWhenDNSTableIsCarried(t *testing.T) {
	res, err := ParseBytes([]byte(`
proxies:
  - name: HK-01
    type: ss
    server: old-entry.example.com
    port: 443
    cipher: aes-128-gcm
    password: secret
hosts:
  old-entry.example.com: new-entry.example.net
dns:
  enable: true
  listen: 0.0.0.0:7874
  use-hosts: true
`), ParseOptions{})
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	if _, err := BuildConfig(res.Nodes, RuntimeOptions{
		Port: 7890, ControllerPort: 9000, Secret: "s", Resolution: res.Resolution,
	}); err == nil {
		t.Fatal("carrying dns with a listener requires a valid remapped DNS port")
	}
}

func assertStrings(t *testing.T, got any, want []string) {
	t.Helper()
	raw, ok := got.([]any)
	if !ok {
		t.Fatalf("value is not a list: %#v", got)
	}
	if len(raw) != len(want) {
		t.Fatalf("list = %#v, want %#v", raw, want)
	}
	for i := range want {
		if raw[i] != want[i] {
			t.Fatalf("list[%d] = %#v, want %q (full: %#v)", i, raw[i], want[i], raw)
		}
	}
}

func TestResolveServerFollowsHostsChain(t *testing.T) {
	res := NameResolution{Hosts: map[string]any{
		"old-entry.example.com": "middle.example.net",
		"middle.example.net":    "203.0.113.10",
	}}
	if got := res.ResolveServer("old-entry.example.com"); got != "203.0.113.10" {
		t.Fatalf("ResolveServer = %q, want final IP", got)
	}
}

func TestResolveServerReturnsFinalDomainWhenChainEnds(t *testing.T) {
	res := NameResolution{Hosts: map[string]any{
		"old-entry.example.com": "new-entry.example.net",
	}}
	if got := res.ResolveServer("old-entry.example.com"); got != "new-entry.example.net" {
		t.Fatalf("ResolveServer = %q, want new-entry.example.net", got)
	}
}

func TestResolveServerHostsPatternPriority(t *testing.T) {
	res := NameResolution{Hosts: map[string]any{
		"a.example.com":   "exact.example.net",
		"*.example.com":   "star.example.net",
		"+.example.com":   "plus.example.net",
		"*.b.example.com": "deep-star.example.net",
	}}
	cases := []struct {
		server string
		want   string
	}{
		{"a.example.com", "exact.example.net"},
		{"x.example.com", "star.example.net"},
		{"x.y.example.com", "plus.example.net"},
		{"x.b.example.com", "deep-star.example.net"},
		{"example.com", "plus.example.net"},
	}
	for _, tc := range cases {
		if got := res.ResolveServer(tc.server); got != tc.want {
			t.Errorf("ResolveServer(%q) = %q, want %q", tc.server, got, tc.want)
		}
	}
}

func TestResolveServerLeavesUnmatchedAndStopsCycles(t *testing.T) {
	res := NameResolution{Hosts: map[string]any{
		"node.example.com": "203.0.113.10",
		"cycle-a.example":  "cycle-b.example",
		"cycle-b.example":  "cycle-a.example",
	}}
	if got := res.ResolveServer("base.example.com"); got != "base.example.com" {
		t.Fatalf("unmatched server changed: %q", got)
	}
	if got := res.ResolveServer("cycle-a.example"); got != "cycle-a.example" {
		t.Fatalf("cycle should stop safely and return original, got %q", got)
	}
}

func TestResolveServerSupportsAddressLists(t *testing.T) {
	res := NameResolution{Hosts: map[string]any{
		"old-entry.example.com": []any{"203.0.113.10", "203.0.113.11"},
	}}
	if got := res.ResolveServer("old-entry.example.com"); got != "203.0.113.10" {
		t.Fatalf("ResolveServer = %q, want first address", got)
	}
}
