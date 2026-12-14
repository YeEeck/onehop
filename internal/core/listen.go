package core

import (
	"net"
	"strings"
)

// IsLoopbackListen reports whether addr confines the proxy to this machine.
//
// This decides more than cosmetics: mihomo ignores bind-address entirely when
// allow-lan is false and binds 127.0.0.1 no matter what it was handed
// (listener.genAddr in mihomo). A non-loopback --listen therefore has to be
// paired with --allow-lan explicitly, or it silently does nothing — and any UI
// that echoes the requested address would be lying.
func IsLoopbackListen(addr string) bool {
	trimmed := strings.TrimSpace(addr)
	switch trimmed {
	case "":
		// An omitted listen defaults to loopback.
		return true
	case "localhost":
		return true
	}

	// Tolerate "[::1]" as well as a bare "::1".
	if host, _, err := net.SplitHostPort(trimmed); err == nil {
		trimmed = host
	}
	trimmed = strings.Trim(trimmed, "[]")

	if trimmed == "localhost" {
		return true
	}
	ip := net.ParseIP(trimmed)
	if ip == nil {
		// An unresolvable hostname is treated as non-loopback: the safe
		// assumption, since it can only make the guard stricter.
		return false
	}
	return ip.IsLoopback()
}
