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
	vaultPBKDF2Iter = 200000
	vaultKeyLen     = 32
)

var (
	ErrVaultNotInit  = errors.New("vault not initialized")
	ErrVaultLocked   = errors.New("vault is locked")
	ErrWrongPassword = errors.New("incorrect vault passphrase")
)

type VaultItem struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	MimeType  string    `json:"mimeType"`
	AddedAt   time.Time `json:"addedAt"`
	SHA256    string    `json:"sha256"`
}

type vaultHeader struct {
	Salt       string `json:"salt"`
	CheckNonce string `json:"checkNonce"`
	CheckCT    string `json:"checkCt"`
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
		return err
	}
	key := pbkdf2.Key([]byte(passphrase), salt, vaultPBKDF2Iter, vaultKeyLen, sha256.New)
	nonce, ct, err := aesGCMEncrypt(key, []byte("CLOUDDECK_VAULT_OK_V1"))
	if err != nil {
		return err
	}
	hdr := vaultHeader{
		Salt:       base64.StdEncoding.EncodeToString(salt),
		CheckNonce: base64.StdEncoding.EncodeToString(nonce),
		CheckCT:    base64.StdEncoding.EncodeToString(ct),
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
	}
	if err := atomicWriteJSON(v.headerPath(), hdr, 0o600); err != nil {
		return err
	}
	v.key = key
	v.lastActivity = time.Now()
	return v.saveIndexLocked([]VaultItem{})
}

func (v *VaultManager) Unlock(passphrase string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	raw, err := os.ReadFile(v.headerPath())
	if err != nil {
		if os.IsNotExist(err) {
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
	key := pbkdf2.Key([]byte(passphrase), salt, vaultPBKDF2Iter, vaultKeyLen, sha256.New)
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
		if os.IsNotExist(err) {
			return []VaultItem{}, nil
		}
		return nil, err
	}
	if len(raw) < 12 {
		return []VaultItem{}, nil
	}
	plain, err := aesGCMDecrypt(v.key, raw[:12], raw[12:])
	if err != nil {
		return nil, err
	}
	var items []VaultItem
	if err := json.Unmarshal(plain, &items); err != nil {
		return nil, err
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
	tmp := v.indexPath() + ".tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, v.indexPath())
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
	plain, err := io.ReadAll(io.LimitReader(r, 256<<20))
	if err != nil {
		return VaultItem{}, err
	}
	sum := sha256.Sum256(plain)
	nonce, ct, err := aesGCMEncrypt(v.key, plain)
	if err != nil {
		return VaultItem{}, err
	}
	if err := os.MkdirAll(filepath.Join(v.dir, "blobs"), 0o700); err != nil {
		return VaultItem{}, err
	}
	id := randomHex(8)
	blob := append(nonce, ct...)
	if err := os.WriteFile(v.blobPath(id), blob, 0o600); err != nil {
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
	items, err := v.loadIndexLocked()
	if err != nil {
		return VaultItem{}, err
	}
	items = append(items, item)
	if err := v.saveIndexLocked(items); err != nil {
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
		return VaultItem{}, nil, errors.New("corrupt vault blob")
	}
	plain, err := aesGCMDecrypt(v.key, raw[:12], raw[12:])
	if err != nil {
		return VaultItem{}, nil, err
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
	for _, it := range items {
		if it.ID == id {
			_ = os.Remove(v.blobPath(id))
			continue
		}
		next = append(next, it)
	}
	return v.saveIndexLocked(next)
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
		return nil, nil, err
	}
	ct := gcm.Seal(nil, nonce, plaintext, nil)
	return nonce, ct, nil
}

func aesGCMDecrypt(key, nonce, ciphertext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, nonce, ciphertext, nil)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Machine-local credential sealing for saved drive secrets (vault.enc).
func loadOrCreateMasterKey(dataDir string) ([]byte, error) {
	p := filepath.Join(dataDir, "master.key")
	if b, err := os.ReadFile(p); err == nil && len(b) == 32 {
		return b, nil
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := os.WriteFile(p, key, 0o600); err != nil {
		return nil, err
	}
	return key, nil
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
