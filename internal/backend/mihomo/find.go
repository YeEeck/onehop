package mihomo

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// CoreEnvVar lets an operator point onehop at a specific binary.
const CoreEnvVar = "ONEHOP_CORE"

// legacyEnvVar is honoured because the earlier prototype documented it.
const legacyEnvVar = "MIHOMO_BIN"

// FindCore resolves the mihomo executable.
//
// The order is deliberate: everything a deployment can carry for itself is
// tried before the host's PATH, so onehop works on a box that never installed
// mihomo.
//
//  1. explicit --core
//  2. $ONEHOP_CORE (and the legacy $MIHOMO_BIN)
//  3. next to the onehop binary   (tarball layout)
//  4. <dataDir>/bin/mihomo        (unpacked embedded core)
//  5. $PATH
//  6. ./mihomo
//  7. /usr/local/bin, /usr/bin
//
// Step 4 is where an embedded core lands; see UnpackEmbedded.
func FindCore(explicit, dataDir string) (string, error) {
	candidates := make([]string, 0, 8)

	if explicit != "" {
		candidates = append(candidates, explicit)
	}
	for _, env := range []string{CoreEnvVar, legacyEnvVar} {
		if value := os.Getenv(env); value != "" {
			candidates = append(candidates, value)
		}
	}
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), coreFileName()))
	}
	if dataDir != "" {
		candidates = append(candidates, filepath.Join(dataDir, "bin", coreFileName()))
	}
	if path, err := exec.LookPath(coreFileName()); err == nil {
		candidates = append(candidates, path)
	}
	candidates = append(candidates, "mihomo")
	if runtime.GOOS != "windows" {
		candidates = append(candidates, "/usr/local/bin/mihomo", "/usr/bin/mihomo")
	}

	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		abs, err := filepath.Abs(candidate)
		if err != nil {
			continue
		}
		if usable(abs) {
			return abs, nil
		}
	}

	// Nothing on disk: fall back to an embedded core if this build carries one.
	if built, err := UnpackEmbedded(dataDir); err == nil && built != "" {
		return built, nil
	}

	return "", errors.New("找不到 mihomo 内核：请用 --core 指定路径、设置 " + CoreEnvVar + "，或把 mihomo 放在 onehop 同目录下")
}

// CheckCore runs a cheap sanity check that the resolved path is executable.
func CheckCore(path string) error {
	if !usable(path) {
		return errors.New("内核不可执行: " + path)
	}
	return nil
}

func coreFileName() string {
	if runtime.GOOS == "windows" {
		return "mihomo.exe"
	}
	return "mihomo"
}

// usable reports whether path is a regular executable file.
func usable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode()&0o111 != 0
}
