package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"clouddeck/drivers"
)

type TagDef struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
}

type AppSettings struct {
	Theme              string `json:"theme"` // "light" or "dark"
	Language           string `json:"language"` // "zh-CN" or "en"
	DefaultDownloadDir string `json:"defaultDownloadDir"`
	MaxConcurrent      int    `json:"maxConcurrent"`
	SpeedLimitKBps     int    `json:"speedLimitKBps"` // 0 = unlimited
	AutoLockMinutes      int    `json:"autoLockMinutes"`
	Autostart            bool   `json:"autostart"`
	RecycleRetentionDays int    `json:"recycleRetentionDays"`
	MaxVersionsPerFile   int    `json:"maxVersionsPerFile"`
}

type StoreData struct {
	Settings  AppSettings         `json:"settings"`
	Stars     map[string]bool     `json:"stars"`     // key: driveID + ":" + path
	Tags      []TagDef            `json:"tags"`
	FileTags  map[string][]string `json:"fileTags"`  // key: driveID + ":" + path -> tag IDs
	SyncTasks        []SyncTask       `json:"syncTasks"`
	Transfers        []TransferRecord `json:"transfers"`
	PendingTransfers []TransferRecord `json:"pendingTransfers,omitempty"`
}

type Store struct {
	mu        sync.RWMutex
	dataDir   string
	masterKey []byte
	drives    []drivers.DriveConfig
	data      StoreData
}

func isWritableDir(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false
	}
	f, err := os.CreateTemp(dir, ".cd_probe_*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

func dataDirCandidates() []string {
	var cands []string
	if runtime.GOOS == "windows" {
		// Preserve existing Roaming store if it already exists and is writable
		if roaming := os.Getenv("APPDATA"); roaming != "" {
			rd := filepath.Join(roaming, "CloudDeck")
			if _, err := os.Stat(filepath.Join(rd, "state.json")); err == nil {
				cands = append(cands, rd)
			}
		}
		// Prefer LOCALAPPDATA (avoids Roaming ACL / Controlled Folder Access blocks)
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			cands = append(cands, filepath.Join(local, "CloudDeck", "Data"))
		}
		// Portable folder next to the executable
		if exe, err := os.Executable(); err == nil {
			cands = append(cands, filepath.Join(filepath.Dir(exe), "CloudDeck-data"))
		}
		if roaming := os.Getenv("APPDATA"); roaming != "" {
			cands = append(cands, filepath.Join(roaming, "CloudDeck"))
		}
		if home, err := os.UserHomeDir(); err == nil {
			cands = append(cands, filepath.Join(home, ".clouddeck"))
		}
		cands = append(cands, filepath.Join(os.TempDir(), "CloudDeck-data"))
		return cands
	}
	if home, err := os.UserHomeDir(); err == nil {
		cands = append(cands, filepath.Join(home, ".config", "clouddeck"))
	}
	if exe, err := os.Executable(); err == nil {
		cands = append(cands, filepath.Join(filepath.Dir(exe), "clouddeck-data"))
	}
	cands = append(cands, filepath.Join(os.TempDir(), "clouddeck"))
	return cands
}

func defaultDataDir() string {
	for _, c := range dataDirCandidates() {
		if isWritableDir(c) {
			return c
		}
	}
	return filepath.Join(os.TempDir(), "CloudDeck-data")
}

func defaultDownloadDir(dataDir string) string {
	if home, err := os.UserHomeDir(); err == nil {
		dl := filepath.Join(home, "Downloads", "CloudDeck")
		if err := os.MkdirAll(dl, 0o755); err == nil {
			return dl
		}
	}
	dl := filepath.Join(dataDir, "Downloads")
	_ = os.MkdirAll(dl, 0o755)
	return dl
}

func NewStore(dataDir string) (*Store, error) {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = defaultDataDir()
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	mk, err := loadOrCreateMasterKey(dataDir)
	if err != nil {
		return nil, err
	}
	s := &Store{
		dataDir:   dataDir,
		masterKey: mk,
		data: StoreData{
			Settings: AppSettings{
				Theme:              "light",
				Language:           "zh-CN",
				DefaultDownloadDir: defaultDownloadDir(dataDir),
				MaxConcurrent:      3,
				SpeedLimitKBps:     0,
				AutoLockMinutes:    15,
			},
			Stars:    map[string]bool{},
			FileTags: map[string][]string{},
			Tags: []TagDef{
				{ID: "work", Name: "工作文档", Color: "#2563EB"},
				{ID: "media", Name: "影音收藏", Color: "#7C3AED"},
				{ID: "important", Name: "重要备份", Color: "#DC2626"},
				{ID: "share", Name: "待整理", Color: "#059669"},
			},
			SyncTasks: []SyncTask{},
			Transfers: []TransferRecord{},
		},
	}
	// Never swallow corruption / decryption errors; abort before overwriting existing files
	if err := s.load(); err != nil {
		return nil, fmt.Errorf("加载配置或网盘凭据失败（为防止覆盖已有数据已中止，请先备份 %s）：%w", dataDir, err)
	}
	// Ensure at least one default local drive exists for fresh installs
	if len(s.drives) == 0 {
		defaultRoot := filepath.Join(dataDir, "MyCloudDrive")
		_ = os.MkdirAll(defaultRoot, 0o755)
		s.drives = []drivers.DriveConfig{
			{
				ID:       "local-default",
				Name:     "本地云匣空间",
				Type:     "local",
				RootPath: defaultRoot,
			},
		}
		if err := s.saveDrivesLocked(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *Store) DataDir() string { return s.dataDir }

func (s *Store) statePath() string  { return filepath.Join(s.dataDir, "state.json") }
func (s *Store) drivesPath() string { return filepath.Join(s.dataDir, "vault.enc") }

func (s *Store) load() error {
	if raw, err := os.ReadFile(s.statePath()); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("read state.json: %w", err)
		}
	} else {
		var loaded StoreData
		if err := json.Unmarshal(raw, &loaded); err != nil {
			return fmt.Errorf("parse state.json: %w", err)
		}
		if loaded.Stars == nil {
			loaded.Stars = map[string]bool{}
		}
		if loaded.FileTags == nil {
			loaded.FileTags = map[string][]string{}
		}
		if loaded.Settings.MaxConcurrent <= 0 {
			loaded.Settings.MaxConcurrent = 3
		}
		if loaded.Settings.Theme == "" {
			loaded.Settings.Theme = "light"
		}
		if loaded.Settings.Language == "" {
			loaded.Settings.Language = "zh-CN"
		}
		if loaded.Settings.DefaultDownloadDir == "" {
			loaded.Settings.DefaultDownloadDir = defaultDownloadDir(s.dataDir)
		}
		if loaded.Settings.AutoLockMinutes <= 0 {
			loaded.Settings.AutoLockMinutes = 15
		}
		s.data = loaded
	}

	if blob, err := os.ReadFile(s.drivesPath()); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("read vault.enc: %w", err)
		}
	} else {
		var ds []drivers.DriveConfig
		if err := openJSON(s.masterKey, blob, &ds); err != nil {
			return fmt.Errorf("decrypt vault.enc: %w", err)
		}
		s.drives = ds
	}
	return nil
}

func (s *Store) saveStateLocked() error {
	return atomicWriteJSON(s.statePath(), s.data, 0o600)
}

func (s *Store) saveDrivesLocked() error {
	blob, err := sealJSON(s.masterKey, s.drives)
	if err != nil {
		return err
	}
	return atomicWriteFile(s.drivesPath(), blob, 0o600)
}

// atomicWriteFile writes data to a unique temp file in the target directory,
// enforces permissions, fsyncs, closes, and atomically renames over target.
func atomicWriteFile(target string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return err
	}
	cleanup = false
	if runtime.GOOS != "windows" {
		if df, err := os.Open(dir); err == nil {
			_ = df.Sync()
			_ = df.Close()
		}
	}
	return nil
}

func atomicWriteJSON(path string, v any, perm os.FileMode) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(path, b, perm)
}

func (s *Store) ListDrives(masked bool) []drivers.DriveConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]drivers.DriveConfig, len(s.drives))
	for i, d := range s.drives {
		if masked {
			if d.Password != "" {
				d.Password = "********"
			}
			if d.SecretKey != "" {
				d.SecretKey = "********"
			}
			if d.AccessToken != "" {
				d.AccessToken = "********"
			}
			if d.RefreshToken != "" {
				d.RefreshToken = "********"
			}
		}
		out[i] = d
	}
	return out
}

func (s *Store) GetDrive(id string) (drivers.DriveConfig, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, d := range s.drives {
		if d.ID == id {
			return d, true
		}
	}
	return drivers.DriveConfig{}, false
}

func (s *Store) UpsertDrive(cfg drivers.DriveConfig) (drivers.DriveConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(cfg.Name) == "" {
		return cfg, errors.New("drive name is required")
	}
	if cfg.ID == "" {
		id, err := randomHexStrict(6)
		if err != nil {
			return cfg, err
		}
		cfg.ID = "drv-" + id
	}
	next := make([]drivers.DriveConfig, len(s.drives))
	copy(next, s.drives)
	replaced := false
	for i, existing := range next {
		if existing.ID == cfg.ID {
			if cfg.Password == "********" {
				cfg.Password = existing.Password
			}
			if cfg.SecretKey == "********" {
				cfg.SecretKey = existing.SecretKey
			}
			if cfg.AccessToken == "********" {
				cfg.AccessToken = existing.AccessToken
			}
			if cfg.RefreshToken == "********" {
				cfg.RefreshToken = existing.RefreshToken
			}
			next[i] = cfg
			replaced = true
			break
		}
	}
	if !replaced {
		next = append(next, cfg)
	}
	blob, err := sealJSON(s.masterKey, next)
	if err != nil {
		return cfg, err
	}
	if err := atomicWriteFile(s.drivesPath(), blob, 0o600); err != nil {
		return cfg, err
	}
	s.drives = next
	return cfg, nil
}

func (s *Store) DeleteDrive(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := make([]drivers.DriveConfig, 0, len(s.drives))
	for _, d := range s.drives {
		if d.ID != id {
			next = append(next, d)
		}
	}
	blob, err := sealJSON(s.masterKey, next)
	if err != nil {
		return err
	}
	if err := atomicWriteFile(s.drivesPath(), blob, 0o600); err != nil {
		return err
	}
	s.drives = next
	return nil
}

func (s *Store) GetSettings() AppSettings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	st := s.data.Settings
	if enabled, err := autostartEnabled(); err == nil {
		st.Autostart = enabled
	}
	return st
}

func (s *Store) SaveSettings(st AppSettings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st.MaxConcurrent < 1 {
		st.MaxConcurrent = 1
	}
	if st.MaxConcurrent > 5 {
		st.MaxConcurrent = 5
	}
	if st.SpeedLimitKBps < 0 {
		st.SpeedLimitKBps = 0
	}
	if st.AutoLockMinutes < 1 {
		st.AutoLockMinutes = 15
	}
	if st.RecycleRetentionDays < 1 {
		st.RecycleRetentionDays = 30
	}
	if st.MaxVersionsPerFile < 1 {
		st.MaxVersionsPerFile = 5
	}
	if st.Theme != "dark" {
		st.Theme = "light"
	}
	if st.Language != "en" {
		st.Language = "zh-CN"
	}
	if strings.TrimSpace(st.DefaultDownloadDir) == "" {
		st.DefaultDownloadDir = defaultDownloadDir(s.dataDir)
	}
	_ = os.MkdirAll(st.DefaultDownloadDir, 0o755)
	prev := s.data.Settings
	s.data.Settings = st
	if err := s.saveStateLocked(); err != nil {
		s.data.Settings = prev
		return err
	}
	_ = setAutostart(st.Autostart)
	return nil
}

func fileKey(driveID, vpath string) string {
	return driveID + ":" + vpath
}

func (s *Store) ToggleStar(driveID, vpath string, starred bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := fileKey(driveID, vpath)
	prev, hadPrev := s.data.Stars[k]
	if starred {
		s.data.Stars[k] = true
	} else {
		delete(s.data.Stars, k)
	}
	if err := s.saveStateLocked(); err != nil {
		if hadPrev {
			s.data.Stars[k] = prev
		} else {
			delete(s.data.Stars, k)
		}
		return err
	}
	return nil
}

func (s *Store) IsStarred(driveID, vpath string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.Stars[fileKey(driveID, vpath)]
}

func (s *Store) ListStarredPaths(driveID string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	prefix := driveID + ":"
	var out []string
	for k, v := range s.data.Stars {
		if v && strings.HasPrefix(k, prefix) {
			out = append(out, strings.TrimPrefix(k, prefix))
		}
	}
	return out
}

func (s *Store) ListTags() []TagDef {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]TagDef, len(s.data.Tags))
	copy(out, s.data.Tags)
	return out
}

func (s *Store) AddTag(name, color string) (TagDef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	name = strings.TrimSpace(name)
	if name == "" {
		return TagDef{}, errors.New("tag name required")
	}
	if color == "" {
		color = "#2563EB"
	}
	id, err := randomHexStrict(4)
	if err != nil {
		return TagDef{}, err
	}
	t := TagDef{ID: "tag-" + id, Name: name, Color: color}
	prev := s.data.Tags
	s.data.Tags = append(append([]TagDef(nil), prev...), t)
	if err := s.saveStateLocked(); err != nil {
		s.data.Tags = prev
		return TagDef{}, err
	}
	return t, nil
}

func (s *Store) DeleteTag(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prevTags := s.data.Tags
	prevFileTags := make(map[string][]string, len(s.data.FileTags))
	for k, v := range s.data.FileTags {
		cp := make([]string, len(v))
		copy(cp, v)
		prevFileTags[k] = cp
	}
	next := make([]TagDef, 0, len(s.data.Tags))
	for _, t := range s.data.Tags {
		if t.ID != id {
			next = append(next, t)
		}
	}
	s.data.Tags = next
	for k, ids := range s.data.FileTags {
		filtered := make([]string, 0, len(ids))
		for _, tid := range ids {
			if tid != id {
				filtered = append(filtered, tid)
			}
		}
		if len(filtered) == 0 {
			delete(s.data.FileTags, k)
		} else {
			s.data.FileTags[k] = filtered
		}
	}
	if err := s.saveStateLocked(); err != nil {
		s.data.Tags = prevTags
		s.data.FileTags = prevFileTags
		return err
	}
	return nil
}

func (s *Store) SetFileTags(driveID, vpath string, tagIDs []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := fileKey(driveID, vpath)
	prev, hadPrev := s.data.FileTags[k]
	copied := make([]string, len(tagIDs))
	copy(copied, tagIDs)
	if len(copied) == 0 {
		delete(s.data.FileTags, k)
	} else {
		s.data.FileTags[k] = copied
	}
	if err := s.saveStateLocked(); err != nil {
		if hadPrev {
			s.data.FileTags[k] = prev
		} else {
			delete(s.data.FileTags, k)
		}
		return err
	}
	return nil
}

func (s *Store) GetFileTags(driveID, vpath string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ids := s.data.FileTags[fileKey(driveID, vpath)]
	out := make([]string, len(ids))
	copy(out, ids)
	return out
}

func (s *Store) ListPathsByTag(driveID, tagID string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	prefix := driveID + ":"
	var out []string
	for k, ids := range s.data.FileTags {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		for _, tid := range ids {
			if tid == tagID {
				out = append(out, strings.TrimPrefix(k, prefix))
				break
			}
		}
	}
	return out
}

func (s *Store) ListSyncTasks() []SyncTask {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]SyncTask, len(s.data.SyncTasks))
	copy(out, s.data.SyncTasks)
	return out
}

func (s *Store) UpsertSyncTask(t SyncTask) (SyncTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.ID == "" {
		id, err := randomHexStrict(5)
		if err != nil {
			return t, err
		}
		t.ID = "sync-" + id
	}
	prev := s.data.SyncTasks
	next := make([]SyncTask, len(prev))
	copy(next, prev)
	replaced := false
	for i, cur := range next {
		if cur.ID == t.ID {
			next[i] = t
			replaced = true
			break
		}
	}
	if !replaced {
		next = append(next, t)
	}
	s.data.SyncTasks = next
	if err := s.saveStateLocked(); err != nil {
		s.data.SyncTasks = prev
		return t, err
	}
	return t, nil
}

// UpdateSyncTaskRun updates ONLY execution metadata for an existing sync task,
// preventing stale snapshots from clobbering concurrent edits or resurrecting deleted tasks.
func (s *Store) UpdateSyncTaskRun(id string, lastRunAt time.Time, status, summary string, logs []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := -1
	for i, cur := range s.data.SyncTasks {
		if cur.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil // Task was deleted while running; do not resurrect
	}
	prev := s.data.SyncTasks[idx]
	cpLogs := make([]string, len(logs))
	copy(cpLogs, logs)
	s.data.SyncTasks[idx].LastRunAt = lastRunAt
	s.data.SyncTasks[idx].LastStatus = status
	s.data.SyncTasks[idx].LastSummary = summary
	s.data.SyncTasks[idx].LastLogs = cpLogs
	if err := s.saveStateLocked(); err != nil {
		s.data.SyncTasks[idx] = prev
		return err
	}
	return nil
}

func (s *Store) DeleteSyncTask(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := s.data.SyncTasks
	next := make([]SyncTask, 0, len(prev))
	for _, t := range prev {
		if t.ID != id {
			next = append(next, t)
		}
	}
	s.data.SyncTasks = next
	if err := s.saveStateLocked(); err != nil {
		s.data.SyncTasks = prev
		return err
	}
	return nil
}

func (s *Store) AddTransferHistory(rec TransferRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := s.data.Transfers
	next := append([]TransferRecord{rec}, prev...)
	if len(next) > 100 {
		next = next[:100]
	}
	s.data.Transfers = next
	if err := s.saveStateLocked(); err != nil {
		s.data.Transfers = prev
	}
}

func (s *Store) ListTransferHistory() []TransferRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]TransferRecord, len(s.data.Transfers))
	copy(out, s.data.Transfers)
	return out
}

func (s *Store) ClearTransferHistory() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := s.data.Transfers
	s.data.Transfers = []TransferRecord{}
	if err := s.saveStateLocked(); err != nil {
		s.data.Transfers = prev
		return err
	}
	return nil
}

func (s *Store) SavePendingTransfers(recs []TransferRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make([]TransferRecord, len(recs))
	copy(cp, recs)
	if len(cp) > 100 {
		cp = cp[:100]
	}
	prev := s.data.PendingTransfers
	s.data.PendingTransfers = cp
	if err := s.saveStateLocked(); err != nil {
		s.data.PendingTransfers = prev
	}
}

func (s *Store) ListPendingTransfers() []TransferRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]TransferRecord, len(s.data.PendingTransfers))
	copy(out, s.data.PendingTransfers)
	return out
}
