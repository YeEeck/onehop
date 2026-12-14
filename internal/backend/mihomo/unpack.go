package mihomo

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"onehop/internal/state"
)

// CoreVersion identifies the mihomo build that bundled releases carry.
//
// Keep it in step with CORE_VERSION in the Makefile.
const CoreVersion = "v1.19.35"

// coreStampName records which bundled core is currently unpacked, so an
// upgraded onehop replaces a stale core instead of running it forever.
const coreStampName = "mihomo.stamp"

// coreStamp is a cheap identity for the embedded archive.
func coreStamp(archive []byte) string {
	return fmt.Sprintf("%s/%d", CoreVersion, len(archive))
}

// unpackCore decompresses archive into target atomically and returns target.
//
// Writing to a temporary file and renaming means an interrupted run can never
// leave a half-written executable behind for the next run to try to execute.
func unpackCore(archive []byte, target string) error {
	if len(archive) == 0 {
		return errors.New("内置内核为空")
	}
	if err := os.MkdirAll(filepath.Dir(target), state.DirMode); err != nil {
		return fmt.Errorf("创建内核目录失败: %w", err)
	}

	temp := target + ".tmp"
	file, err := os.OpenFile(temp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o700)
	if err != nil {
		return fmt.Errorf("写入内核失败: %w", err)
	}

	if err := gunzipInto(archive, file); err != nil {
		file.Close()
		_ = os.Remove(temp)
		return err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(temp)
		return fmt.Errorf("写入内核失败: %w", err)
	}
	if err := os.Chmod(temp, 0o700); err != nil {
		_ = os.Remove(temp)
		return fmt.Errorf("设置内核权限失败: %w", err)
	}
	if err := os.Rename(temp, target); err != nil {
		_ = os.Remove(temp)
		return fmt.Errorf("安装内核失败: %w", err)
	}
	return nil
}

func gunzipInto(archive []byte, dst io.Writer) error {
	// bytes.Reader avoids copying the (tens of megabytes) archive into a string.
	reader, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return fmt.Errorf("内置内核已损坏: %w", err)
	}
	defer reader.Close()
	if _, err := io.Copy(dst, reader); err != nil {
		return fmt.Errorf("解压内核失败: %w", err)
	}
	return nil
}

// coreIsCurrent reports whether target already holds the stamped build.
func coreIsCurrent(binDir, target string, archive []byte) bool {
	stamp, err := os.ReadFile(filepath.Join(binDir, coreStampName))
	if err != nil {
		return false
	}
	if strings.TrimSpace(string(stamp)) != coreStamp(archive) {
		return false
	}
	return usable(target)
}
