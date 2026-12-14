package state

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestEnsureDirCreatesPrivateDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "onehop")

	got, err := EnsureDir(dir)
	if err != nil {
		t.Fatalf("EnsureDir: %v", err)
	}
	if got != dir {
		t.Fatalf("EnsureDir = %q, want %q", got, dir)
	}

	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() {
		t.Fatal("应当创建目录")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Fatalf("目录权限 = %o, want 700", info.Mode().Perm())
	}
}

func TestEnsureDirTightensExistingPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 没有 Unix 权限位")
	}
	dir := filepath.Join(t.TempDir(), "loose")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := EnsureDir(dir); err != nil {
		t.Fatalf("EnsureDir: %v", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("已存在的目录权限应当被收紧，实际 %o", info.Mode().Perm())
	}
}

func TestEnsureDirRejectsEmptyPath(t *testing.T) {
	if _, err := EnsureDir(""); err == nil {
		t.Fatal("空路径应当报错")
	}
}

// TestWritePrivateFileKeepsCredentialsUnreadable covers the security-critical
// guarantee: runtime.yaml holds node passwords and must be 0600.
func TestWritePrivateFileKeepsCredentialsUnreadable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runtime.yaml")

	if err := WritePrivateFile(path, []byte("secret: hunter2")); err != nil {
		t.Fatalf("WritePrivateFile: %v", err)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "secret: hunter2" {
		t.Fatalf("内容不一致: %q", content)
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("运行配置权限 = %o, want 600", info.Mode().Perm())
		}
	}
}

// TestWritePrivateFileTightensExistingFile is the regression that matters: a
// file that is already world-readable must not keep its mode.
func TestWritePrivateFileTightensExistingFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 没有 Unix 权限位")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "runtime.yaml")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := WritePrivateFile(path, []byte("new")); err != nil {
		t.Fatalf("WritePrivateFile: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("已存在的文件权限应当被收紧，实际 %o", info.Mode().Perm())
	}
}

func TestRemoveFileToleratesMissingFile(t *testing.T) {
	dir := t.TempDir()
	if err := RemoveFile(filepath.Join(dir, "nope")); err != nil {
		t.Fatalf("删除不存在的文件不应报错: %v", err)
	}
	if err := RemoveFile(""); err != nil {
		t.Fatalf("空路径不应报错: %v", err)
	}
}

func TestDefaultBaseDirHonoursXDG(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", filepath.Join(t.TempDir(), "xdg"))

	got, err := DefaultBaseDir()
	if err != nil {
		t.Fatalf("DefaultBaseDir: %v", err)
	}
	want := filepath.Join(os.Getenv("XDG_DATA_HOME"), "onehop")
	if got != want {
		t.Fatalf("DefaultBaseDir = %q, want %q", got, want)
	}
}

func TestDefaultBaseDirFallsBackToHome(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	got, err := DefaultBaseDir()
	if err != nil {
		t.Fatalf("DefaultBaseDir: %v", err)
	}
	if filepath.Base(got) != "onehop" {
		t.Fatalf("DefaultBaseDir = %q, 应当以 onehop 结尾", got)
	}
	if !filepath.IsAbs(got) {
		t.Fatalf("DefaultBaseDir = %q, 应当是绝对路径", got)
	}
}
