package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"onehop/internal/subscription"
)

const (
	fetchTargetDisplay = "./subscription.yaml"
	fetchUsage         = "onehop fetch [-o <文件路径>] [--force] <订阅链接>"
)

var errInvalidFetchURL = errors.New("订阅链接无效：必须显式带 http:// 或 https:// 且包含主机名")

// cmdFetch downloads one subscription link and saves the raw response bytes to
// the requested file (default ./subscription.yaml). It only downloads: check
// and run are never started.
func cmdFetch(args []string) error {
	fs := flag.NewFlagSet("fetch", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	output := fs.String("o", fetchTargetDisplay, "订阅保存路径")
	fs.StringVar(output, "output", fetchTargetDisplay, "订阅保存路径")
	force := fs.Bool("force", false, "覆盖已存在的目标")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			usage()
			return nil
		}
		// Parse errors can echo an argument, which may contain a URL token; do
		// not repeat them.
		return usageError("fetch 不支持的选项或参数；用法: " + fetchUsage)
	}

	if fs.NArg() == 0 {
		return usageError("fetch 需要一个订阅链接；用法: " + fetchUsage)
	}
	if fs.NArg() > 1 {
		return usageError("fetch 只接受一个订阅链接；用法: " + fetchUsage)
	}
	if strings.TrimSpace(*output) == "" {
		return usageError("fetch 的 -o/--output 不能为空；用法: " + fetchUsage)
	}

	rawURL := fs.Arg(0)
	if err := validateFetchURL(rawURL); err != nil {
		return usageError(err.Error())
	}

	// Path errors and conflicts must be reported before any request is sent, so
	// the link and its token are not used for a download that could not be
	// saved.
	target := *output
	if err := checkFetchTarget(target, *force); err != nil {
		return err
	}

	data, err := subscription.Download(rawURL, subscription.DownloadOptions{})
	if err != nil {
		return err
	}
	if err := subscription.ValidateSubscriptionYAML(data); err != nil {
		return fmt.Errorf("校验订阅失败: %w", err)
	}

	if *force {
		if err := replaceSubscription(target, data); err != nil {
			return err
		}
	} else {
		if err := saveNewSubscription(target, data); err != nil {
			return err
		}
	}

	// With -o the user-provided path text is shown verbatim in both lines.
	fmt.Printf("已保存: %s\n", target)
	fmt.Printf("下一步: onehop check -c %s\n", target)
	return nil
}

func validateFetchURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return errInvalidFetchURL
	}
	if !strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https") {
		return errInvalidFetchURL
	}
	if parsed.Hostname() == "" {
		return errInvalidFetchURL
	}
	return nil
}

// checkFetchTarget validates the destination before any request is sent. It
// never creates or modifies anything. The parent directory must already be a
// directory, and a directory target is refused even with --force. Any other
// existing target entry (including a symlink) is a conflict unless --force is
// set.
func checkFetchTarget(target string, force bool) error {
	parent := filepath.Dir(target)
	parentInfo, err := os.Stat(parent)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("目标 %s 的父目录不存在: %s（不会自动创建目录）", target, parent)
		}
		return fmt.Errorf("检查目标父目录 %s 失败: %w", parent, err)
	}
	if !parentInfo.IsDir() {
		return fmt.Errorf("目标 %s 的父目录不是目录: %s", target, parent)
	}

	info, err := os.Lstat(target)
	if err == nil {
		if info.IsDir() {
			return fmt.Errorf("目标 %s 是目录，拒绝覆盖", target)
		}
		if !force {
			return fmt.Errorf("目标 %s 已存在，拒绝覆盖", target)
		}
		return nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return fmt.Errorf("检查目标 %s 失败: %w", target, err)
}

// saveNewSubscription creates the target exclusively, so an existing entry is
// never overwritten even if it appears between the preflight check and the
// open. On any write, chmod or close failure the partial file is removed
// again. The explicit Chmod keeps the final mode at 0600 regardless of the
// process umask.
func saveNewSubscription(target string, data []byte) error {
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return fmt.Errorf("目标 %s 已存在，拒绝覆盖", target)
		}
		return fmt.Errorf("保存订阅失败: %w", err)
	}

	keep := false
	defer func() {
		if keep {
			return
		}
		_ = file.Close()
		_ = os.Remove(target)
	}()

	if _, err := file.Write(data); err != nil {
		return fmt.Errorf("保存订阅失败: %w", err)
	}
	if err := file.Chmod(0o600); err != nil {
		return fmt.Errorf("设置订阅文件权限失败: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("保存订阅失败: %w", err)
	}
	keep = true
	return nil
}

// replaceSubscription writes the complete content to a temp file in the
// target's own directory, sets mode 0600, closes it, and only then renames it
// over the target. Renaming replaces the target entry itself, so a symlink is
// replaced rather than followed. Any failure before the rename leaves the old
// target untouched and removes the temp file.
func replaceSubscription(target string, data []byte) error {
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".onehop-fetch-*.tmp")
	if err != nil {
		return fmt.Errorf("创建临时文件失败: %w", err)
	}
	tmpPath := tmp.Name()
	replaced := false
	defer func() {
		if replaced {
			return
		}
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}()

	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("保存订阅失败: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		return fmt.Errorf("设置订阅文件权限失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("保存订阅失败: %w", err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return fmt.Errorf("替换目标 %s 失败: %w", target, err)
	}
	replaced = true
	return nil
}
