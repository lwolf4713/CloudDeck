//go:build !windows

package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// loadOrCreateMasterKey loads or creates the 32-byte machine-local key with 0600 permissions.
func loadOrCreateMasterKey(dataDir string) ([]byte, error) {
	p := filepath.Join(dataDir, "master.key")
	raw, err := os.ReadFile(p)
	if err == nil {
		if len(raw) != 32 {
			return nil, fmt.Errorf("corrupted master.key (%d bytes)", len(raw))
		}
		return raw, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read master.key: %w", err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("csprng read failed: %w", err)
	}
	if err := atomicWriteFile(p, key, 0o600); err != nil {
		return nil, err
	}
	return key, nil
}
