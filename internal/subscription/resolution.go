package subscription

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// NameResolution carries the subscription-top-level hosts table and dns block
// that can affect how node server names are resolved.
//
// Both maps are kept raw so mihomo applies its own hosts matching, chaining and
// DNS semantics instead of onehop reimplementing them. The callers only need
// to decide whether any node server is covered by hosts, and to keep mihomo's
// DNS listener on loopback when the block is carried into the runtime config.
type NameResolution struct {
	Hosts map[string]any
	DNS   map[string]any
}

// resolutionFromDocument lifts hosts and dns from the subscription document.
// Malformed or absent sections are treated as absent, matching the previous
// behavior of ignoring everything outside proxies/proxy-providers.
func resolutionFromDocument(doc document) NameResolution {
	return NameResolution{
		Hosts: anyToStringMap(doc.Hosts),
		DNS:   anyToStringMap(doc.DNS),
	}
}

func anyToStringMap(value any) map[string]any {
	if value == nil {
		return nil
	}
	normalized := normalizeValue(value)
	m, ok := normalized.(map[string]any)
	if !ok || len(m) == 0 {
		return nil
	}
	return m
}

// resolutionForRuntime decides whether the subscription's hosts/dns affect any
// node and returns the maps to write into the runtime config. When the hosts
// table does not cover a node server, both are left out so the generated
// config stays minimal and unrelated DNS behavior is not changed.
func resolutionForRuntime(nodes []Node, res NameResolution, dnsPort int) (map[string]any, map[string]any, error) {
	if !hostsCoverNodes(res.Hosts, nodes) {
		return nil, nil, nil
	}
	hosts := normalizeMap(res.Hosts)
	if len(res.DNS) == 0 {
		return hosts, nil, nil
	}
	dns := normalizeMap(res.DNS)

	// A DNS listener in the subscription is normally 0.0.0.0:<port> and may be
	// referenced by the core's own resolver through proxy-server-nameserver.
	// Keep it private and move it to a port onehop owns, rewriting every self
	// reference so mihomo's hosts middleware still sits on the path.
	oldListen := looseString(dns["listen"])
	if oldListen == "" {
		return hosts, dns, nil
	}
	if dnsPort < 1 || dnsPort > 65535 {
		return nil, nil, fmt.Errorf("DNS 端口 %d 无效", dnsPort)
	}
	dns["listen"] = "127.0.0.1:" + strconv.Itoa(dnsPort)
	rewriteDNSSelfReferences(dns, oldListen, dnsPort)
	return hosts, dns, nil
}

func hostsCoverNodes(hosts map[string]any, nodes []Node) bool {
	if len(hosts) == 0 || len(nodes) == 0 {
		return false
	}
	servers := make(map[string]struct{}, len(nodes)*2)
	addServer := func(server string) {
		if normalized := normalizeHost(server); normalized != "" {
			servers[normalized] = struct{}{}
		}
	}
	for _, node := range nodes {
		addServer(node.Server)
		// Provider overrides can replace the runtime server in Raw without
		// touching the display fields; the runtime value is what actually dials.
		addServer(looseString(node.Raw["server"]))
	}
	for pattern := range hosts {
		normalizedPattern := normalizeHost(pattern)
		if normalizedPattern == "" {
			continue
		}
		for server := range servers {
			if _, ok := hostPatternScore(normalizedPattern, server); ok {
				return true
			}
		}
	}
	return false
}

func normalizeHost(host string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
}

// ResolveServer follows the subscription's top-level hosts chain for a node
// server name and returns the final host or IP that the core's DNS path would
// dial. When no hosts entry matches, or the chain is invalid/cyclic, it
// returns the original server unchanged.
//
// The handshake probe uses this while the core is stopped; it still resolves
// the final target through the system resolver when the chain ends in a domain.
func (r NameResolution) ResolveServer(server string) string {
	if len(r.Hosts) == 0 {
		return server
	}
	current := normalizeHost(server)
	if current == "" {
		return server
	}
	seen := map[string]bool{current: true}
	mapped := false
	for {
		_, value, ok := bestHostMatch(r.Hosts, current)
		if !ok {
			break
		}
		targets := hostValueList(value)
		if len(targets) == 0 {
			break
		}
		target := targets[0]
		if strings.EqualFold(target, "lan") {
			// "lan" expands to local interface addresses inside mihomo; the
			// probe has no matching expansion and keeps the original name.
			break
		}
		if _, err := netip.ParseAddr(target); err == nil {
			return target
		}
		next := normalizeHost(target)
		if next == "" {
			break
		}
		mapped = true
		if seen[next] {
			return server
		}
		current = next
		seen[current] = true
	}
	if mapped {
		return current
	}
	return server
}

// bestHostMatch picks the hosts entry mihomo's domain trie would select for
// host. Scores are compared from the rightmost label; literal labels outrank
// "*" wildcards, which outrank a "."/"+" dot-wildcard match. Ties are broken
// by key so map iteration order never changes the result.
func bestHostMatch(hosts map[string]any, host string) (string, any, bool) {
	var (
		bestKey   string
		bestValue any
		bestScore []int
		found     bool
	)
	for key, value := range hosts {
		pattern := normalizeHost(key)
		if pattern == "" {
			continue
		}
		score, ok := hostPatternScore(pattern, host)
		if !ok {
			continue
		}
		cmp := 0
		if found {
			cmp = compareHostScores(score, bestScore)
		}
		if !found || cmp > 0 || (cmp == 0 && key < bestKey) {
			bestKey, bestValue, bestScore, found = key, value, score, true
		}
	}
	return bestKey, bestValue, found
}

func compareHostScores(a, b []int) int {
	if len(a) != len(b) {
		// A longer match has more exact/wildcard labels to the left; among
		// matches for the same host its padded score length is identical.
		if len(a) > len(b) {
			return 1
		}
		return -1
	}
	for i := range a {
		if a[i] != b[i] {
			if a[i] > b[i] {
				return 1
			}
			return -1
		}
	}
	return 0
}

// hostPatternScore matches one mihomo hosts key against a hostname and returns
// a right-to-left specificity vector: 2 for a literal label, 1 for a "*"
// single-label wildcard and 0 for a label consumed by a "."/ "+." suffix
// wildcard. It implements the forms mihomo accepts: exact names, "*" in any
// label, leading ".", and leading "+.".
func hostPatternScore(pattern, host string) ([]int, bool) {
	if pattern == "" || host == "" {
		return nil, false
	}
	hostParts := strings.Split(host, ".")
	for _, part := range hostParts {
		if part == "" {
			return nil, false
		}
	}

	score := make([]int, len(hostParts))
	if strings.HasPrefix(pattern, "+.") {
		suffix := pattern[2:]
		return suffixWildcardScore(suffix, host, hostParts, true)
	}
	if strings.HasPrefix(pattern, ".") {
		suffix := pattern[1:]
		return suffixWildcardScore(suffix, host, hostParts, false)
	}

	patternParts := strings.Split(pattern, ".")
	if len(patternParts) != len(hostParts) {
		return nil, false
	}
	for i := len(patternParts) - 1; i >= 0; i-- {
		part := patternParts[i]
		switch part {
		case "*":
			score[len(hostParts)-1-i] = 1
		case "+":
			return nil, false
		default:
			if part == "" || part != hostParts[i] {
				return nil, false
			}
			score[len(hostParts)-1-i] = 2
		}
	}
	return score, true
}

func suffixWildcardScore(suffix, host string, hostParts []string, includeApex bool) ([]int, bool) {
	if suffix == "" || strings.ContainsAny(suffix, "*+") {
		return nil, false
	}
	suffixParts := strings.Split(suffix, ".")
	for _, part := range suffixParts {
		if part == "" {
			return nil, false
		}
	}
	if host == suffix {
		if !includeApex {
			return nil, false
		}
		score := make([]int, len(suffixParts))
		for i := range score {
			score[i] = 2
		}
		return score, true
	}
	if !strings.HasSuffix(host, "."+suffix) || len(hostParts) <= len(suffixParts) {
		return nil, false
	}
	score := make([]int, len(hostParts))
	for i := range suffixParts {
		score[i] = 2
	}
	return score, true
}

func hostValueList(value any) []string {
	switch v := value.(type) {
	case string:
		if item := strings.TrimSpace(v); item != "" {
			return []string{item}
		}
	case []string:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(v))
		for _, raw := range v {
			if item, ok := raw.(string); ok {
				if trimmed := strings.TrimSpace(item); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
		return out
	}
	return nil
}

var dnsDefaultPorts = map[string]int{
	"udp":   53,
	"tcp":   53,
	"tls":   853,
	"quic":  853,
	"http":  80,
	"https": 443,
}

func rewriteDNSSelfReferences(dns map[string]any, oldListen string, newPort int) {
	oldHost, oldPort, ok := splitListenAddress(oldListen)
	if !ok {
		return
	}
	for _, key := range []string{
		"nameserver",
		"fallback",
		"default-nameserver",
		"proxy-server-nameserver",
		"direct-nameserver",
	} {
		if value, exists := dns[key]; exists {
			dns[key] = rewriteServerList(value, oldHost, oldPort, newPort)
		}
	}
	for _, key := range []string{
		"nameserver-policy",
		"proxy-server-nameserver-policy",
	} {
		policy, ok := dns[key].(map[string]any)
		if !ok {
			continue
		}
		out := make(map[string]any, len(policy))
		for domain, value := range policy {
			out[domain] = rewriteServerList(value, oldHost, oldPort, newPort)
		}
		dns[key] = out
	}
}

func splitListenAddress(listen string) (string, int, bool) {
	host, portText, err := net.SplitHostPort(strings.TrimSpace(listen))
	if err != nil {
		return "", 0, false
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, false
	}
	return host, port, true
}

func rewriteServerList(value any, oldHost string, oldPort, newPort int) any {
	switch v := value.(type) {
	case string:
		return rewriteServer(v, oldHost, oldPort, newPort)
	case []string:
		out := make([]string, len(v))
		for i, item := range v {
			out[i] = rewriteServer(item, oldHost, oldPort, newPort)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			if server, ok := item.(string); ok {
				out[i] = rewriteServer(server, oldHost, oldPort, newPort)
			} else {
				out[i] = item
			}
		}
		return out
	default:
		return value
	}
}

func rewriteServer(entry, oldHost string, oldPort, newPort int) string {
	entry = strings.TrimSpace(entry)
	if entry == "" {
		return entry
	}
	if strings.Contains(entry, "://") {
		u, err := url.Parse(entry)
		if err != nil {
			return entry
		}
		defaultPort, ok := dnsDefaultPorts[strings.ToLower(u.Scheme)]
		if !ok {
			return entry
		}
		host := u.Hostname()
		port := defaultPort
		if portText := u.Port(); portText != "" {
			parsed, err := strconv.Atoi(portText)
			if err != nil {
				return entry
			}
			port = parsed
		}
		if port != oldPort || !isSelfReferenceHost(host, oldHost) {
			return entry
		}
		u.Host = net.JoinHostPort("127.0.0.1", strconv.Itoa(newPort))
		return u.String()
	}

	base, fragment := entry, ""
	if i := strings.Index(base, "#"); i >= 0 {
		base, fragment = base[:i], base[i:]
	}
	if host, portText, err := net.SplitHostPort(base); err == nil {
		port, err := strconv.Atoi(portText)
		if err != nil {
			return entry
		}
		if port != oldPort || !isSelfReferenceHost(host, oldHost) {
			return entry
		}
		return net.JoinHostPort("127.0.0.1", strconv.Itoa(newPort)) + fragment
	}

	host := strings.Trim(base, "[]")
	if oldPort == 53 && isSelfReferenceHost(host, oldHost) {
		return net.JoinHostPort("127.0.0.1", strconv.Itoa(newPort)) + fragment
	}
	return entry
}

func isSelfReferenceHost(host, listenHost string) bool {
	h := strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if h == "" {
		return false
	}
	if h == "localhost" {
		return true
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		if ip.IsLoopback() || ip.IsUnspecified() {
			return true
		}
	}
	lh := strings.Trim(strings.ToLower(strings.TrimSpace(listenHost)), "[]")
	if lh == "" || lh == "0.0.0.0" || lh == "::" {
		return false
	}
	return h == lh
}
