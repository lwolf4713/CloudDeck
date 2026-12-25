//go:build windows

package main

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

var dpapiMagic = []byte("CDDPAPI1")

func dpapiProtect(plain []byte) ([]byte, error) {
	if len(plain) == 0 {
		return nil, errors.New("empty plaintext for DPAPI protect")
	}
	in := windows.DataBlob{
		Size: uint32(len(plain)),
		Data: &plain[0],
	}
	var out windows.DataBlob
	if err := windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, fmt.Errorf("CryptProtectData: %w", err)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	protected := unsafe.Slice(out.Data, out.Size)
	buf := make([]byte, len(dpapiMagic)+len(protected))
	copy(buf, dpapiMagic)
	copy(buf[len(dpapiMagic):], protected)
	return buf, nil
}

func dpapiUnprotect(blob []byte) ([]byte, error) {
	if len(blob) <= len(dpapiMagic) || !bytes.HasPrefix(blob, dpapiMagic) {
		return nil, errors.New("invalid DPAPI header")
	}
	payload := blob[len(dpapiMagic):]
	in := windows.DataBlob{
		Size: uint32(len(payload)),
		Data: &payload[0],
	}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, fmt.Errorf("CryptUnprotectData: %w", err)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	plain := make([]byte, out.Size)
	copy(plain, unsafe.Slice(out.Data, out.Size))
	return plain, nil
}

// loadOrCreateMasterKey protects master.key with Windows DPAPI (CurrentUser scope).
// Legacy 32-byte plaintext master.key files are migrated transparently to DPAPI.
func loadOrCreateMasterKey(dataDir string) ([]byte, error) {
	p := filepath.Join(dataDir, "master.key")
	raw, err := os.ReadFile(p)
	if err == nil {
		if bytes.HasPrefix(raw, dpapiMagic) {
			key, uerr := dpapiUnprotect(raw)
			if uerr != nil {
				return nil, fmt.Errorf("decrypt master.key via DPAPI: %w", uerr)
			}
			if len(key) != 32 {
				return nil, fmt.Errorf("corrupted master.key: unexpected key length %d", len(key))
			}
			return key, nil
		}
		if len(raw) == 32 {
			// Seamless migration from legacy plaintext master.key to DPAPI
			if protected, perr := dpapiProtect(raw); perr == nil {
				_ = atomicWriteFile(p, protected, 0o600)
			}
			return raw, nil
		}
		return nil, fmt.Errorf("corrupted master.key (%d bytes)", len(raw))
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
	protected, err := dpapiProtect(key)
	if err != nil {
		return nil, err
	}
	if err := atomicWriteFile(p, protected, 0o600); err != nil {
		return nil, err
	}
	return key, nil
}
