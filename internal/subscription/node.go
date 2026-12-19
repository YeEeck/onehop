package subscription

import (
	"fmt"
	"net"
	"strconv"
)

// Node is one proxy entry lifted out of a mihomo/Clash subscription.
//
// Raw holds the entry exactly as the subscription wrote it. Nothing is
// re-assembled per protocol: whatever fields the airport emitted are handed
// back to mihomo unchanged, so every protocol mihomo supports keeps working
// without onehop knowing anything about it.
type Node struct {
	Name   string
	Type   string
	Server string
	Port   int

	// Raw is the full proxy mapping. It carries credentials, so it must never
	// be logged or serialised into a user-facing output.
	Raw map[string]any
}

// Address renders server:port for display. IPv6 literals are bracketed.
func (n Node) Address() string {
	return net.JoinHostPort(n.Server, strconv.Itoa(n.Port))
}

// Summary is the credential-free view of a node used by list output and JSON.
// It exists so no code path can accidentally print Raw.
type Summary struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	Server string `json:"server"`
	Port   int    `json:"port"`
}

// Summarize strips nodes down to their non-secret display fields.
func Summarize(nodes []Node) []Summary {
	out := make([]Summary, 0, len(nodes))
	for _, node := range nodes {
		out = append(out, Summary{Name: node.Name, Type: node.Type, Server: node.Server, Port: node.Port})
	}
	return out
}

// Result is what parsing a subscription yields.
type Result struct {
	Nodes    []Node
	Warnings []string
	// Resolution is the top-level hosts/dns that may affect node server
	// resolution. It is carried alongside the nodes so a backend can include it
	// only when a server name actually depends on it.
	Resolution NameResolution
}

// SkipReason explains why a proxy entry was dropped, for warnings.
func skipWarning(scope string, index int) string {
	return fmt.Sprintf("%s[%d]: 缺少 name/type/server/port，已跳过", scope, index)
}
