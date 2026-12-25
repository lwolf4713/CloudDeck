package main

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"clouddeck/drivers"
)

//go:embed web/*
var webFS embed.FS

const AppVersion = "1.9"

type EnrichedFileEntry struct {
	drivers.FileEntry
	Starred bool       `json:"starred"`
	Tags    []string   `json:"tags"`
	Media   *MediaMeta `json:"media,omitempty"`
}

type Server struct {
	plugins       *PluginRegistry
	store         *Store
	vault         *VaultManager
	transfers     *TransferManager
	syncEng       *SyncEngine
	automation    *AutoEngine
	index         *DataIndex
	platform      *Platform
	versions      *VersionManager
	alerts        *AlertCenter
	authToken     string
	baseURL       string
	mu            sync.RWMutex
	drvCache      map[string]drivers.Driver
	streamTokens  map[string]time.Time
	revealFolder  func(string) error
	desktopMode   bool
	mediaGrants   map[string]mediaGrant
	transcodeSlot chan struct{}
}

func NewServer(store *Store, authToken string) *Server {
	st := store.GetSettings()
	s := &Server{
		store:        store,
		vault:        NewVaultManager(store.DataDir(), st.AutoLockMinutes),
		authToken:    authToken,
		drvCache:     map[string]drivers.Driver{},
		streamTokens: map[string]time.Time{},
		mediaGrants:  map[string]mediaGrant{}, transcodeSlot: make(chan struct{}, 1),
	}
	s.transfers = NewTransferManager(store, s.getDriver)
	s.syncEng = NewSyncEngine(store, s.getDriver)
	s.automation = NewAutoEngine(store, s.getDriver)
	s.index = NewDataIndex(store, s.getDriver)
	s.platform = newPlatform(s)
	s.plugins = newPluginRegistry(store.DataDir())
	s.versions = NewVersionManager(store.DataDir(), store)
	s.alerts = NewAlertCenter(store.DataDir())
	s.syncEng.AttachSafety(s.versions, s.alerts)
	s.transfers.SetFailureHook(func(rec TransferRecord) {
		s.alerts.Emit("warning", "transfer", "传输任务失败: "+rec.FileName, rec.Error, rec.DriveID)
	})
	return s
}

func (s *Server) SetBaseURL(raw string) {
	s.mu.Lock()
	s.baseURL = strings.TrimRight(strings.TrimSpace(raw), "/")
	s.mu.Unlock()
}

func (s *Server) effectiveBaseURL(r *http.Request) string {
	s.mu.RLock()
	b := s.baseURL
	s.mu.RUnlock()
	if b != "" {
		return b
	}
	if isAllowedLocalHost(r.Host) {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		return scheme + "://" + r.Host
	}
	return "http://127.0.0.1"
}

// issueStreamToken mints a 24h read-only token scoped strictly to media stream endpoints
// so exported M3U playlists never leak the master authToken.
func (s *Server) issueStreamToken() string {
	tok, err := randomHexStrict(24)
	if err != nil {
		return ""
	}
	now := time.Now()
	s.mu.Lock()
	for k, exp := range s.streamTokens {
		if now.After(exp) {
			delete(s.streamTokens, k)
		}
	}
	s.streamTokens[tok] = now.Add(24 * time.Hour)
	s.mu.Unlock()
	return tok
}

func (s *Server) isValidStreamToken(tok string) bool {
	if tok == "" {
		return false
	}
	now := time.Now()
	s.mu.RLock()
	defer s.mu.RUnlock()
	for k, exp := range s.streamTokens {
		if now.Before(exp) && subtle.ConstantTimeCompare([]byte(tok), []byte(k)) == 1 {
			return true
		}
	}
	return false
}

func (s *Server) resolveDefaultDriveID(driveID string) (string, error) {
	if driveID != "" {
		return driveID, nil
	}
	drives := s.store.ListDrives(true)
	if len(drives) == 0 {
		return "", errors.New("没有可用的网盘驱动")
	}
	return drives[0].ID, nil
}

func (s *Server) Close() {
	if s.index != nil {
		s.index.Close()
	}
	if s.automation != nil {
		s.automation.Close()
	}
	if s.transfers != nil {
		s.transfers.Close()
	}
	if s.syncEng != nil {
		s.syncEng.Stop()
	}
}

func (s *Server) getDriver(driveID string) (drivers.Driver, error) {
	if driveID == "" {
		ds := s.store.ListDrives(false)
		if len(ds) == 0 {
			return nil, errors.New("no drives configured")
		}
		driveID = ds[0].ID
	}
	s.mu.RLock()
	if drv, ok := s.drvCache[driveID]; ok {
		s.mu.RUnlock()
		return drv, nil
	}
	s.mu.RUnlock()

	cfg, ok := s.store.GetDrive(driveID)
	if !ok {
		return nil, drivers.ErrNotFound
	}
	drv, err := drivers.NewDriver(cfg)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.drvCache[driveID] = drv
	s.mu.Unlock()
	return drv, nil
}

func (s *Server) invalidateDriver(driveID string) {
	s.mu.Lock()
	delete(s.drvCache, driveID)
	s.mu.Unlock()
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(webFS, "web")
	fileServer := http.FileServer(http.FS(sub))

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		setSecurityHeaders(w)
		if !isAllowedLocalHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			name := "index.html"
			if s.store.GetSettings().Language == "en" {
				name = "en-index.html"
			}
			raw, err := fs.ReadFile(sub, name)
			if err != nil {
				http.Error(w, "missing index.html", http.StatusInternalServerError)
				return
			}
			html := strings.Replace(string(raw), "__CLOUDDECK_TOKEN__", s.authToken, 1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = io.WriteString(w, html)
			return
		}
		fileServer.ServeHTTP(w, r)
	})

	api := func(pattern string, h http.HandlerFunc) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			setSecurityHeaders(w)
			if !s.checkOriginAndHost(r) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden host or origin"})
				return
			}
			if !s.checkAuth(r) {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
			s.auditMutation(w, r, h)
		})
	}

	api("/api/platform/admin", requireMethod(http.MethodGet, s.platform.admin))
	api("/api/platform/users", requireMethod(http.MethodPost, s.platform.users))
	api("/api/player/open", requireMethod(http.MethodPost, s.handlePlayerOpen))
	api("/api/media/link", requireMethod(http.MethodPost, s.handleMediaLink))
	api("/api/media/status", requireMethod(http.MethodGet, s.handleMediaStatus))
	api("/api/media/transcode", requireMethod(http.MethodGet, s.handleMediaTranscode))
	api("/api/extensions", requireMethods([]string{http.MethodGet, http.MethodPost}, s.plugins.handle))
	api("/api/update/check", requireMethod(http.MethodGet, s.handleUpdateCheck))
	api("/api/platform/plugins", requireMethod(http.MethodPost, s.platform.plugins))
	api("/api/data/index", requireMethod(http.MethodGet, s.handleIndexStatus))
	api("/api/data/index/build", requireMethod(http.MethodPost, s.handleIndexBuild))
	api("/api/data/index/cancel", requireMethod(http.MethodPost, s.handleIndexCancel))
	api("/api/data/search", requireMethod(http.MethodGet, s.handleIndexSearch))
	api("/api/data/folders", s.handleIndexFolders)
	api("/api/data/versions", requireMethod(http.MethodGet, s.handleVersions))
	api("/api/versions", requireMethod(http.MethodGet, s.handleVersionList))
	api("/api/versions/restore", requireMethod(http.MethodPost, s.handleVersionRestore))
	api("/api/versions/", requireMethod(http.MethodDelete, s.handleVersionDelete))
	api("/api/recycle/policy", s.handleRecyclePolicy)
	api("/api/alerts", requireMethod(http.MethodGet, s.handleAlerts))
	api("/api/alerts/resolve", requireMethod(http.MethodPost, s.handleAlertResolve))
	api("/api/audit/logs", requireMethod(http.MethodGet, s.handleAuditLogs))
	api("/api/automation", requireMethod(http.MethodGet, s.handleAutoState))
	api("/api/automation/rules", s.handleAutoRules)
	api("/api/automation/preview", requireMethod(http.MethodPost, s.handleAutoPreview))
	api("/api/automation/run", requireMethod(http.MethodPost, s.handleAutoRun))
	api("/api/automation/cancel", requireMethod(http.MethodPost, s.handleAutoCancel))
	api("/api/automation/cleanup", requireMethod(http.MethodPost, s.handleAutoCleanup))
	api("/api/automation/verify", requireMethod(http.MethodPost, s.handleAutoVerify))
	api("/api/automation/restore", requireMethod(http.MethodPost, s.handleAutoRestore))
	api("/api/automation/remove-snapshot", requireMethod(http.MethodPost, s.handleAutoRemoveSnapshot))
	api("/api/bootstrap", requireMethod(http.MethodGet, s.handleBootstrap))
	api("/api/dashboard", requireMethod(http.MethodGet, s.handleDashboard))
	api("/api/search/global", requireMethod(http.MethodGet, s.handleGlobalSearch))
	api("/api/system/monitor", requireMethod(http.MethodGet, s.handleSystemMonitor))
	api("/api/drives", s.handleDrives)
	api("/api/drives/test", requireMethod(http.MethodPost, s.handleDriveTest))
	api("/api/drives/", s.handleDriveItem)
	api("/api/open115/device-code", requireMethod(http.MethodPost, s.handleOpen115DeviceCode))
	api("/api/open115/exchange-token", requireMethod(http.MethodPost, s.handleOpen115ExchangeToken))

	api("/api/files", requireMethod(http.MethodGet, s.handleFiles))
	api("/api/photos", requireMethod(http.MethodGet, s.handlePhotos))
	api("/api/files/mkdir", requireMethod(http.MethodPost, s.handleMkdir))
	api("/api/files/rename", requireMethod(http.MethodPost, s.handleRename))
	api("/api/files/move", requireMethod(http.MethodPost, s.handleMove))
	api("/api/files/copy", requireMethod(http.MethodPost, s.handleCopy))
	api("/api/files/delete", requireMethod(http.MethodPost, s.handleDelete))
	api("/api/files/batch-rename", requireMethod(http.MethodPost, s.handleBatchRename))
	api("/api/files/upload", requireMethod(http.MethodPost, s.handleUpload))
	api("/api/files/hash", requireMethod(http.MethodGet, s.handleHash))
	api("/api/files/star", requireMethod(http.MethodPost, s.handleStar))
	api("/api/files/tags", requireMethod(http.MethodPost, s.handleFileTags))

	api("/api/tags", s.handleTags)
	api("/api/tags/", requireMethod(http.MethodDelete, s.handleTagDelete))

	api("/api/stream", requireMethods([]string{http.MethodGet, http.MethodHead}, s.handleStream))
	api("/api/thumb", requireMethods([]string{http.MethodGet, http.MethodHead}, s.handleThumb))

	api("/api/trash", requireMethod(http.MethodGet, s.handleTrashList))
	api("/api/trash/restore", requireMethod(http.MethodPost, s.handleTrashRestore))
	api("/api/trash/delete", requireMethod(http.MethodPost, s.handleTrashDelete))
	api("/api/trash/empty", requireMethod(http.MethodPost, s.handleTrashEmpty))

	api("/api/transfers", requireMethod(http.MethodGet, s.handleTransfers))
	api("/api/transfers/cross", requireMethod(http.MethodPost, s.handleCrossDrive))
	api("/api/transfers/download", requireMethod(http.MethodPost, s.handleTransferDownload))
	api("/api/transfers/history", requireMethod(http.MethodDelete, s.handleTransferHistory))
	api("/api/transfers/", requireMethod(http.MethodPost, s.handleTransferAction))

	api("/api/sync/tasks", s.handleSyncTasks)
	api("/api/sync/tasks/", requireMethod(http.MethodDelete, s.handleSyncTaskDelete))
	api("/api/sync/dry-run", requireMethod(http.MethodPost, s.handleSyncDryRun))
	api("/api/sync/run", requireMethod(http.MethodPost, s.handleSyncRun))

	api("/api/vault/status", requireMethod(http.MethodGet, s.handleVaultStatus))
	api("/api/vault/init", requireMethod(http.MethodPost, s.handleVaultInit))
	api("/api/vault/unlock", requireMethod(http.MethodPost, s.handleVaultUnlock))
	api("/api/vault/lock", requireMethod(http.MethodPost, s.handleVaultLock))
	api("/api/vault/files", requireMethod(http.MethodGet, s.handleVaultFiles))
	api("/api/vault/upload", requireMethod(http.MethodPost, s.handleVaultUpload))
	api("/api/vault/file/", requireMethods([]string{http.MethodGet, http.MethodHead, http.MethodDelete}, s.handleVaultFile))

	api("/api/tree", requireMethod(http.MethodGet, s.handleTree))
	api("/api/tools/duplicates", requireMethod(http.MethodGet, s.handleDuplicates))
	api("/api/tools/storage", requireMethod(http.MethodGet, s.handleStorageAnalyze))
	api("/api/tools/clean-empty", requireMethod(http.MethodPost, s.handleCleanEmpty))
	api("/api/tools/flatten", requireMethod(http.MethodPost, s.handleFlatten))
	api("/api/subtitles", requireMethod(http.MethodGet, s.handleSubtitlesList))
	api("/api/subtitle/vtt", requireMethods([]string{http.MethodGet, http.MethodHead}, s.handleSubtitleVTT))
	api("/api/transfers/remote-url", requireMethod(http.MethodPost, s.handleRemoteURL))
	api("/api/export", requireMethod(http.MethodPost, s.handleExport))
	api("/api/settings", s.handleSettings)

	return mux
}

func requireMethod(method string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method {
			w.Header().Set("Allow", method)
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		h(w, r)
	}
}

func requireMethods(methods []string, h http.HandlerFunc) http.HandlerFunc {
	allow := strings.Join(methods, ", ")
	return func(w http.ResponseWriter, r *http.Request) {
		for _, m := range methods {
			if r.Method == m {
				h(w, r)
				return
			}
		}
		w.Header().Set("Allow", allow)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func isAllowedLocalHost(hostHeader string) bool {
	if hostHeader == "" {
		return false
	}
	host := hostHeader
	if h, _, err := net.SplitHostPort(hostHeader); err == nil {
		host = h
	}
	host = strings.Trim(strings.ToLower(host), "[]")
	switch host {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}

func (s *Server) checkOriginAndHost(r *http.Request) bool {
	if !isAllowedLocalHost(r.Host) {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
		if sfs := r.Header.Get("Sec-Fetch-Site"); sfs != "" && sfs != "same-origin" && sfs != "none" {
			return false
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || !isAllowedLocalHost(u.Host) {
				return false
			}
		}
	}
	return true
}

func isQueryTokenAllowed(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	switch r.URL.Path {
	case "/api/stream", "/api/thumb", "/api/subtitle/vtt", "/api/media/transcode":
		return true
	default:
		return false
	}
}

func setSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy",
		"default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; "+
			"img-src 'self' data: blob:; media-src 'self' blob:; connect-src 'self'; "+
			"frame-ancestors 'self'; base-uri 'self'")
}

func applyUserFileSafetyHeaders(w http.ResponseWriter, mime string, forceDownload bool, filename string) {
	lower := strings.ToLower(strings.TrimSpace(strings.Split(mime, ";")[0]))
	dangerous := lower == "text/html" ||
		lower == "application/xhtml+xml" ||
		lower == "image/svg+xml" ||
		strings.Contains(lower, "xml")
	if forceDownload || dangerous {
		w.Header().Set("Content-Security-Policy", "sandbox")
		if filename != "" {
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
		} else {
			w.Header().Set("Content-Disposition", "attachment")
		}
	}
}

func (s *Server) checkAuth(r *http.Request) bool {
	if s.authToken == "" {
		// Fail-Closed: never allow unauthenticated access when authToken is empty
		return false
	}
	hdr := r.Header.Get("Authorization")
	if strings.HasPrefix(hdr, "Bearer ") {
		tok := strings.TrimPrefix(hdr, "Bearer ")
		if subtle.ConstantTimeCompare([]byte(tok), []byte(s.authToken)) == 1 {
			return true
		}
	}
	if isQueryTokenAllowed(r) {
		if q := r.URL.Query().Get("token"); q != "" {
			if subtle.ConstantTimeCompare([]byte(q), []byte(s.authToken)) == 1 {
				return true
			}
			if r.URL.Path != "/api/media/transcode" && (s.isValidStreamToken(q) || s.validMediaLink(r, q)) {
				return true
			}
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func decodeJSON(r *http.Request, out any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(out)
}

func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	drives := s.store.ListDrives(true)
	quotas := map[string]drivers.QuotaInfo{} // Never wait for remote providers before opening the UI.
	writeJSON(w, http.StatusOK, map[string]any{
		"version":  AppVersion,
		"desktop":  s.desktopMode,
		"drives":   drives,
		"quotas":   quotas,
		"settings": s.store.GetSettings(),
		"tags":     s.store.ListTags(),
		"vault":    s.vault.Status(),
	})
}

type dashboardDrive struct {
	ID        string             `json:"id"`
	Name      string             `json:"name"`
	Type      string             `json:"type"`
	Status    string             `json:"status"`
	Quota     *drivers.QuotaInfo `json:"quota,omitempty"`
	Error     string             `json:"error,omitempty"`
	CheckedAt time.Time          `json:"checkedAt"`
}

// handleDashboard checks configured drives concurrently with bounded workers and
// per-drive deadlines. It deliberately returns partial results when one provider
// is unavailable so a slow/offline drive cannot hide the health of the others.
func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	drives := s.store.ListDrives(true)
	results := make([]dashboardDrive, len(drives))
	jobs := make(chan int)
	workers := len(drives)
	if workers > 4 {
		workers = 4
	}
	var wg sync.WaitGroup
	for n := 0; n < workers; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				d := drives[idx]
				item := dashboardDrive{ID: d.ID, Name: d.Name, Type: d.Type, Status: "offline", CheckedAt: time.Now().UTC()}
				drv, err := s.getDriver(d.ID)
				if err == nil {
					ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
					// Open115 Test() itself calls Quota(); reuse that result to avoid
					// making two authenticated provider requests per dashboard refresh.
					if drv.Type() == "open115" {
						if q, qerr := drv.Quota(ctx); qerr == nil {
							item.Quota = &q
						} else {
							err = qerr
						}
					} else {
						err = drv.Test(ctx)
						if err == nil {
							if q, qerr := drv.Quota(ctx); qerr == nil {
								item.Quota = &q
							} else if !errors.Is(qerr, drivers.ErrUnsupported) {
								item.Error = "连接正常；容量信息暂不可用：" + redactError(qerr)
							}
						}
					}
					cancel()
				}
				if err == nil {
					item.Status = "online"
				} else {
					item.Error = redactError(err)
				}
				results[idx] = item
			}
		}()
	}
sendJobs:
	for i := range drives {
		select {
		case jobs <- i:
		case <-r.Context().Done():
			break sendJobs
		}
	}
	close(jobs)
	wg.Wait()
	active, history := s.transfers.List()
	var activeCount, runningCount, failedCount int
	var uploadBps, downloadBps int64
	for _, t := range active {
		switch t.Status {
		case "queued", "running", "paused":
			activeCount++
			if t.Status == "running" {
				runningCount++
				if t.Direction == "upload" || t.Direction == "cross" {
					uploadBps += t.SpeedBps
				}
				if t.Direction == "download" || t.Direction == "cross" {
					downloadBps += t.SpeedBps
				}
			}
		case "failed", "canceled":
			failedCount++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"drives": results,
		"summary": map[string]any{
			"driveCount": len(results), "onlineCount": countDashboardStatus(results, "online"),
			"offlineCount": countDashboardStatus(results, "offline"), "activeTransfers": activeCount,
			"runningTransfers": runningCount, "failedTransfers": failedCount,
			"completedTransfers": len(history), "uploadBps": uploadBps, "downloadBps": downloadBps,
		},
		"checkedAt": time.Now().UTC(),
	})
}

func countDashboardStatus(items []dashboardDrive, status string) int {
	count := 0
	for _, item := range items {
		if item.Status == status {
			count++
		}
	}
	return count
}

func (s *Server) handleDrives(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"drives": s.store.ListDrives(true)})
	case http.MethodPost:
		var cfg drivers.DriveConfig
		if err := decodeJSON(r, &cfg); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
			return
		}
		if _, err := drivers.NewDriver(cfg); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
			return
		}
		saved, err := s.store.UpsertDrive(cfg)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
			return
		}
		s.invalidateDriver(saved.ID)
		writeJSON(w, http.StatusOK, map[string]any{"drive": saved})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleDriveTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var cfg drivers.DriveConfig
	if err := decodeJSON(r, &cfg); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	if cfg.ID != "" {
		if existing, ok := s.store.GetDrive(cfg.ID); ok {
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
		}
	}
	drv, err := drivers.NewDriver(cfg)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": redactError(err)})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	if err := drv.Test(ctx); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": redactError(err)})
		return
	}
	q, _ := drv.Quota(ctx)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "quota": q})
}

func (s *Server) handleDriveItem(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/drives/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing drive id"})
		return
	}
	id := parts[0]
	if len(parts) == 2 && parts[1] == "quota" && r.Method == http.MethodGet {
		drv, err := s.getDriver(id)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
			return
		}
		q, err := drv.Quota(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": redactError(err)})
			return
		}
		writeJSON(w, http.StatusOK, q)
		return
	}
	if r.Method == http.MethodDelete {
		if err := s.store.DeleteDrive(id); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": redactError(err)})
			return
		}
		s.invalidateDriver(id)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
}

func (s *Server) handleOpen115DeviceCode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AppID    string `json:"appId"`
		AuthBase string `json:"authBase"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	res, err := drivers.RequestOpen115DeviceCode(r.Context(), body.AuthBase, body.AppID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleOpen115ExchangeToken(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AuthBase     string `json:"authBase"`
		UID          string `json:"uid"`
		CodeVerifier string `json:"codeVerifier"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	at, rt, exp, err := drivers.ExchangeOpen115DeviceToken(r.Context(), body.AuthBase, body.UID, body.CodeVerifier)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"accessToken":  at,
		"refreshToken": rt,
		"expiresIn":    exp,
	})
}

func (s *Server) enrichEntries(driveID string, items []drivers.FileEntry) []EnrichedFileEntry {
	out := make([]EnrichedFileEntry, len(items))
	for i, it := range items {
		out[i] = EnrichedFileEntry{
			FileEntry: it,
			Starred:   s.store.IsStarred(driveID, it.Path),
			Tags:      s.store.GetFileTags(driveID, it.Path),
		}
	}
	return out
}

func (s *Server) handleFiles(w http.ResponseWriter, r *http.Request) {
	driveID := r.URL.Query().Get("driveId")
	drv, err := s.getDriver(driveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
		return
	}
	driveID, err = s.resolveDefaultDriveID(driveID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	vpath := r.URL.Query().Get("path")
	if vpath == "" {
		vpath = "/"
	}
	category := r.URL.Query().Get("category")
	search := strings.TrimSpace(r.URL.Query().Get("search"))
	starredOnly := r.URL.Query().Get("starred") == "1"
	tagID := strings.TrimSpace(r.URL.Query().Get("tagId"))
	sortBy := r.URL.Query().Get("sortBy")
	sortDir := r.URL.Query().Get("sortDir")

	var raw []drivers.FileEntry
	if starredOnly {
		paths := s.store.ListStarredPaths(driveID)
		for _, p := range paths {
			if st, err := drv.Stat(r.Context(), p); err == nil {
				raw = append(raw, st)
			}
		}
	} else if tagID != "" {
		paths := s.store.ListPathsByTag(driveID, tagID)
		for _, p := range paths {
			if st, err := drv.Stat(r.Context(), p); err == nil {
				raw = append(raw, st)
			}
		}
	} else if search != "" || (category != "" && category != "all") {
		raw, err = drv.Search(r.Context(), search, category)
	} else {
		raw, err = drv.List(r.Context(), vpath)
	}
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, drivers.ErrInvalidPath) {
			code = http.StatusBadRequest
		} else if errors.Is(err, drivers.ErrNotFound) {
			code = http.StatusNotFound
		}
		writeJSON(w, code, map[string]string{"error": redactError(err)})
		return
	}
	items := s.enrichEntries(driveID, raw)
	if r.URL.Query().Get("media") == "1" {
		metaMap := EnrichMediaForDir(r.Context(), drv, raw)
		for i := range items {
			if m, ok := metaMap[items[i].Path]; ok {
				mc := m
				items[i].Media = &mc
			}
		}
	}
	sortFiles(items, sortBy, sortDir)
	writeJSON(w, http.StatusOK, map[string]any{
		"driveId": driveID,
		"path":    vpath,
		"items":   items,
	})
}

func sortFiles(items []EnrichedFileEntry, sortBy, sortDir string) {
	desc := strings.ToLower(sortDir) == "desc"
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].IsDir != items[j].IsDir {
			return items[i].IsDir
		}
		var less bool
		switch sortBy {
		case "size":
			less = items[i].Size < items[j].Size
		case "date":
			less = items[i].ModTime.Before(items[j].ModTime)
		case "type":
			less = items[i].Ext < items[j].Ext
		default:
			less = strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
		}
		if desc {
			return !less
		}
		return less
	})
}

func (s *Server) handlePhotos(w http.ResponseWriter, r *http.Request) {
	driveID := r.URL.Query().Get("driveId")
	drv, err := s.getDriver(driveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
		return
	}
	driveID, err = s.resolveDefaultDriveID(driveID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	raw, err := drv.Search(r.Context(), "", "image")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": redactError(err)})
		return
	}
	items := s.enrichEntries(driveID, raw)
	sort.Slice(items, func(i, j int) bool { return items[i].ModTime.After(items[j].ModTime) })

	type PhotoGroup struct {
		Label string              `json:"label"`
		Items []EnrichedFileEntry `json:"items"`
	}
	now := time.Now()
	english := s.store.GetSettings().Language == "en"
	groupMap := map[string]*PhotoGroup{}
	var order []string
	for _, it := range items {
		lt := it.ModTime.Local()
		var label string
		if lt.Year() == now.Year() && lt.YearDay() == now.YearDay() {
			label = "今天"
			if english {
				label = "Today"
			}
		} else if lt.Year() == now.Year() && lt.Month() == now.Month() {
			label = "本月"
			if english {
				label = "This month"
			}
		} else {
			label = fmt.Sprintf("%d年%02d月", lt.Year(), lt.Month())
			if english {
				label = lt.Format("January 2006")
			}
		}
		g, ok := groupMap[label]
		if !ok {
			g = &PhotoGroup{Label: label}
			groupMap[label] = g
			order = append(order, label)
		}
		g.Items = append(g.Items, it)
	}
	groups := make([]PhotoGroup, 0, len(order))
	for _, k := range order {
		groups = append(groups, *groupMap[k])
	}
	writeJSON(w, http.StatusOK, map[string]any{"driveId": driveID, "total": len(items), "groups": groups})
}

func (s *Server) handleMkdir(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DriveID string `json:"driveId"`
		Path    string `json:"path"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
		return
	}
	if err := drv.Mkdir(r.Context(), body.Path); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleRename(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DriveID string `json:"driveId"`
		OldPath string `json:"oldPath"`
		NewName string `json:"newName"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	trimmed := strings.TrimSpace(body.NewName)
	if trimmed == "" || trimmed == "." || trimmed == ".." || strings.ContainsAny(body.NewName, "/\\") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "非法文件名"})
		return
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
		return
	}
	newPath := path.Join(path.Dir(body.OldPath), body.NewName)
	if err := drv.Rename(r.Context(), body.OldPath, newPath); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "newPath": newPath})
}

func (s *Server) handleMove(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DriveID   string   `json:"driveId"`
		Paths     []string `json:"paths"`
		TargetDir string   `json:"targetDir"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
		return
	}
	for _, p := range body.Paths {
		dst := path.Join(body.TargetDir, path.Base(p))
		if err := drv.Move(r.Context(), p, dst); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleCopy(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DriveID   string   `json:"driveId"`
		Paths     []string `json:"paths"`
		TargetDir string   `json:"targetDir"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
		return
	}
	for _, p := range body.Paths {
		dst := path.Join(body.TargetDir, path.Base(p))
		if dst == p {
			ext := path.Ext(p)
			dst = strings.TrimSuffix(p, ext) + "_copy" + ext
		}
		if err := drv.Copy(r.Context(), p, dst); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DriveID   string   `json:"driveId"`
		Paths     []string `json:"paths"`
		Permanent bool     `json:"permanent"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
		return
	}
	for _, p := range body.Paths {
		if err := drv.Delete(r.Context(), p, body.Permanent); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleBatchRename(w http.ResponseWriter, r *http.Request) {
	var body BatchRenameReq
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	diffs, err := ComputeBatchRenameDiffs(body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	if body.DryRun {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "dryRun": true, "diffs": diffs})
		return
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
		return
	}
	succeeded := make([]BatchRenameDiff, 0, len(diffs))
	failed := make([]BatchRenameFailure, 0)
	for _, d := range diffs {
		if d.NewPath == d.OldPath {
			continue
		}
		if err := drv.Rename(r.Context(), d.OldPath, d.NewPath); err != nil {
			failed = append(failed, BatchRenameFailure{
				OldPath: d.OldPath,
				NewPath: d.NewPath,
				Error:   redactError(err),
			})
			continue
		}
		succeeded = append(succeeded, d)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             len(failed) == 0,
		"renamed":        succeeded,
		"failed":         failed,
		"succeededCount": len(succeeded),
		"failedCount":    len(failed),
	})
}

type TransferFailure struct {
	File  string `json:"file"`
	Error string `json:"error"`
}

func writeTransferBatch(w http.ResponseWriter, records []TransferRecord, failed []TransferFailure) {
	if records == nil {
		records = []TransferRecord{}
	}
	if failed == nil {
		failed = []TransferFailure{}
	}
	status := http.StatusOK
	result := map[string]any{"ok": len(failed) == 0, "transfers": records, "failures": failed}
	if len(records) == 0 && len(failed) > 0 {
		status = http.StatusBadRequest
		result["error"] = fmt.Sprintf("%d 个文件未加入队列：%s", len(failed), failed[0].Error)
	}
	writeJSON(w, status, result)
}
func safeUploadFilename(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\\x00")
}
func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeJSON(w, 400, map[string]string{"error": redactError(err)})
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	driveID, err := s.resolveDefaultDriveID(r.FormValue("driveId"))
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": redactError(err)})
		return
	}
	drv, err := s.getDriver(driveID)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": redactError(err)})
		return
	}
	if _, ok := drv.(drivers.NewFileWriter); !ok {
		writeJSON(w, 400, map[string]string{"error": "此网盘不支持安全上传，请使用兼容的本地/WebDAV/S3 挂载"})
		return
	}
	targetDir, err := drivers.CleanRemotePath(r.FormValue("path"))
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "目标目录无效"})
		return
	}
	files := r.MultipartForm.File["files"]
	if len(files) == 0 {
		files = r.MultipartForm.File["file"]
	}
	if len(files) == 0 || len(files) > 100 {
		writeJSON(w, 400, map[string]string{"error": "每批请选择 1–100 个文件"})
		return
	}
	stagedDir := filepath.Join(s.store.DataDir(), "staging")
	if err = os.MkdirAll(stagedDir, 0700); err != nil {
		writeJSON(w, 500, map[string]string{"error": "创建暂存目录失败"})
		return
	}
	var records []TransferRecord
	var failed []TransferFailure
	for _, fh := range files {
		name := fh.Filename
		addFail := func(e error) { failed = append(failed, TransferFailure{name, redactError(e)}) }
		if !safeUploadFilename(name) {
			addFail(errors.New("文件名无效"))
			continue
		}
		if r.Context().Err() != nil {
			addFail(r.Context().Err())
			continue
		}
		remotePath := path.Join(targetDir, name)
		// Avoid overwrites and pointless staging; UploadNew also atomically checks at execution for supported drivers.
		if _, e := drv.Stat(r.Context(), remotePath); e == nil {
			addFail(errors.New("目标已存在，不会覆盖"))
			continue
		} else if !errors.Is(e, drivers.ErrNotFound) {
			addFail(e)
			continue
		}
		src, e := fh.Open()
		if e != nil {
			addFail(e)
			continue
		}
		dst, e := os.CreateTemp(stagedDir, "ul-*")
		if e != nil {
			src.Close()
			addFail(e)
			continue
		}
		tmpPath := dst.Name()
		n, copyErr := io.Copy(dst, &contextReader{ctx: r.Context(), r: src})
		closeErr := dst.Close()
		src.Close()
		if copyErr != nil || closeErr != nil || n != fh.Size {
			_ = os.Remove(tmpPath)
			if copyErr != nil {
				addFail(copyErr)
			} else if closeErr != nil {
				addFail(closeErr)
			} else {
				addFail(errors.New("文件暂存大小不一致"))
			}
			continue
		}
		rec, e := s.transfers.EnqueueStagedUpload(driveID, remotePath, tmpPath, n)
		if e != nil {
			_ = os.Remove(tmpPath)
			addFail(e)
			continue
		}
		records = append(records, rec)
	}
	writeTransferBatch(w, records, failed)
}

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	driveID := r.URL.Query().Get("driveId")
	vpath := r.URL.Query().Get("path")
	download := r.URL.Query().Get("download") == "1"
	drv, err := s.getDriver(driveID)
	if err != nil {
		http.Error(w, redactError(err), http.StatusNotFound)
		return
	}
	st, err := drv.Stat(r.Context(), vpath)
	if err != nil {
		http.Error(w, redactError(err), http.StatusNotFound)
		return
	}
	total := st.Size
	rangeHdr := r.Header.Get("Range")
	if rangeHdr != "" {
		start, end, ok := parseSingleRange(rangeHdr, total)
		if !ok {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", total))
			http.Error(w, "invalid range", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		length := end - start + 1
		rc, _, mime, err := drv.Open(r.Context(), vpath, start, length)
		if err != nil {
			http.Error(w, redactError(err), http.StatusInternalServerError)
			return
		}
		defer rc.Close()
		w.Header().Set("Content-Type", mime)
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
		applyUserFileSafetyHeaders(w, mime, download, st.Name)
		w.WriteHeader(http.StatusPartialContent)
		if r.Method != http.MethodHead {
			_, _ = io.Copy(w, rc)
		}
		return
	}
	rc, sz, mime, err := drv.Open(r.Context(), vpath, 0, 0)
	if err != nil {
		http.Error(w, redactError(err), http.StatusInternalServerError)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Accept-Ranges", "bytes")
	if sz > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(sz, 10))
	}
	applyUserFileSafetyHeaders(w, mime, download, st.Name)
	if r.Method != http.MethodHead {
		_, _ = io.Copy(w, rc)
	}
}

func parseSingleRange(rangeHdr string, size int64) (start, end int64, ok bool) {
	if !strings.HasPrefix(rangeHdr, "bytes=") || size <= 0 {
		return 0, 0, false
	}
	spec := strings.TrimSpace(strings.TrimPrefix(rangeHdr, "bytes="))
	if strings.Contains(spec, ",") {
		return 0, 0, false
	}
	parts := strings.SplitN(spec, "-", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	left, right := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
	if left == "" && right == "" {
		return 0, 0, false
	}
	if left == "" {
		// Suffix byte range: bytes=-N
		n, err := strconv.ParseInt(right, 10, 64)
		if err != nil || n <= 0 {
			return 0, 0, false
		}
		if n > size {
			n = size
		}
		return size - n, size - 1, true
	}
	s, err := strconv.ParseInt(left, 10, 64)
	if err != nil || s < 0 || s >= size {
		return 0, 0, false
	}
	e := size - 1
	if right != "" {
		parsed, err := strconv.ParseInt(right, 10, 64)
		if err != nil || parsed < s {
			return 0, 0, false
		}
		if parsed < e {
			e = parsed
		}
	}
	return s, e, true
}

func (s *Server) handleThumb(w http.ResponseWriter, r *http.Request) {
	driveID := r.URL.Query().Get("driveId")
	vpath := r.URL.Query().Get("path")
	drv, err := s.getDriver(driveID)
	if err != nil {
		http.Error(w, redactError(err), http.StatusNotFound)
		return
	}
	st, err := drv.Stat(r.Context(), vpath)
	if err != nil {
		http.Error(w, redactError(err), http.StatusNotFound)
		return
	}
	if st.Ext == "svg" {
		rc, _, mime, err := drv.Open(r.Context(), vpath, 0, 0)
		if err != nil {
			http.Error(w, redactError(err), http.StatusInternalServerError)
			return
		}
		defer rc.Close()
		w.Header().Set("Content-Type", mime)
		applyUserFileSafetyHeaders(w, mime, false, st.Name)
		_, _ = io.Copy(w, rc)
		return
	}
	rc, _, _, err := drv.Open(r.Context(), vpath, 0, 0)
	if err != nil {
		http.Error(w, redactError(err), http.StatusInternalServerError)
		return
	}
	defer rc.Close()
	key := fmt.Sprintf("%s:%s:%d:%d", driveID, vpath, st.Size, st.ModTime.Unix())
	thumb, err := generateThumbnail(s.store.DataDir(), key, rc, 320)
	if err != nil {
		http.Error(w, "thumbnail unavailable", http.StatusUnsupportedMediaType)
		return
	}
	ct := http.DetectContentType(thumb)
	if ct != "image/jpeg" && ct != "image/png" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(thumb)
}

func (s *Server) handleHash(w http.ResponseWriter, r *http.Request) {
	driveID := r.URL.Query().Get("driveId")
	vpath := r.URL.Query().Get("path")
	drv, err := s.getDriver(driveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
		return
	}
	res, err := drv.Hash(r.Context(), vpath)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleStar(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DriveID string   `json:"driveId"`
		Paths   []string `json:"paths"`
		Starred bool     `json:"starred"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	for _, p := range body.Paths {
		_ = s.store.ToggleStar(body.DriveID, p, body.Starred)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleTags(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"tags": s.store.ListTags()})
	case http.MethodPost:
		var body struct {
			Name  string `json:"name"`
			Color string `json:"color"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
			return
		}
		t, err := s.store.AddTag(body.Name, body.Color)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"tag": t})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleTagDelete(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/tags/")
	if r.Method == http.MethodDelete && id != "" {
		_ = s.store.DeleteTag(id)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
}

func (s *Server) handleFileTags(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DriveID string   `json:"driveId"`
		Paths   []string `json:"paths"`
		TagIDs  []string `json:"tagIds"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	for _, p := range body.Paths {
		_ = s.store.SetFileTags(body.DriveID, p, body.TagIDs)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleTrashList(w http.ResponseWriter, r *http.Request) {
	driveID := r.URL.Query().Get("driveId")
	drv, err := s.getDriver(driveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
		return
	}
	items, err := drv.ListTrash(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleTrashRestore(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DriveID string `json:"driveId"`
		TrashID string `json:"trashId"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
		return
	}
	if err := drv.RestoreTrash(r.Context(), body.TrashID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleTrashDelete(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DriveID string `json:"driveId"`
		TrashID string `json:"trashId"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
		return
	}
	if err := drv.DeleteTrash(r.Context(), body.TrashID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleTrashEmpty(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DriveID string `json:"driveId"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
		return
	}
	if err := drv.EmptyTrash(r.Context()); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleTransfers(w http.ResponseWriter, r *http.Request) {
	active, history := s.transfers.List()
	writeJSON(w, http.StatusOK, map[string]any{"active": active, "history": history})
}

func (s *Server) handleTransferDownload(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DriveID  string   `json:"driveId"`
		Paths    []string `json:"paths"`
		LocalDir string   `json:"localDir"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, 400, map[string]string{"error": redactError(err)})
		return
	}
	if len(body.Paths) == 0 || len(body.Paths) > 100 {
		writeJSON(w, 400, map[string]string{"error": "每批请选择 1–100 个文件"})
		return
	}
	var out []TransferRecord
	var failed []TransferFailure
	for _, p := range body.Paths {
		rec, err := s.transfers.EnqueueDownloadContext(r.Context(), body.DriveID, p, body.LocalDir)
		if err != nil {
			failed = append(failed, TransferFailure{p, redactError(err)})
			continue
		}
		out = append(out, rec)
	}
	writeTransferBatch(w, out, failed)
}

func (s *Server) handleTransferHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodDelete {
		if err := s.transfers.ClearHistory(); err != nil {
			writeJSON(w, 500, map[string]string{"error": "无法保存完成记录变更：" + redactError(err)})
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
}

func (s *Server) handleTransferAction(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/transfers/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) != 2 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid transfer action"})
		return
	}
	id, action := parts[0], parts[1]
	var err error
	switch action {
	case "pause":
		err = s.transfers.Pause(id)
	case "resume":
		err = s.transfers.Resume(id)
	case "cancel":
		err = s.transfers.Cancel(id)
	case "retry":
		err = s.transfers.Retry(id)
	case "forget":
		err = s.transfers.Forget(id)
	case "location", "reveal":
		s.handleTransferLocation(w, r, id, action)
		return
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown action"})
		return
	}
	if err != nil {
		status := http.StatusConflict
		if errors.Is(err, os.ErrNotExist) {
			status = http.StatusNotFound
		} else if strings.Contains(err.Error(), "queue is full") || strings.Contains(err.Error(), "manager is closed") {
			status = http.StatusServiceUnavailable
		}
		writeJSON(w, status, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSyncTasks(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"tasks": s.store.ListSyncTasks()})
	case http.MethodPost:
		var t SyncTask
		if err := decodeJSON(r, &t); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
			return
		}
		if t.Mode == "" {
			t.Mode = "incremental"
		}
		if t.ConflictRule == "" {
			t.ConflictRule = "overwrite"
		}
		saved, err := s.store.UpsertSyncTask(t)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"task": saved})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleSyncTaskDelete(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/sync/tasks/")
	if r.Method == http.MethodDelete && id != "" {
		_ = s.store.DeleteSyncTask(id)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
}

func (s *Server) handleSyncDryRun(w http.ResponseWriter, r *http.Request) {
	var t SyncTask
	if err := decodeJSON(r, &t); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	res, err := s.syncEng.Execute(r.Context(), t, true)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSyncRun(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID   string   `json:"id"`
		Task SyncTask `json:"task"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	t := body.Task
	if body.ID != "" {
		for _, cur := range s.store.ListSyncTasks() {
			if cur.ID == body.ID {
				t = cur
				break
			}
		}
	}
	res, err := s.syncEng.Execute(r.Context(), t, false)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleVaultStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.vault.Status())
}

func (s *Server) handleVaultInit(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Passphrase string `json:"passphrase"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	if err := s.vault.Init(body.Passphrase); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusOK, s.vault.Status())
}

func (s *Server) handleVaultUnlock(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Passphrase string `json:"passphrase"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	if err := s.vault.Unlock(body.Passphrase); err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusOK, s.vault.Status())
}

func (s *Server) handleVaultLock(w http.ResponseWriter, r *http.Request) {
	s.vault.Lock()
	writeJSON(w, http.StatusOK, s.vault.Status())
}

func writeVaultError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrVaultLocked):
		writeJSON(w, http.StatusLocked, map[string]string{"error": redactError(err)})
	case errors.Is(err, ErrVaultNotInit):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
	case errors.Is(err, ErrWrongPassword):
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": redactError(err)})
	case errors.Is(err, ErrVaultFileTooLarge):
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": redactError(err)})
	case errors.Is(err, os.ErrNotExist):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": redactError(err)})
	}
}

func (s *Server) handleVaultFiles(w http.ResponseWriter, r *http.Request) {
	items, err := s.vault.ListFiles()
	if err != nil {
		writeVaultError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleVaultUpload(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	fh := r.MultipartForm.File["files"]
	if len(fh) == 0 {
		fh = r.MultipartForm.File["file"]
	}
	if len(fh) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no file provided"})
		return
	}
	var added []VaultItem
	for _, f := range fh {
		rc, err := f.Open()
		if err != nil {
			continue
		}
		_, _, mime := drivers.ClassifyFile(f.Filename, false)
		item, err := s.vault.StoreFile(f.Filename, mime, rc)
		rc.Close()
		if err != nil {
			writeVaultError(w, err)
			return
		}
		added = append(added, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "items": added})
}

func (s *Server) handleVaultFile(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/vault/file/")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing id"})
		return
	}
	if r.Method == http.MethodDelete {
		if err := s.vault.DeleteFile(id); err != nil {
			writeVaultError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	item, plain, err := s.vault.OpenFile(id)
	if err != nil {
		writeVaultError(w, err)
		return
	}
	w.Header().Set("Content-Type", item.MimeType)
	applyUserFileSafetyHeaders(w, item.MimeType, r.URL.Query().Get("download") == "1", item.Name)
	if r.Method != http.MethodHead {
		_, _ = w.Write(plain)
	}
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.store.GetSettings())
	case http.MethodPost:
		var st AppSettings
		if err := decodeJSON(r, &st); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
			return
		}
		if err := s.store.SaveSettings(st); err != nil {
			status := http.StatusInternalServerError
			var ve settingValidationError
			if errors.As(err, &ve) {
				status = http.StatusBadRequest
			}
			writeJSON(w, status, map[string]string{"error": redactError(err)})
			return
		}
		saved := s.store.GetSettings()
		s.transfers.UpdateLimits(saved.MaxConcurrent, saved.SpeedLimitKBps)
		s.vault.SetAutoLockMinutes(saved.AutoLockMinutes)
		writeJSON(w, http.StatusOK, saved)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleTree(w http.ResponseWriter, r *http.Request) {
	driveID := r.URL.Query().Get("driveId")
	vpath := r.URL.Query().Get("path")
	if vpath == "" {
		vpath = "/"
	}
	drv, err := s.getDriver(driveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
		return
	}
	entries, err := drv.List(r.Context(), vpath)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	dirs := make([]drivers.FileEntry, 0)
	for _, e := range entries {
		if e.IsDir {
			dirs = append(dirs, e)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": vpath, "folders": dirs})
}

func (s *Server) handleDuplicates(w http.ResponseWriter, r *http.Request) {
	driveID := r.URL.Query().Get("driveId")
	vpath := r.URL.Query().Get("path")
	if vpath == "" {
		vpath = "/"
	}
	mode := r.URL.Query().Get("mode")
	drv, err := s.getDriver(driveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
		return
	}
	rep, err := FindDuplicates(r.Context(), drv, vpath, mode)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleStorageAnalyze(w http.ResponseWriter, r *http.Request) {
	driveID := r.URL.Query().Get("driveId")
	vpath := r.URL.Query().Get("path")
	if vpath == "" {
		vpath = "/"
	}
	drv, err := s.getDriver(driveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
		return
	}
	res, err := AnalyzeStorage(r.Context(), drv, vpath)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCleanEmpty(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DriveID string `json:"driveId"`
		Path    string `json:"path"`
		DryRun  bool   `json:"dryRun"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	if body.Path == "" {
		body.Path = "/"
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
		return
	}
	res, err := CleanEmptyFolders(r.Context(), drv, body.Path, body.DryRun)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleFlatten(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DriveID        string `json:"driveId"`
		Path           string `json:"path"`
		SingleFileOnly bool   `json:"singleFileOnly"`
		DryRun         bool   `json:"dryRun"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	if body.Path == "" {
		body.Path = "/"
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
		return
	}
	res, err := FlattenSubfolders(r.Context(), drv, body.Path, body.SingleFileOnly, body.DryRun)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSubtitlesList(w http.ResponseWriter, r *http.Request) {
	driveID := r.URL.Query().Get("driveId")
	vpath := r.URL.Query().Get("path")
	drv, err := s.getDriver(driveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
		return
	}
	dir := path.Dir(vpath)
	entries, err := drv.List(r.Context(), dir)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"subtitles": []drivers.FileEntry{}})
		return
	}
	subs := make([]drivers.FileEntry, 0)
	for _, e := range entries {
		if e.IsDir {
			continue
		}
		switch strings.ToLower(e.Ext) {
		case "vtt", "srt", "ass", "ssa":
			subs = append(subs, e)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"subtitles": subs})
}

func (s *Server) handleSubtitleVTT(w http.ResponseWriter, r *http.Request) {
	driveID := r.URL.Query().Get("driveId")
	vpath := r.URL.Query().Get("path")
	offsetMs, _ := strconv.Atoi(r.URL.Query().Get("offsetMs"))
	drv, err := s.getDriver(driveID)
	if err != nil {
		http.Error(w, redactError(err), http.StatusNotFound)
		return
	}
	rc, _, _, err := drv.Open(r.Context(), vpath, 0, 0)
	if err != nil {
		http.Error(w, redactError(err), http.StatusNotFound)
		return
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, 8<<20))
	if err != nil {
		http.Error(w, redactError(err), http.StatusInternalServerError)
		return
	}
	decoded := DecodeSubtitleBytes(raw)
	vtt := ConvertSubtitleToVTT(path.Ext(vpath), decoded, offsetMs)
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	_, _ = io.WriteString(w, vtt)
}

func (s *Server) handleRemoteURL(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DriveID   string `json:"driveId"`
		TargetDir string `json:"targetDir"`
		URL       string `json:"url"`
		FileName  string `json:"fileName"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	rec, err := RemoteURLDownloadToDrive(r.Context(), s.transfers, s.store, body.DriveID, body.TargetDir, body.URL, body.FileName)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "transfer": rec})
}

func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DriveID string   `json:"driveId"`
		Path    string   `json:"path"`
		Paths   []string `json:"paths"`
		Format  string   `json:"format"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": redactError(err)})
		return
	}
	body.DriveID, err = s.resolveDefaultDriveID(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	var entries []drivers.FileEntry
	if len(body.Paths) > 0 {
		for _, p := range body.Paths {
			if st, err := drv.Stat(r.Context(), p); err == nil {
				entries = append(entries, st)
			}
		}
	} else {
		p := body.Path
		if p == "" {
			p = "/"
		}
		entries, _ = drv.List(r.Context(), p)
	}
	baseURL := s.effectiveBaseURL(r)
	streamTok := ""
	if strings.EqualFold(body.Format, "m3u") {
		streamTok = s.issueStreamToken()
	}
	content, ct, fname := ExportFileList(body.Format, baseURL, streamTok, body.DriveID, entries)
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", fname))
	_, _ = io.WriteString(w, content)
}
