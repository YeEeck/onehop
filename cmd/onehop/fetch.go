package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"onehop/internal/subscription"
)

const (
	fetchTargetDisplay = "./subscription.yaml"
	fetchTargetFile    = "subscription.yaml"
)

var errInvalidFetchURL = errors.New("订阅链接无效：必须显式带 http:// 或 https:// 且包含主机名")

// cmdFetch downloads one subscription link and saves the raw response bytes as
// ./subscription.yaml. It only downloads: check and run are never started.
func cmdFetch(args []string) error {
	fs := flag.NewFlagSet("fetch", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			usage()
			return nil
		}
		// Parse errors can echo an argument, which may contain a URL token; do
		// not repeat them.
		return usageError("fetch 不支持的选项或参数；用法: onehop fetch <订阅链接>")
	}

	if fs.NArg() == 0 {
		return usageError("fetch 需要一个订阅链接；用法: onehop fetch <订阅链接>")
	}
	if fs.NArg() > 1 {
		return usageError("fetch 只接受一个订阅链接；用法: onehop fetch <订阅链接>")
	}

	rawURL := fs.Arg(0)
	if err := validateFetchURL(rawURL); err != nil {
		return usageError(err.Error())
	}

	// A conflict must be reported before any request is sent, so the link and
	// its token are not used for a download that could not be saved.
	if err := refuseExistingFetchTarget(); err != nil {
		return err
	}

	data, err := subscription.Download(rawURL, subscription.DownloadOptions{})
	if err != nil {
		return err
	}
	if err := subscription.ValidateSubscriptionYAML(data); err != nil {
		return fmt.Errorf("校验订阅失败: %w", err)
	}
	if err := saveNewSubscription(data); err != nil {
		return err
	}

	fmt.Printf("已保存: %s\n", fetchTargetDisplay)
	fmt.Printf("下一步: onehop check -c %s\n", fetchTargetDisplay)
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

func refuseExistingFetchTarget() error {
	info, err := os.Lstat(fetchTargetFile)
	if err == nil {
		if info.IsDir() {
			return fmt.Errorf("目标 %s 是目录，拒绝覆盖", fetchTargetDisplay)
		}
		return fmt.Errorf("目标 %s 已存在，拒绝覆盖", fetchTargetDisplay)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("检查目标 %s 失败: %w", fetchTargetDisplay, err)
	}
	return nil
}

// saveNewSubscription creates the target exclusively, so an existing entry is
// never overwritten. On any write, chmod or close failure the partial file is
// removed again. The explicit Chmod keeps the final mode at 0600 regardless of
// the process umask.
func saveNewSubscription(data []byte) error {
	file, err := os.OpenFile(fetchTargetFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return fmt.Errorf("目标 %s 已存在，拒绝覆盖", fetchTargetDisplay)
		}
		return fmt.Errorf("保存订阅失败: %w", err)
	}

	keep := false
	defer func() {
		if keep {
			return
		}
		_ = file.Close()
		_ = os.Remove(fetchTargetFile)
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
