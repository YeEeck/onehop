package mihomo

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func gzipped(t *testing.T, payload []byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	if _, err := writer.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestUnpackCoreWritesExecutable(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "bin", "mihomo")
	payload := []byte("#!/bin/sh\necho fake core\n")

	if err := unpackCore(gzipped(t, payload), target); err != nil {
		t.Fatalf("unpackCore: %v", err)
	}

	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("读取解压结果失败: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("解压内容不一致: %q", got)
	}

	// Windows has no Unix permission bits; os.Chmod only toggles read-only
	// there, so the mode assertion only means something on the real target.
	if runtime.GOOS != "windows" {
		info, err := os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o700 {
			t.Fatalf("内核权限 = %o, want 700", info.Mode().Perm())
		}
	}

	// The temporary file must not survive.
	if _, err := os.Stat(target + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("解压后不应残留临时文件")
	}
}

func TestUnpackCoreReplacesStaleBinary(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "mihomo")
	if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := unpackCore(gzipped(t, []byte("new")), target); err != nil {
		t.Fatalf("unpackCore: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new" {
		t.Fatalf("旧内核未被替换: %q", got)
	}
}

func TestUnpackCoreRejectsCorruptArchive(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "mihomo")

	if err := unpackCore([]byte("not gzip at all"), target); err == nil {
		t.Fatal("损坏的压缩包应当报错")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("解压失败时不应留下目标文件")
	}
	if _, err := os.Stat(target + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("解压失败时不应留下临时文件")
	}
}

func TestUnpackCoreRejectsEmptyArchive(t *testing.T) {
	if err := unpackCore(nil, filepath.Join(t.TempDir(), "mihomo")); err == nil {
		t.Fatal("空内核应当报错")
	}
}

func TestCoreIsCurrentTracksStamp(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "mihomo")
	archive := gzipped(t, []byte("core"))

	if coreIsCurrent(dir, target, archive) {
		t.Fatal("未解压时不应认为内核已就绪")
	}

	if err := unpackCore(archive, target); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, coreStampName), []byte(coreStamp(archive)), 0o600); err != nil {
		t.Fatal(err)
	}
	if !coreIsCurrent(dir, target, archive) {
		t.Fatal("解压并写入 stamp 后应当认为内核已就绪")
	}

	// A different archive means a new build: force a re-extract.
	other := gzipped(t, []byte("a different core payload"))
	if coreIsCurrent(dir, target, other) {
		t.Fatal("内核版本变化后不应复用旧文件")
	}
}
