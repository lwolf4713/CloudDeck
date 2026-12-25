package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/pbkdf2"
)

const (
	vaultPBKDF2IterLegacy = 200000
	vaultPBKDF2Iter       = 600000
	vaultKeyLen           = 32
	maxVaultFileBytes     = 256 << 20
)

var (
	ErrVaultNotInit      = errors.New("vault not initialized")
	ErrVaultLocked       = errors.New("vault is locked")
	ErrWrongPassword     = errors.New("incorrect vault passphrase")
	ErrVaultFileTooLarge = errors.New("file exceeds vault limit (256 MiB)")
	ErrVaultCorrupted    = errors.New("vault index corrupted")
)

type VaultItem struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Size     int64     `json:"size"`
	MimeType string    `json:"mimeType"`
	AddedAt  time.Time `json:"addedAt"`
	SHA256   string    `json:"sha256"`
}

type vaultHeader struct {
	Salt       string `json:"salt"`
	CheckNonce string `json:"checkNonce"`
	CheckCT    string `json:"checkCt"`
	Iterations int    `json:"iterations,omitempty"`
	CreatedAt  string `json:"createdAt"`
}

type VaultStatus struct {
	Initialized     bool `json:"initialized"`
	Unlocked        bool `json:"unlocked"`
	ItemCount       int  `json:"itemCount"`
	AutoLockMinutes int  `json:"autoLockMinutes"`
}

type VaultManager struct {
	mu           sync.Mutex
	dir          string
	key          []byte
	lastActivity time.Time
	autoLockMins int
}

func NewVaultManager(dataDir string, autoLockMins int) *VaultManager {
	if autoLockMins <= 0 {
		autoLockMins = 15
	}
	v := &VaultManager{
		dir:          filepath.Join(dataDir, "vault"),
		autoLockMins: autoLockMins,
	}
	return v
}

func (v *VaultManager) SetAutoLockMinutes(mins int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if mins <= 0 {
		mins = 15
	}
	v.autoLockMins = mins
}

func (v *VaultManager) headerPath() string { return filepath.Join(v.dir, "header.json") }
func (v *VaultManager) indexPath() string  { return filepath.Join(v.dir, "index.enc") }
func (v *VaultManager) blobPath(id string) string {
	return filepath.Join(v.dir, "blobs", id+".enc")
}

func (v *VaultManager) checkAutoLockLocked() {
	if len(v.key) == 0 {
		return
	}
	if time.Since(v.lastActivity) > time.Duration(v.autoLockMins)*time.Minute {
		wipeBytes(v.key)
		v.key = nil
	}
}

func wipeBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

func (v *VaultManager) Status() VaultStatus {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.checkAutoLockLocked()
	_, err := os.Stat(v.headerPath())
	init := err == nil
	unlocked := len(v.key) == vaultKeyLen
	count := 0
	if unlocked {
		if items, err := v.loadIndexLocked(); err == nil {
			count = len(items)
		}
	}
	return VaultStatus{
		Initialized:     init,
		Unlocked:        unlocked,
		ItemCount:       count,
		AutoLockMinutes: v.autoLockMins,
	}
}

func (v *VaultManager) Init(passphrase string) error {
	if len(strings.TrimSpace(passphrase)) < 6 {
		return errors.New("passphrase must be at least 6 characters")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, err := os.Stat(v.headerPath()); err == nil {
		return errors.New("vault already initialized")
	}
	if err := os.MkdirAll(filepath.Join(v.dir, "blobs"), 0o700); err != nil {
		return err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return fmt.Errorf("csprng read failed: %w", err)
	}
	key := pbkdf2.Key([]byte(passphrase), salt, vaultPBKDF2Iter, vaultKeyLen, sha256.New)
	nonce, ct, err := aesGCMEncrypt(key, []byte("CLOUDDECK_VAULT_OK_V1"))
	if err != nil {
		wipeBytes(key)
		return err
	}
	hdr := vaultHeader{
		Salt:       base64.StdEncoding.EncodeToString(salt),
		CheckNonce: base64.StdEncoding.EncodeToString(nonce),
		CheckCT:    base64.StdEncoding.EncodeToString(ct),
		Iterations: vaultPBKDF2Iter,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
	}
	if err := atomicWriteJSON(v.headerPath(), hdr, 0o600); err != nil {
		wipeBytes(key)
		return err
	}
	v.key = key
	v.lastActivity = time.Now()
	if err := v.saveIndexLocked([]VaultItem{}); err != nil {
		wipeBytes(v.key)
		v.key = nil
		return err
	}
	return nil
}

func (v *VaultManager) Unlock(passphrase string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	raw, err := os.ReadFile(v.headerPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrVaultNotInit
		}
		return err
	}
	var hdr vaultHeader
	if err := json.Unmarshal(raw, &hdr); err != nil {
		return err
	}
	salt, err := base64.StdEncoding.DecodeString(hdr.Salt)
	if err != nil {
		return err
	}
	nonce, err := base64.StdEncoding.DecodeString(hdr.CheckNonce)
	if err != nil {
		return err
	}
	ct, err := base64.StdEncoding.DecodeString(hdr.CheckCT)
	if err != nil {
		return err
	}
	iters := hdr.Iterations
	if iters <= 0 {
		iters = vaultPBKDF2IterLegacy
	}
	key := pbkdf2.Key([]byte(passphrase), salt, iters, vaultKeyLen, sha256.New)
	plain, err := aesGCMDecrypt(key, nonce, ct)
	if err != nil || string(plain) != "CLOUDDECK_VAULT_OK_V1" {
		wipeBytes(key)
		return ErrWrongPassword
	}
	v.key = key
	v.lastActivity = time.Now()
	return nil
}

func (v *VaultManager) Lock() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.key) > 0 {
		wipeBytes(v.key)
		v.key = nil
	}
}

func (v *VaultManager) loadIndexLocked() ([]VaultItem, error) {
	if len(v.key) != vaultKeyLen {
		return nil, ErrVaultLocked
	}
	raw, err := os.ReadFile(v.indexPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []VaultItem{}, nil
		}
		return nil, err
	}
	if len(raw) < 12 {
		return nil, fmt.Errorf("%w: file too short (%d bytes)", ErrVaultCorrupted, len(raw))
	}
	plain, err := aesGCMDecrypt(v.key, raw[:12], raw[12:])
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrVaultCorrupted, err)
	}
	var items []VaultItem
	if err := json.Unmarshal(plain, &items); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrVaultCorrupted, err)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].AddedAt.After(items[j].AddedAt) })
	return items, nil
}

func (v *VaultManager) saveIndexLocked(items []VaultItem) error {
	b, err := json.Marshal(items)
	if err != nil {
		return err
	}
	nonce, ct, err := aesGCMEncrypt(v.key, b)
	if err != nil {
		return err
	}
	out := append(nonce, ct...)
	return atomicWriteFile(v.indexPath(), out, 0o600)
}

func (v *VaultManager) ListFiles() ([]VaultItem, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.checkAutoLockLocked()
	if len(v.key) != vaultKeyLen {
		return nil, ErrVaultLocked
	}
	v.lastActivity = time.Now()
	return v.loadIndexLocked()
}

func (v *VaultManager) StoreFile(name, mimeType string, r io.Reader) (VaultItem, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.checkAutoLockLocked()
	if len(v.key) != vaultKeyLen {
		return VaultItem{}, ErrVaultLocked
	}
	v.lastActivity = time.Now()
	// Read up to maxVaultFileBytes+1 to detect oversize cleanly (never silently truncate)
	plain, err := io.ReadAll(io.LimitReader(r, maxVaultFileBytes+1))
	if err != nil {
		return VaultItem{}, err
	}
	if int64(len(plain)) > maxVaultFileBytes {
		return VaultItem{}, ErrVaultFileTooLarge
	}
	items, err := v.loadIndexLocked()
	if err != nil {
		return VaultItem{}, err
	}
	id, err := randomHexStrict(8)
	if err != nil {
		return VaultItem{}, err
	}
	sum := sha256.Sum256(plain)
	blob, err := aesGCMEncryptAAD(v.key, plain, []byte(id))
	if err != nil {
		return VaultItem{}, err
	}
	if err := os.MkdirAll(filepath.Join(v.dir, "blobs"), 0o700); err != nil {
		return VaultItem{}, err
	}
	blobFile := v.blobPath(id)
	if err := atomicWriteFile(blobFile, blob, 0o600); err != nil {
		return VaultItem{}, err
	}
	item := VaultItem{
		ID:       id,
		Name:     filepath.Base(name),
		Size:     int64(len(plain)),
		MimeType: mimeType,
		AddedAt:  time.Now().UTC(),
		SHA256:   hex.EncodeToString(sum[:]),
	}
	items = append(items, item)
	if err := v.saveIndexLocked(items); err != nil {
		_ = os.Remove(blobFile)
		return VaultItem{}, err
	}
	return item, nil
}

func (v *VaultManager) OpenFile(id string) (VaultItem, []byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.checkAutoLockLocked()
	if len(v.key) != vaultKeyLen {
		return VaultItem{}, nil, ErrVaultLocked
	}
	v.lastActivity = time.Now()
	items, err := v.loadIndexLocked()
	if err != nil {
		return VaultItem{}, nil, err
	}
	var found *VaultItem
	for i := range items {
		if items[i].ID == id {
			found = &items[i]
			break
		}
	}
	if found == nil {
		return VaultItem{}, nil, os.ErrNotExist
	}
	raw, err := os.ReadFile(v.blobPath(id))
	if err != nil {
		return VaultItem{}, nil, err
	}
	if len(raw) < 12 {
		return VaultItem{}, nil, fmt.Errorf("%w: corrupt vault blob", ErrVaultCorrupted)
	}
	// Prefer AAD-bound decryption; fall back to nil AAD for legacy v1.0/v1.1 blobs
	plain, err := aesGCMDecryptAAD(v.key, raw[:12], raw[12:], []byte(id))
	if err != nil {
		var legacyErr error
		plain, legacyErr = aesGCMDecrypt(v.key, raw[:12], raw[12:])
		if legacyErr != nil {
			return VaultItem{}, nil, err
		}
	}
	return *found, plain, nil
}

func (v *VaultManager) DeleteFile(id string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.checkAutoLockLocked()
	if len(v.key) != vaultKeyLen {
		return ErrVaultLocked
	}
	v.lastActivity = time.Now()
	items, err := v.loadIndexLocked()
	if err != nil {
		return err
	}
	next := make([]VaultItem, 0, len(items))
	found := false
	for _, it := range items {
		if it.ID == id {
			found = true
			continue
		}
		next = append(next, it)
	}
	if !found {
		return os.ErrNotExist
	}
	// Persist updated index FIRST; only remove blob after index update succeeds
	if err := v.saveIndexLocked(next); err != nil {
		return err
	}
	_ = os.Remove(v.blobPath(id))
	return nil
}

func aesGCMEncrypt(key, plaintext []byte) (nonce, ciphertext []byte, err error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, err
	}
	nonce = make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, fmt.Errorf("csprng read failed: %w", err)
	}
	ct := gcm.Seal(nil, nonce, plaintext, nil)
	return nonce, ct, nil
}

func aesGCMDecrypt(key, nonce, ciphertext []byte) ([]byte, error) {
	return aesGCMDecryptAAD(key, nonce, ciphertext, nil)
}

func aesGCMEncryptAAD(key, plaintext, aad []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("csprng read failed: %w", err)
	}
	return gcm.Seal(nonce, nonce, plaintext, aad), nil
}

func aesGCMDecryptAAD(key, nonce, ciphertext, aad []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, nonce, ciphertext, aad)
}

func randomHexStrict(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("csprng read failed: %w", err)
	}
	return hex.EncodeToString(b), nil
}

func randomHex(n int) string {
	s, err := randomHexStrict(n)
	if err != nil {
		panic(err)
	}
	return s
}

func sealJSON(key []byte, v any) ([]byte, error) {
	plain, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	nonce, ct, err := aesGCMEncrypt(key, plain)
	if err != nil {
		return nil, err
	}
	return append(nonce, ct...), nil
}

func openJSON(key []byte, blob []byte, out any) error {
	if len(blob) < 12 {
		return errors.New("corrupt encrypted store")
	}
	plain, err := aesGCMDecrypt(key, blob[:12], blob[12:])
	if err != nil {
		return err
	}
	return json.Unmarshal(plain, out)
}

var _ = bytes.NewReader
