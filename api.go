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
	"net/http"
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

const AppVersion = "1.1"

type EnrichedFileEntry struct {
	drivers.FileEntry
	Starred bool       `json:"starred"`
	Tags    []string   `json:"tags"`
	Media   *MediaMeta `json:"media,omitempty"`
}

type Server struct {
	store     *Store
	vault     *VaultManager
	transfers *TransferManager
	syncEng   *SyncEngine
	authToken string
	mu        sync.RWMutex
	drvCache  map[string]drivers.Driver
}

func NewServer(store *Store, authToken string) *Server {
	st := store.GetSettings()
	s := &Server{
		store:     store,
		vault:     NewVaultManager(store.DataDir(), st.AutoLockMinutes),
		authToken: authToken,
		drvCache:  map[string]drivers.Driver{},
	}
	s.transfers = NewTransferManager(store, s.getDriver)
	s.syncEng = NewSyncEngine(store, s.getDriver)
	return s
}

func (s *Server) Close() {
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
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			raw, err := fs.ReadFile(sub, "index.html")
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
			if !s.checkAuth(r) {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
			h(w, r)
		})
	}

	api("/api/bootstrap", s.handleBootstrap)
	api("/api/drives", s.handleDrives)
	api("/api/drives/test", s.handleDriveTest)
	api("/api/drives/", s.handleDriveItem)
	api("/api/open115/device-code", s.handleOpen115DeviceCode)
	api("/api/open115/exchange-token", s.handleOpen115ExchangeToken)

	api("/api/files", s.handleFiles)
	api("/api/photos", s.handlePhotos)
	api("/api/files/mkdir", s.handleMkdir)
	api("/api/files/rename", s.handleRename)
	api("/api/files/move", s.handleMove)
	api("/api/files/copy", s.handleCopy)
	api("/api/files/delete", s.handleDelete)
	api("/api/files/batch-rename", s.handleBatchRename)
	api("/api/files/upload", s.handleUpload)
	api("/api/files/hash", s.handleHash)
	api("/api/files/star", s.handleStar)
	api("/api/files/tags", s.handleFileTags)

	api("/api/tags", s.handleTags)
	api("/api/tags/", s.handleTagDelete)

	api("/api/stream", s.handleStream)
	api("/api/thumb", s.handleThumb)

	api("/api/trash", s.handleTrashList)
	api("/api/trash/restore", s.handleTrashRestore)
	api("/api/trash/delete", s.handleTrashDelete)
	api("/api/trash/empty", s.handleTrashEmpty)

	api("/api/transfers", s.handleTransfers)
	api("/api/transfers/download", s.handleTransferDownload)
	api("/api/transfers/history", s.handleTransferHistory)
	api("/api/transfers/", s.handleTransferAction)

	api("/api/sync/tasks", s.handleSyncTasks)
	api("/api/sync/tasks/", s.handleSyncTaskDelete)
	api("/api/sync/dry-run", s.handleSyncDryRun)
	api("/api/sync/run", s.handleSyncRun)

	api("/api/vault/status", s.handleVaultStatus)
	api("/api/vault/init", s.handleVaultInit)
	api("/api/vault/unlock", s.handleVaultUnlock)
	api("/api/vault/lock", s.handleVaultLock)
	api("/api/vault/files", s.handleVaultFiles)
	api("/api/vault/upload", s.handleVaultUpload)
	api("/api/vault/file/", s.handleVaultFile)

	api("/api/tree", s.handleTree)
	api("/api/tools/duplicates", s.handleDuplicates)
	api("/api/tools/storage", s.handleStorageAnalyze)
	api("/api/tools/clean-empty", s.handleCleanEmpty)
	api("/api/tools/flatten", s.handleFlatten)
	api("/api/subtitles", s.handleSubtitlesList)
	api("/api/subtitle/vtt", s.handleSubtitleVTT)
	api("/api/transfers/remote-url", s.handleRemoteURL)
	api("/api/export", s.handleExport)
	api("/api/settings", s.handleSettings)

	return mux
}

func setSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

func (s *Server) checkAuth(r *http.Request) bool {
	if s.authToken == "" {
		return true
	}
	hdr := r.Header.Get("Authorization")
	if strings.HasPrefix(hdr, "Bearer ") {
		tok := strings.TrimPrefix(hdr, "Bearer ")
		if subtle.ConstantTimeCompare([]byte(tok), []byte(s.authToken)) == 1 {
			return true
		}
	}
	if q := r.URL.Query().Get("token"); q != "" {
		if subtle.ConstantTimeCompare([]byte(q), []byte(s.authToken)) == 1 {
			return true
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
	quotas := map[string]drivers.QuotaInfo{}
	for _, d := range drives {
		if drv, err := s.getDriver(d.ID); err == nil {
			ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
			if q, err := drv.Quota(ctx); err == nil {
				quotas[d.ID] = q
			}
			cancel()
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":  AppVersion,
		"drives":   drives,
		"quotas":   quotas,
		"settings": s.store.GetSettings(),
		"tags":     s.store.ListTags(),
		"vault":    s.vault.Status(),
	})
}

func (s *Server) handleDrives(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"drives": s.store.ListDrives(true)})
	case http.MethodPost:
		var cfg drivers.DriveConfig
		if err := decodeJSON(r, &cfg); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if _, err := drivers.NewDriver(cfg); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		saved, err := s.store.UpsertDrive(cfg)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	if err := drv.Test(ctx); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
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
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		q, err := drv.Quota(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, q)
		return
	}
	if r.Method == http.MethodDelete {
		if err := s.store.DeleteDrive(id); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	res, err := drivers.RequestOpen115DeviceCode(r.Context(), body.AuthBase, body.AppID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	at, rt, exp, err := drivers.ExchangeOpen115DeviceToken(r.Context(), body.AuthBase, body.UID, body.CodeVerifier)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	if driveID == "" {
		driveID = s.store.ListDrives(true)[0].ID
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
		writeJSON(w, code, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	if driveID == "" {
		driveID = s.store.ListDrives(true)[0].ID
	}
	raw, err := drv.Search(r.Context(), "", "image")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	items := s.enrichEntries(driveID, raw)
	sort.Slice(items, func(i, j int) bool { return items[i].ModTime.After(items[j].ModTime) })

	type PhotoGroup struct {
		Label string              `json:"label"`
		Items []EnrichedFileEntry `json:"items"`
	}
	now := time.Now()
	groupMap := map[string]*PhotoGroup{}
	var order []string
	for _, it := range items {
		lt := it.ModTime.Local()
		var label string
		if lt.Year() == now.Year() && lt.YearDay() == now.YearDay() {
			label = "今天"
		} else if lt.Year() == now.Year() && lt.Month() == now.Month() {
			label = "本月"
		} else {
			label = fmt.Sprintf("%d年%02d月", lt.Year(), lt.Month())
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	if err := drv.Mkdir(r.Context(), body.Path); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if strings.ContainsAny(body.NewName, "/\\") || strings.TrimSpace(body.NewName) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid newName"})
		return
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	newPath := path.Join(path.Dir(body.OldPath), body.NewName)
	if err := drv.Rename(r.Context(), body.OldPath, newPath); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	for _, p := range body.Paths {
		dst := path.Join(body.TargetDir, path.Base(p))
		if err := drv.Move(r.Context(), p, dst); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	for _, p := range body.Paths {
		dst := path.Join(body.TargetDir, path.Base(p))
		if dst == p {
			ext := path.Ext(p)
			dst = strings.TrimSuffix(p, ext) + "_copy" + ext
		}
		if err := drv.Copy(r.Context(), p, dst); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	for _, p := range body.Paths {
		if err := drv.Delete(r.Context(), p, body.Permanent); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleBatchRename(w http.ResponseWriter, r *http.Request) {
	var body BatchRenameReq
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	diffs, err := ComputeBatchRenameDiffs(body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if body.DryRun {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "dryRun": true, "diffs": diffs})
		return
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	for _, d := range diffs {
		if d.NewPath != d.OldPath {
			if err := drv.Rename(r.Context(), d.OldPath, d.NewPath); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "renamed": diffs})
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	driveID := r.FormValue("driveId")
	targetDir := r.FormValue("path")
	if targetDir == "" {
		targetDir = "/"
	}
	files := r.MultipartForm.File["files"]
	if len(files) == 0 {
		if fh, ok := r.MultipartForm.File["file"]; ok {
			files = fh
		}
	}
	if len(files) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no files uploaded"})
		return
	}
	stagedDir := filepath.Join(s.store.DataDir(), "staging")
	_ = os.MkdirAll(stagedDir, 0o700)
	var records []TransferRecord
	for _, fh := range files {
		src, err := fh.Open()
		if err != nil {
			continue
		}
		tmpPath := filepath.Join(stagedDir, "ul-"+randomHex(6)+"-"+filepath.Base(fh.Filename))
		dst, err := os.Create(tmpPath)
		if err != nil {
			src.Close()
			continue
		}
		n, err := io.Copy(dst, src)
		dst.Close()
		src.Close()
		if err != nil {
			_ = os.Remove(tmpPath)
			continue
		}
		remotePath := path.Join(targetDir, filepath.Base(fh.Filename))
		rec, err := s.transfers.EnqueueUpload(driveID, remotePath, tmpPath, n)
		if err == nil {
			records = append(records, rec)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "transfers": records})
}

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	driveID := r.URL.Query().Get("driveId")
	vpath := r.URL.Query().Get("path")
	download := r.URL.Query().Get("download") == "1"
	drv, err := s.getDriver(driveID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	st, err := drv.Stat(r.Context(), vpath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	total := st.Size
	var start, end int64
	end = total - 1
	rangeHdr := r.Header.Get("Range")
	if rangeHdr != "" && strings.HasPrefix(rangeHdr, "bytes=") && total > 0 {
		spec := strings.TrimPrefix(rangeHdr, "bytes=")
		if idx := strings.Index(spec, ","); idx >= 0 {
			spec = spec[:idx]
		}
		parts := strings.SplitN(spec, "-", 2)
		if len(parts) == 2 {
			if parts[0] != "" {
				start, _ = strconv.ParseInt(parts[0], 10, 64)
			}
			if parts[1] != "" {
				if e, err := strconv.ParseInt(parts[1], 10, 64); err == nil {
					end = e
				}
			}
			if end >= total {
				end = total - 1
			}
			if start < 0 || start > end {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", total))
				http.Error(w, "invalid range", http.StatusRequestedRangeNotSatisfiable)
				return
			}
			length := end - start + 1
			rc, _, mime, err := drv.Open(r.Context(), vpath, start, length)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			defer rc.Close()
			w.Header().Set("Content-Type", mime)
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
			w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.Copy(w, rc)
			return
		}
	}
	rc, sz, mime, err := drv.Open(r.Context(), vpath, 0, 0)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Accept-Ranges", "bytes")
	if sz > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(sz, 10))
	}
	if download {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", st.Name))
	}
	_, _ = io.Copy(w, rc)
}

func (s *Server) handleThumb(w http.ResponseWriter, r *http.Request) {
	driveID := r.URL.Query().Get("driveId")
	vpath := r.URL.Query().Get("path")
	drv, err := s.getDriver(driveID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	st, err := drv.Stat(r.Context(), vpath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if st.Ext == "svg" {
		rc, _, mime, err := drv.Open(r.Context(), vpath, 0, 0)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer rc.Close()
		w.Header().Set("Content-Type", mime)
		_, _ = io.Copy(w, rc)
		return
	}
	rc, _, _, err := drv.Open(r.Context(), vpath, 0, 0)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rc.Close()
	key := fmt.Sprintf("%s:%s:%d:%d", driveID, vpath, st.Size, st.ModTime.Unix())
	thumb, err := generateThumbnail(s.store.DataDir(), key, rc, 320)
	if err != nil {
		http.Error(w, "thumbnail unavailable", http.StatusUnsupportedMediaType)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(thumb)
}

func (s *Server) handleHash(w http.ResponseWriter, r *http.Request) {
	driveID := r.URL.Query().Get("driveId")
	vpath := r.URL.Query().Get("path")
	drv, err := s.getDriver(driveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	res, err := drv.Hash(r.Context(), vpath)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		t, err := s.store.AddTag(body.Name, body.Color)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	items, err := drv.ListTrash(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	if err := drv.RestoreTrash(r.Context(), body.TrashID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	if err := drv.DeleteTrash(r.Context(), body.TrashID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleTrashEmpty(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DriveID string `json:"driveId"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	if err := drv.EmptyTrash(r.Context()); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	var out []TransferRecord
	for _, p := range body.Paths {
		rec, err := s.transfers.EnqueueDownload(body.DriveID, p, body.LocalDir)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		out = append(out, rec)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "transfers": out})
}

func (s *Server) handleTransferHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodDelete {
		_ = s.store.ClearTransferHistory()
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
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown action"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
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
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	res, err := s.syncEng.Execute(r.Context(), t, true)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := s.vault.Init(body.Passphrase); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, s.vault.Status())
}

func (s *Server) handleVaultUnlock(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Passphrase string `json:"passphrase"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := s.vault.Unlock(body.Passphrase); err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, s.vault.Status())
}

func (s *Server) handleVaultLock(w http.ResponseWriter, r *http.Request) {
	s.vault.Lock()
	writeJSON(w, http.StatusOK, s.vault.Status())
}

func (s *Server) handleVaultFiles(w http.ResponseWriter, r *http.Request) {
	items, err := s.vault.ListFiles()
	if err != nil {
		writeJSON(w, http.StatusLocked, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleVaultUpload(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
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
			writeJSON(w, http.StatusLocked, map[string]string{"error": err.Error()})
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
			writeJSON(w, http.StatusLocked, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	item, plain, err := s.vault.OpenFile(id)
	if err != nil {
		writeJSON(w, http.StatusLocked, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", item.MimeType)
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", item.Name))
	}
	_, _ = w.Write(plain)
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.store.GetSettings())
	case http.MethodPost:
		var st AppSettings
		if err := decodeJSON(r, &st); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := s.store.SaveSettings(st); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		s.transfers.UpdateLimits(st.MaxConcurrent, st.SpeedLimitKBps)
		s.vault.SetAutoLockMinutes(st.AutoLockMinutes)
		writeJSON(w, http.StatusOK, s.store.GetSettings())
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
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	entries, err := drv.List(r.Context(), vpath)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	rep, err := FindDuplicates(r.Context(), drv, vpath, mode)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	res, err := AnalyzeStorage(r.Context(), drv, vpath)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if body.Path == "" {
		body.Path = "/"
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	res, err := CleanEmptyFolders(r.Context(), drv, body.Path, body.DryRun)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if body.Path == "" {
		body.Path = "/"
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	res, err := FlattenSubfolders(r.Context(), drv, body.Path, body.SingleFileOnly, body.DryRun)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSubtitlesList(w http.ResponseWriter, r *http.Request) {
	driveID := r.URL.Query().Get("driveId")
	vpath := r.URL.Query().Get("path")
	drv, err := s.getDriver(driveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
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
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	rc, _, _, err := drv.Open(r.Context(), vpath, 0, 0)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, 8<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	vtt := ConvertSubtitleToVTT(path.Ext(vpath), string(raw), offsetMs)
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	rec, err := RemoteURLDownloadToDrive(r.Context(), s.transfers, s.store, body.DriveID, body.TargetDir, body.URL, body.FileName)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	drv, err := s.getDriver(body.DriveID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	if body.DriveID == "" {
		body.DriveID = s.store.ListDrives(true)[0].ID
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
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	baseURL := scheme + "://" + r.Host
	content, ct, fname := ExportFileList(body.Format, baseURL, s.authToken, body.DriveID, entries)
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", fname))
	_, _ = io.WriteString(w, content)
}
