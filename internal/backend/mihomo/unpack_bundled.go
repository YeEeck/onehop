//go:build onehop_bundled && linux && (amd64 || arm64)

package mihomo

import (
	"errors"
	"path/filepath"

	"onehop/internal/state"
)

// Embedded reports that this build carries its own proxy core, so the target
// host needs nothing installed.
func Embedded() bool { return true }

// UnpackEmbedded writes the bundled core to <dataDir>/bin/mihomo and returns
// that path, re-extracting only when the stamped build differs.
//
// The core is unpacked and executed rather than linked: onehop stays a plain
// Go program with a single, observable child process to manage and signal.
func UnpackEmbedded(dataDir string) (string, error) {
	if dataDir == "" {
		return "", errors.New("数据目录为空")
	}
	if len(coreArchive) == 0 {
		return "", errors.New("内置内核为空")
	}

	binDir := filepath.Join(dataDir, "bin")
	if _, err := state.EnsureDir(binDir); err != nil {
		return "", err
	}
	target := filepath.Join(binDir, coreFileName())

	if coreIsCurrent(binDir, target, coreArchive) {
		return target, nil
	}
	if err := unpackCore(coreArchive, target); err != nil {
		return "", err
	}

	// A missing stamp only costs one extra extraction next run, never
	// correctness, so a failure here is not fatal.
	_ = state.WritePrivateFile(filepath.Join(binDir, coreStampName), []byte(coreStamp(coreArchive)))
	return target, nil
}
