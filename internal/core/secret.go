package core

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
)

// secretBytes is the entropy behind the controller secret.
const secretBytes = 24

// RandomSecret returns a fresh hex secret for the engine's control API.
func RandomSecret() (string, error) {
	buf := make([]byte, secretBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("生成 controller secret 失败: %w", err)
	}
	return hex.EncodeToString(buf), nil
}
