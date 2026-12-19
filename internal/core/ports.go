package core

import (
	"errors"
	"fmt"
	"net"
	"strconv"
)

// CheckPort reports whether addr:port can be bound right now.
//
// Binding and immediately closing is inherently racy, but it turns the common
// failure ("7890 is already taken") into a one-line message instead of a
// mihomo log tail.
func CheckPort(listen string, port int) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("端口 %d 无效", port)
	}
	addr := net.JoinHostPort(listen, strconv.Itoa(port))
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("无法监听 %s: %w", addr, err)
	}
	return listener.Close()
}

// FreePort asks the OS for an unused loopback port.
func FreePort() (int, error) {
	return FreePortExcept()
}

// FreePortExcept asks the OS for an unused loopback port different from every
// port in exclude. The returned port is free at the moment of the call, so a
// caller still has to bind it before another process does.
func FreePortExcept(exclude ...int) (int, error) {
	for attempt := 0; attempt < 32; attempt++ {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return 0, err
		}
		tcpAddr, ok := listener.Addr().(*net.TCPAddr)
		_ = listener.Close()
		if !ok {
			return 0, errors.New("无法确定空闲端口")
		}
		used := false
		for _, port := range exclude {
			if port != 0 && port == tcpAddr.Port {
				used = true
				break
			}
		}
		if !used {
			return tcpAddr.Port, nil
		}
	}
	return 0, errors.New("无法分配不冲突的空闲端口")
}
