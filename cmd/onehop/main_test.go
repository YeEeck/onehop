package main

import (
	"testing"

	"github.com/charmbracelet/x/ansi"

	"onehop/internal/core"
)

// TestNonLoopbackListenNeedsAllowLAN guards the rail that stops a typo from
// publishing an unauthenticated proxy — and keeps the UI from advertising an
// address mihomo would not actually bind.
func TestNonLoopbackListenNeedsAllowLAN(t *testing.T) {
	err := dispatch([]string{"run", "-c", "../../testdata/sample.yaml", "--listen", "0.0.0.0", "--no-provider"})
	if err == nil {
		t.Fatal("0.0.0.0 未加 --allow-lan 时应当拒绝启动")
	}

	err = dispatch([]string{"run", "-c", "../../testdata/sample.yaml", "--listen", "192.168.1.10", "--no-provider"})
	if err == nil {
		t.Fatal("非回环 IP 未加 --allow-lan 时应当拒绝启动")
	}

	// A loopback address with no --allow-lan is the normal path; it must get
	// past the guard (it fails later, on the subscription/core lookup).
	if core.IsLoopbackListen("127.0.0.1") != true {
		t.Fatal("127.0.0.1 应当被认作回环")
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
	if width := ansi.StringWidth(padRight("这是一个很长的名字", 6)); width != 6 {
		t.Fatalf("padRight 结果宽度 = %d, want 6", width)
	}
	// A flag is one grapheme cluster and two columns, whatever the locale says: the
	// same measure the TUI and the renderer use, so the list's columns stay aligned
	// on a subscription whose names begin with one.
	if got := padRight("\U0001F1ED\U0001F1F0 香港", 9); got != "\U0001F1ED\U0001F1F0 香港  " {
		t.Fatalf("国旗名的宽度应当按两个格子算: %q", got)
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
