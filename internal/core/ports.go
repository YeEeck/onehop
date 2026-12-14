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
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer listener.Close()
	tcpAddr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		return 0, errors.New("无法确定空闲端口")
	}
	return tcpAddr.Port, nil
}
