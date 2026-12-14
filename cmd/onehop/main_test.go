package main

import (
	"testing"

	"github.com/mattn/go-runewidth"
)

// TestIsWildcardListen guards the rail that stops a typo from publishing an
// unauthenticated proxy to the network.
func TestIsWildcardListen(t *testing.T) {
	wildcards := []string{"", "0.0.0.0", "::", "[::]", "*", " 0.0.0.0 "}
	for _, value := range wildcards {
		if !isWildcardListen(value) {
			t.Errorf("isWildcardListen(%q) = false, want true", value)
		}
	}

	loopback := []string{"127.0.0.1", "::1", "localhost", "192.168.1.10"}
	for _, value := range loopback {
		if isWildcardListen(value) {
			t.Errorf("isWildcardListen(%q) = true, want false", value)
		}
	}
}

func TestPadRightTruncatesByDisplayWidth(t *testing.T) {
	if got := padRight("abc", 5); got != "abc  " {
		t.Fatalf("padRight(abc,5) = %q", got)
	}
	// CJK characters occupy two columns each.
	if got := padRight("节点", 4); got != "节点" {
		t.Fatalf("padRight(节点,4) = %q", got)
	}
	// Contract: the result is always exactly the requested display width.
	// Truncation keeps "这是…" (5 columns) and the pad makes up the sixth.
	if got := padRight("这是一个很长的名字", 6); got != "这是… " {
		t.Fatalf("padRight 截断结果异常: %q", got)
	}
	if width := runewidth.StringWidth(padRight("这是一个很长的名字", 6)); width != 6 {
		t.Fatalf("padRight 结果宽度 = %d, want 6", width)
	}
}

func TestDispatchUnknownCommandIsUsageError(t *testing.T) {
	err := dispatch([]string{"nope"})
	if err == nil {
		t.Fatal("未知命令应当报错")
	}
	if _, ok := err.(exitCode); !ok {
		t.Fatalf("未知命令应当返回 exitCode，实际 %T", err)
	}
}

func TestDispatchRequiresConfig(t *testing.T) {
	for _, command := range []string{"run", "list", "check"} {
		if err := dispatch([]string{command}); err == nil {
			t.Errorf("%s 缺少 -c 时应当报错", command)
		}
	}
}
