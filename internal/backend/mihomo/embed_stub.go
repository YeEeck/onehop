//go:build !(onehop_bundled && linux && (amd64 || arm64))

package mihomo

// Embedded reports whether this build carries a proxy core inside the binary.
func Embedded() bool { return false }

// UnpackEmbedded extracts a bundled core into <dataDir>/bin and returns its
// path. Builds without a bundled core always return an empty path, which lets
// FindCore fall through to an ordinary external binary.
func UnpackEmbedded(dataDir string) (string, error) { return "", nil }
