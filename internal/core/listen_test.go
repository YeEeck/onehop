package core

import "testing"

func TestIsLoopbackListen(t *testing.T) {
	loopback := []string{"", "127.0.0.1", "127.0.0.53", "::1", "[::1]", "localhost", " 127.0.0.1 "}
	for _, value := range loopback {
		if !IsLoopbackListen(value) {
			t.Errorf("IsLoopbackListen(%q) = false, want true", value)
		}
	}

	exposed := []string{
		"0.0.0.0", "::", "[::]", "*",
		"192.168.1.10", "10.0.0.1", "172.19.224.1",
		"2001:db8::1", "example.com",
	}
	for _, value := range exposed {
		if IsLoopbackListen(value) {
			t.Errorf("IsLoopbackListen(%q) = true, want false", value)
		}
	}
}
