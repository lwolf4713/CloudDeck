package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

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
	AutoLockMinutes    int    `json:"autoLockMinutes"`
	Autostart          bool   `json:"autostart"`
}

type StoreData struct {
	Settings  AppSettings         `json:"settings"`
	Stars     map[string]bool     `json:"stars"`     // key: driveID + ":" + path
	Tags      []TagDef            `json:"tags"`
	FileTags  map[string][]string `json:"fileTags"`  // key: driveID + ":" + path -> tag IDs
	SyncTasks []SyncTask          `json:"syncTasks"`
	Transfers []TransferRecord    `json:"transfers"`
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
			if _, err := os.Stat(filepath.Join(rd, "store.json")); err == nil {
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
	_ = s.load()
	// Ensure at least one default local drive exists for immediate zero-config experience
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
		_ = s.saveDrivesLocked()
	}
	return s, nil
}

func (s *Store) DataDir() string { return s.dataDir }

func (s *Store) statePath() string  { return filepath.Join(s.dataDir, "state.json") }
func (s *Store) drivesPath() string { return filepath.Join(s.dataDir, "vault.enc") }

func (s *Store) load() error {
	if raw, err := os.ReadFile(s.statePath()); err == nil {
		var loaded StoreData
		if json.Unmarshal(raw, &loaded) == nil {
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
	}
	if blob, err := os.ReadFile(s.drivesPath()); err == nil {
		var ds []drivers.DriveConfig
		if openJSON(s.masterKey, blob, &ds) == nil {
			s.drives = ds
		}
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
	tmp := s.drivesPath() + ".tmp"
	if err := os.WriteFile(tmp, blob, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.drivesPath())
}

func atomicWriteJSON(path string, v any, perm os.FileMode) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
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
		cfg.ID = "drv-" + randomHex(6)
	}
	for i, existing := range s.drives {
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
			s.drives[i] = cfg
			return cfg, s.saveDrivesLocked()
		}
	}
	s.drives = append(s.drives, cfg)
	return cfg, s.saveDrivesLocked()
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
	s.drives = next
	return s.saveDrivesLocked()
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
	_ = setAutostart(st.Autostart)
	s.data.Settings = st
	return s.saveStateLocked()
}

func fileKey(driveID, vpath string) string {
	return driveID + ":" + vpath
}

func (s *Store) ToggleStar(driveID, vpath string, starred bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := fileKey(driveID, vpath)
	if starred {
		s.data.Stars[k] = true
	} else {
		delete(s.data.Stars, k)
	}
	return s.saveStateLocked()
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
	t := TagDef{ID: "tag-" + randomHex(4), Name: name, Color: color}
	s.data.Tags = append(s.data.Tags, t)
	return t, s.saveStateLocked()
}

func (s *Store) DeleteTag(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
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
	return s.saveStateLocked()
}

func (s *Store) SetFileTags(driveID, vpath string, tagIDs []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := fileKey(driveID, vpath)
	if len(tagIDs) == 0 {
		delete(s.data.FileTags, k)
	} else {
		s.data.FileTags[k] = tagIDs
	}
	return s.saveStateLocked()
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
		t.ID = "sync-" + randomHex(5)
	}
	for i, cur := range s.data.SyncTasks {
		if cur.ID == t.ID {
			s.data.SyncTasks[i] = t
			return t, s.saveStateLocked()
		}
	}
	s.data.SyncTasks = append(s.data.SyncTasks, t)
	return t, s.saveStateLocked()
}

func (s *Store) DeleteSyncTask(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := make([]SyncTask, 0, len(s.data.SyncTasks))
	for _, t := range s.data.SyncTasks {
		if t.ID != id {
			next = append(next, t)
		}
	}
	s.data.SyncTasks = next
	return s.saveStateLocked()
}

func (s *Store) AddTransferHistory(rec TransferRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data.Transfers = append([]TransferRecord{rec}, s.data.Transfers...)
	if len(s.data.Transfers) > 100 {
		s.data.Transfers = s.data.Transfers[:100]
	}
	_ = s.saveStateLocked()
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
	s.data.Transfers = []TransferRecord{}
	return s.saveStateLocked()
}
