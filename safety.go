package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"

	"clouddeck/drivers"
)

var (
	reBearerSecret = regexp.MustCompile(`(?i)(Bearer\s+)[A-Za-z0-9._~+/=-]{6,}`)
	reKVSecret     = regexp.MustCompile(`(?i)((?:access_?token|refresh_?token|token|password|passwd|pwd|secret_?key|secret|api_?key|authorization)"?\s*[:=]\s*"?)([^\s&",;\r\n]{3,})`)
	reURLAuth      = regexp.MustCompile(`(https?://[^\s:/@]+):([^\s@]+)@`)
	reCookieHeader = regexp.MustCompile(`(?i)\b((?:set-)?cookie"?\s*[:=]\s*"?)([^\r\n]+)`)
	reAuthHeader   = regexp.MustCompile(`(?i)\b(authorization"?\s*[:=]\s*"?)([^\r\n]+)`)
	reSignedQuery  = regexp.MustCompile(`(?i)([?&](?:x-amz-(?:signature|credential|security-token)|signature|sig|access_?token|auth)=)([^\s&#"']+)`)
)

// RedactSecrets strips bearer tokens, passwords, secret keys, cookies, Authorization
// headers, signed-URL parameters, and URL credentials from any string before it can
// enter logs, alerts, audit records, or error summaries.
func RedactSecrets(s string) string {
	if s == "" {
		return s
	}
	s = reURLAuth.ReplaceAllString(s, "${1}:[REDACTED]@")
	s = reCookieHeader.ReplaceAllString(s, "${1}[REDACTED]")
	s = reAuthHeader.ReplaceAllString(s, "${1}[REDACTED]")
	s = reSignedQuery.ReplaceAllString(s, "${1}[REDACTED]")
	s = reBearerSecret.ReplaceAllString(s, "${1}[REDACTED]")
	s = reKVSecret.ReplaceAllString(s, "${1}[REDACTED]")
	return s
}

// redactError returns a secret-scrubbed error message suitable for API responses.
func redactError(err error) string {
	if err == nil {
		return "unknown error"
	}
	return RedactSecrets(err.Error())
}

type FileVersion struct {
	ID           string    `json:"id"`
	DriveID      string    `json:"driveId"`
	OriginalPath string    `json:"originalPath"`
	FileName     string    `json:"fileName"`
	Size         int64     `json:"size"`
	SHA256       string    `json:"sha256"`
	Reason       string    `json:"reason"`
	BlobName     string    `json:"blobName"`
	CreatedAt    time.Time `json:"createdAt"`
}

type versionIndexFile struct {
	Versions []FileVersion `json:"versions"`
}

const maxVersionSnapshotBytes = 256 << 20 // 256 MiB cap per version snapshot

type VersionManager struct {
	mu         sync.RWMutex
	baseDir    string
	store      *Store
	versions   []FileVersion
	maxPerFile int
	retainDays int
}

func NewVersionManager(dataDir string, store *Store) *VersionManager {
	base := filepath.Join(dataDir, "versions")
	_ = os.MkdirAll(base, 0o700)
	vm := &VersionManager{
		baseDir:    base,
		store:      store,
		maxPerFile: 5,
		retainDays: 30,
	}
	vm.load()
	return vm
}

func (vm *VersionManager) indexPath() string {
	return filepath.Join(vm.baseDir, "index.json")
}

func (vm *VersionManager) load() {
	raw, err := os.ReadFile(vm.indexPath())
	if err != nil {
		return
	}
	var idx versionIndexFile
	if err := json.Unmarshal(raw, &idx); err == nil {
		vm.versions = idx.Versions
	}
}

func (vm *VersionManager) saveLocked() error {
	raw, err := json.MarshalIndent(versionIndexFile{Versions: vm.versions}, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(vm.indexPath(), raw, 0o600)
}

func (vm *VersionManager) blobPath(driveID, blobName string) (string, error) {
	safeDrive := filepath.Base(driveID)
	safeBlob := filepath.Base(blobName)
	if safeDrive == "." || safeDrive == ".." || safeDrive == "" || safeBlob == "." || safeBlob == ".." || safeBlob == "" {
		return "", errors.New("invalid version blob path")
	}
	return filepath.Join(vm.baseDir, safeDrive, safeBlob), nil
}

func (vm *VersionManager) limits() (maxPerFile, retainDays int) {
	maxPerFile = vm.maxPerFile
	retainDays = vm.retainDays
	if vm.store != nil {
		st := vm.store.GetSettings()
		if st.MaxVersionsPerFile > 0 {
			maxPerFile = st.MaxVersionsPerFile
		}
		if st.RecycleRetentionDays > 0 {
			retainDays = st.RecycleRetentionDays
		}
	}
	return maxPerFile, retainDays
}

// SnapshotFromDriver saves a versioned copy of an existing file before it is overwritten or modified.
// If the file does not exist yet or is a directory, it returns nil without error.
func (vm *VersionManager) SnapshotFromDriver(ctx context.Context, drv drivers.Driver, driveID, vpath, reason string) (*FileVersion, error) {
	vpath = cleanVPath(vpath)
	if vpath == "/" || drv == nil {
		return nil, nil
	}
	stat, err := drv.Stat(ctx, vpath)
	if err != nil {
		if errors.Is(err, drivers.ErrNotFound) || os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if stat.IsDir || stat.Size > maxVersionSnapshotBytes {
		return nil, nil
	}
	rc, _, _, err := drv.Open(ctx, vpath, 0, 0)
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	idHex, err := randomHexStrict(6)
	if err != nil {
		return nil, err
	}
	vid := "ver-" + idHex
	blobName := vid + ".bin"
	driveDir := filepath.Join(vm.baseDir, filepath.Base(driveID))
	if err := os.MkdirAll(driveDir, 0o700); err != nil {
		return nil, err
	}
	dstPath, err := vm.blobPath(driveID, blobName)
	if err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(driveDir, ".ver-*.tmp")
	if err != nil {
		return nil, err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(rc, maxVersionSnapshotBytes+1))
	closeErr := tmp.Close()
	if copyErr != nil {
		return nil, copyErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if n > maxVersionSnapshotBytes {
		return nil, nil
	}
	if err := os.Rename(tmpName, dstPath); err != nil {
		return nil, err
	}
	cleanup = false

	ver := FileVersion{
		ID:           vid,
		DriveID:      driveID,
		OriginalPath: vpath,
		FileName:     path.Base(vpath),
		Size:         n,
		SHA256:       hex.EncodeToString(h.Sum(nil)),
		Reason:       reason,
		BlobName:     blobName,
		CreatedAt:    time.Now().UTC(),
	}

	maxPerFile, _ := vm.limits()
	vm.mu.Lock()
	vm.versions = append(vm.versions, ver)
	// Enforce max versions per (driveID, originalPath)
	var sameIdx []int
	for i, cur := range vm.versions {
		if cur.DriveID == driveID && cur.OriginalPath == vpath {
			sameIdx = append(sameIdx, i)
		}
	}
	if len(sameIdx) > maxPerFile {
		toDrop := map[int]bool{}
		dropCount := len(sameIdx) - maxPerFile
		for k := 0; k < dropCount; k++ {
			idx := sameIdx[k]
			toDrop[idx] = true
			if bp, berr := vm.blobPath(vm.versions[idx].DriveID, vm.versions[idx].BlobName); berr == nil {
				_ = os.Remove(bp)
			}
		}
		kept := make([]FileVersion, 0, len(vm.versions)-dropCount)
		for i, cur := range vm.versions {
			if !toDrop[i] {
				kept = append(kept, cur)
			}
		}
		vm.versions = kept
	}
	saveErr := vm.saveLocked()
	vm.mu.Unlock()
	if saveErr != nil {
		return nil, saveErr
	}
	return &ver, nil
}

func (vm *VersionManager) List(driveID, vpath string) []FileVersion {
	vm.mu.RLock()
	defer vm.mu.RUnlock()
	if vpath != "" {
		vpath = cleanVPath(vpath)
	}
	out := make([]FileVersion, 0, len(vm.versions))
	for _, v := range vm.versions {
		if driveID != "" && v.DriveID != driveID {
			continue
		}
		if vpath != "" && v.OriginalPath != vpath {
			continue
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

func (vm *VersionManager) Get(versionID string) (FileVersion, bool) {
	vm.mu.RLock()
	defer vm.mu.RUnlock()
	for _, v := range vm.versions {
		if v.ID == versionID {
			return v, true
		}
	}
	return FileVersion{}, false
}

// Restore restores a historical version back to its original drive and path.
// It snapshots the current target file first ("pre-restore") so the restore itself is reversible.
func (vm *VersionManager) Restore(ctx context.Context, getDriver func(string) (drivers.Driver, error), versionID string) (FileVersion, error) {
	ver, ok := vm.Get(versionID)
	if !ok {
		return FileVersion{}, os.ErrNotExist
	}
	drv, err := getDriver(ver.DriveID)
	if err != nil {
		return FileVersion{}, err
	}
	bp, err := vm.blobPath(ver.DriveID, ver.BlobName)
	if err != nil {
		return FileVersion{}, err
	}
	f, err := os.Open(bp)
	if err != nil {
		return FileVersion{}, fmt.Errorf("version blob missing: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return FileVersion{}, err
	}
	// Snapshot current file before overwriting it
	_, _ = vm.SnapshotFromDriver(ctx, drv, ver.DriveID, ver.OriginalPath, "恢复版本前自动快照")
	parent := path.Dir(ver.OriginalPath)
	if parent != "/" && parent != "." {
		_ = drv.Mkdir(ctx, parent)
	}
	if err := drv.Upload(ctx, ver.OriginalPath, f, info.Size()); err != nil {
		return FileVersion{}, err
	}
	return ver, nil
}

func (vm *VersionManager) Delete(versionID string) error {
	vm.mu.Lock()
	defer vm.mu.Unlock()
	idx := -1
	for i, v := range vm.versions {
		if v.ID == versionID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return os.ErrNotExist
	}
	target := vm.versions[idx]
	if bp, err := vm.blobPath(target.DriveID, target.BlobName); err == nil {
		_ = os.Remove(bp)
	}
	vm.versions = append(vm.versions[:idx], vm.versions[idx+1:]...)
	return vm.saveLocked()
}

func (vm *VersionManager) PruneExpired(retentionDays int) int {
	if retentionDays <= 0 {
		return 0
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -retentionDays)
	vm.mu.Lock()
	defer vm.mu.Unlock()
	kept := make([]FileVersion, 0, len(vm.versions))
	removed := 0
	for _, v := range vm.versions {
		if v.CreatedAt.Before(cutoff) {
			if bp, err := vm.blobPath(v.DriveID, v.BlobName); err == nil {
				_ = os.Remove(bp)
			}
			removed++
		} else {
			kept = append(kept, v)
		}
	}
	if removed > 0 {
		vm.versions = kept
		_ = vm.saveLocked()
	}
	return removed
}

func cleanVPath(p string) string {
	c, err := drivers.CleanRemotePath(p)
	if err != nil || c == "" {
		return "/"
	}
	return c
}
