// Package state owns where onehop keeps its private runtime data.
//
// Everything lives under one directory so that uninstalling is a single
// rm -rf: no systemd unit, no /etc entry, no scattered files.
package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// DirMode makes the data directory readable only by its owner.
const DirMode os.FileMode = 0o700

// FileMode is used for the generated runtime config, which contains node
// credentials and must not be readable by anyone else.
const FileMode os.FileMode = 0o600

// DefaultBaseDir honours $XDG_DATA_HOME and otherwise uses
// ~/.local/share/onehop.
func DefaultBaseDir() (string, error) {
	if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
		return filepath.Join(xdg, "onehop"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("无法确定用户主目录: %w", err)
	}
	return filepath.Join(home, ".local", "share", "onehop"), nil
}

// EnsureDir creates dir with 0700 and forces the mode even when it already
// existed with looser permissions.
func EnsureDir(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("数据目录为空")
	}
	if err := os.MkdirAll(dir, DirMode); err != nil {
		return "", fmt.Errorf("创建数据目录失败: %w", err)
	}
	if err := os.Chmod(dir, DirMode); err != nil {
		return "", fmt.Errorf("设置数据目录权限失败: %w", err)
	}
	return dir, nil
}

// WritePrivateFile writes data to path with 0600.
//
// os.WriteFile alone is not enough: it leaves the mode of an existing file
// untouched, so a runtime.yaml that somehow became world-readable would stay
// that way. The explicit Chmod closes that hole.
func WritePrivateFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), DirMode); err != nil {
		return fmt.Errorf("创建目录失败: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, FileMode)
	if err != nil {
		return fmt.Errorf("写入 %s 失败: %w", filepath.Base(path), err)
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return fmt.Errorf("写入 %s 失败: %w", filepath.Base(path), err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("写入 %s 失败: %w", filepath.Base(path), err)
	}
	if err := os.Chmod(path, FileMode); err != nil {
		return fmt.Errorf("设置 %s 权限失败: %w", filepath.Base(path), err)
	}
	return nil
}

// RemoveFile deletes path, tolerating its absence.
func RemoveFile(path string) error {
	if path == "" {
		return nil
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
