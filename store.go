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
	AutoIndex          bool   `json:"autoIndex"`
	VideoPlayer        string `json:"videoPlayer"`
	VideoExecutable    string `json:"videoExecutable"`
	AudioPlayer        string `json:"audioPlayer"`
	AudioExecutable    string `json:"audioExecutable"`
	ImageViewer        string `json:"imageViewer"`
	ImageExecutable    string `json:"imageExecutable"`
	FFmpegEnabled      bool   `json:"ffmpegEnabled"`
	FFmpegPath         string `json:"ffmpegPath"`
	AutoUpdate         bool   `json:"autoUpdate"`
	UpdateSource       string `json:"updateSource"`
	UpdateMirror       string `json:"updateMirror"`
	Theme              string `json:"theme"`    // "light" or "dark"
	Language           string `json:"language"` // "zh-CN" or "en"
	DefaultDownloadDir string `json:"defaultDownloadDir"`
	MaxConcurrent      int    `json:"maxConcurrent"`
	SpeedLimitKBps     int    `json:"speedLimitKBps"` // 0 = unlimited
	AutoLockMinutes    int    `json:"autoLockMinutes"`
	Autostart          bool   `json:"autostart"`
	// Data-safety retention (restored from v1.8). Zero means "keep previous / default".
	RecycleRetentionDays int `json:"recycleRetentionDays"`
	MaxVersionsPerFile   int `json:"maxVersionsPerFile"`
}

type StoreData struct {
	Settings         AppSettings               `json:"settings"`
	Stars            map[string]bool           `json:"stars"` // key: driveID + ":" + path
	Tags             []TagDef                  `json:"tags"`
	FileTags         map[string][]string       `json:"fileTags"` // key: driveID + ":" + path -> tag IDs
	SyncTasks        []SyncTask                `json:"syncTasks"`
	Transfers        []TransferRecord          `json:"transfers"`
	PendingDownloads map[string]TransferRecord `json:"pendingDownloads,omitempty"`
	PendingCrosses   map[string]TransferRecord `json:"pendingCrosses,omitempty"`
	PendingUploads   map[string]TransferRecord `json:"pendingUploads,omitempty"`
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
	if st.VideoPlayer == "" {
		st.VideoPlayer = "internal"
	}
	if st.AudioPlayer == "" {
		st.AudioPlayer = "internal"
	}
	if st.ImageViewer == "" {
		st.ImageViewer = "internal"
	}
	if st.UpdateSource == "" {
		st.UpdateSource = "github"
	}
	if enabled, err := autostartEnabled(); err == nil {
		st.Autostart = enabled
	}
	if st.RecycleRetentionDays < 1 {
		st.RecycleRetentionDays = 30
	}
	if st.MaxVersionsPerFile < 1 {
		st.MaxVersionsPerFile = 5
	}
	return st
}

type settingValidationError string

func (e settingValidationError) Error() string { return string(e) }

func (s *Store) SaveSettings(st AppSettings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !oneOf(st.VideoPlayer, "internal", "vlc", "potplayer", "mpv", "custom") {
		st.VideoPlayer = "internal"
	}
	if !oneOf(st.AudioPlayer, "internal", "vlc", "mpv", "custom") {
		st.AudioPlayer = "internal"
	}
	if !oneOf(st.ImageViewer, "internal", "qview", "custom") {
		st.ImageViewer = "internal"
	}
	if st.UpdateSource != "mirror" {
		st.UpdateSource = "github"
	} else if !safeUpdateURL(st.UpdateMirror) {
		return settingValidationError("Mirror must be a public HTTPS release API URL")
	}
	for _, v := range []string{st.VideoExecutable, st.AudioExecutable, st.ImageExecutable, st.FFmpegPath} {
		if v != "" && !filepath.IsAbs(v) {
			return settingValidationError("Executable paths must be absolute")
		}
	}
	if st.VideoPlayer == "custom" && st.VideoExecutable == "" || st.AudioPlayer == "custom" && st.AudioExecutable == "" || st.ImageViewer == "custom" && st.ImageExecutable == "" {
		return settingValidationError("Custom player requires an executable path")
	}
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
	prev := s.data.Settings
	// The settings form posts a partial object; omitted retention fields keep their stored values.
	if st.RecycleRetentionDays <= 0 {
		st.RecycleRetentionDays = prev.RecycleRetentionDays
	}
	if st.RecycleRetentionDays < 1 {
		st.RecycleRetentionDays = 30
	}
	if st.RecycleRetentionDays > 3650 {
		st.RecycleRetentionDays = 3650
	}
	if st.MaxVersionsPerFile <= 0 {
		st.MaxVersionsPerFile = prev.MaxVersionsPerFile
	}
	if st.MaxVersionsPerFile < 1 {
		st.MaxVersionsPerFile = 5
	}
	if st.MaxVersionsPerFile > 50 {
		st.MaxVersionsPerFile = 50
	}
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

func (s *Store) AddTransferHistory(rec TransferRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := s.data.Transfers
	next := append([]TransferRecord{rec}, prev...)
	if len(next) > 100 {
		next = next[:100]
	}
	s.data.Transfers = next
	pending, hadPending := s.data.PendingDownloads[rec.ID]
	delete(s.data.PendingDownloads, rec.ID)
	pendingUpload, hadUpload := s.data.PendingUploads[rec.ID]
	delete(s.data.PendingUploads, rec.ID)
	cross, hadCross := s.data.PendingCrosses[rec.ID]
	delete(s.data.PendingCrosses, rec.ID)
	if err := s.saveStateLocked(); err != nil {
		s.data.Transfers = prev
		if hadPending {
			s.data.PendingDownloads[rec.ID] = pending
		}
		if hadUpload {
			s.data.PendingUploads[rec.ID] = pendingUpload
		}
		if hadCross {
			s.data.PendingCrosses[rec.ID] = cross
		}
		return err
	}
	return nil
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

// Download checkpoints contain paths and file identity, never drive credentials.
func (s *Store) SavePendingDownload(rec TransferRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data.PendingDownloads == nil {
		s.data.PendingDownloads = map[string]TransferRecord{}
	}
	old, ok := s.data.PendingDownloads[rec.ID]
	count := len(rec.Tree)
	for id, r := range s.data.PendingDownloads {
		if id != rec.ID {
			count += len(r.Tree)
		}
	}
	if count > 20000 {
		return errors.New("Pending folder entry limit reached")
	}
	if !ok && len(s.data.PendingDownloads) >= 1000 {
		return errors.New("下载恢复记录已满，请清理异常任务")
	}
	s.data.PendingDownloads[rec.ID] = rec
	if err := s.saveStateLocked(); err != nil {
		if ok {
			s.data.PendingDownloads[rec.ID] = old
		} else {
			delete(s.data.PendingDownloads, rec.ID)
		}
		return err
	}
	return nil
}
func (s *Store) PendingDownloads() []TransferRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]TransferRecord, 0, len(s.data.PendingDownloads))
	for _, rec := range s.data.PendingDownloads {
		out = append(out, rec)
	}
	return out
}
func (s *Store) RemovePendingDownload(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.data.PendingDownloads[id]
	if !ok {
		return nil
	}
	delete(s.data.PendingDownloads, id)
	if err := s.saveStateLocked(); err != nil {
		s.data.PendingDownloads[id] = rec
		return err
	}
	return nil
}

func (s *Store) SavePendingUpload(rec TransferRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data.PendingUploads == nil {
		s.data.PendingUploads = map[string]TransferRecord{}
	}
	old, ok := s.data.PendingUploads[rec.ID]
	if !ok && len(s.data.PendingUploads) >= 1000 {
		return errors.New("上传恢复记录已满，请清理异常任务")
	}
	s.data.PendingUploads[rec.ID] = rec
	if e := s.saveStateLocked(); e != nil {
		if ok {
			s.data.PendingUploads[rec.ID] = old
		} else {
			delete(s.data.PendingUploads, rec.ID)
		}
		return e
	}
	return nil
}
func (s *Store) PendingUploads() []TransferRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]TransferRecord, 0, len(s.data.PendingUploads))
	for _, r := range s.data.PendingUploads {
		out = append(out, r)
	}
	return out
}
func (s *Store) RemovePendingUpload(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.data.PendingUploads[id]
	if !ok {
		return nil
	}
	delete(s.data.PendingUploads, id)
	if e := s.saveStateLocked(); e != nil {
		s.data.PendingUploads[id] = r
		return e
	}
	return nil
}

func (s *Store) SavePendingCrossBatch(records []TransferRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data.PendingCrosses == nil {
		s.data.PendingCrosses = map[string]TransferRecord{}
	}
	count := 0
	for _, r := range s.data.PendingCrosses {
		count += len(r.Tree)
	}
	for _, r := range records {
		count += len(r.Tree)
	}
	if len(s.data.PendingCrosses)+len(records) > 1000 || count > 20000 {
		return errors.New("Pending cross-drive task limit reached")
	}
	for _, r := range records {
		s.data.PendingCrosses[r.ID] = r
	}
	if e := s.saveStateLocked(); e != nil {
		for _, r := range records {
			delete(s.data.PendingCrosses, r.ID)
		}
		return e
	}
	return nil
}
func (s *Store) PendingCross() []TransferRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []TransferRecord{}
	for _, r := range s.data.PendingCrosses {
		out = append(out, r)
	}
	return out
}
func (s *Store) RemovePendingCross(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.data.PendingCrosses[id]
	if !ok {
		return nil
	}
	delete(s.data.PendingCrosses, id)
	if e := s.saveStateLocked(); e != nil {
		s.data.PendingCrosses[id] = r
		return e
	}
	return nil
}
