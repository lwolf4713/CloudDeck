package main

import (
	"context"
	"encoding/json"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"clouddeck/drivers"
)

type GlobalSearchItem struct {
	drivers.FileEntry
	DriveID   string `json:"driveId"`
	DriveName string `json:"driveName"`
	DriveType string `json:"driveType"`
	Category  string `json:"category"`
	Ext       string `json:"ext"`
}

type DriveErrorNote struct {
	DriveID   string `json:"driveId"`
	DriveName string `json:"driveName"`
	Error     string `json:"error"`
}

func classifyCategoryV17(name string, isDir bool) (string, string) {
	if isDir {
		return "folder", ""
	}
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
	switch ext {
	case "go", "js", "mjs", "ts", "tsx", "jsx", "py", "rs", "java", "c", "cpp", "h", "hpp", "cs", "php", "rb", "sh", "ps1", "sql", "json", "yaml", "yml", "toml", "xml", "html", "css", "scss", "vue", "svelte":
		return "code", ext
	}
	cat, _, _ := drivers.ClassifyFile(name, false)
	if cat == "" {
		cat = "other"
	}
	return cat, ext
}

func parseDriveFilter(raw string) map[string]bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	out := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		id := strings.TrimSpace(part)
		if id != "" {
			out[id] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *Server) selectTargetDrives(filterRaw string) []drivers.DriveConfig {
	all := s.store.ListDrives(true)
	filter := parseDriveFilter(filterRaw)
	if filter == nil {
		return all
	}
	out := make([]drivers.DriveConfig, 0, len(all))
	for _, d := range all {
		if filter[d.ID] {
			out = append(out, d)
		}
	}
	return out
}

// handleGlobalSearch searches across all mounted drives concurrently with bounded workers and per-drive timeout.
func (s *Server) handleGlobalSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	catFilter := strings.TrimSpace(strings.ToLower(r.URL.Query().Get("category")))
	limit := 200
	if rawLim := strings.TrimSpace(r.URL.Query().Get("limit")); rawLim != "" {
		if n, err := strconv.Atoi(rawLim); err == nil && n > 0 && n <= 1000 {
			limit = n
		}
	}
	drives := s.selectTargetDrives(r.URL.Query().Get("driveIds"))
	if len(drives) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"query":       q,
			"total":       0,
			"items":       []GlobalSearchItem{},
			"driveErrors": []DriveErrorNote{},
		})
		return
	}

	type driveRes struct {
		items []GlobalSearchItem
		err   *DriveErrorNote
	}
	resSlice := make([]driveRes, len(drives))
	jobs := make(chan int)
	workers := len(drives)
	if workers > 4 {
		workers = 4
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				d := drives[idx]
				drv, err := s.getDriver(d.ID)
				if err != nil {
					resSlice[idx] = driveRes{err: &DriveErrorNote{DriveID: d.ID, DriveName: d.Name, Error: RedactSecrets(err.Error())}}
					continue
				}
				ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
				var entries []drivers.FileEntry
				if q != "" {
					entries, err = drv.Search(ctx, q, "")
				} else {
					// When query is empty and category filter is given, walk up to 400 entries per drive
					entries, err = walkDriveBounded(ctx, drv, "/", 8, 400)
				}
				cancel()
				if err != nil {
					resSlice[idx] = driveRes{err: &DriveErrorNote{DriveID: d.ID, DriveName: d.Name, Error: RedactSecrets(err.Error())}}
					continue
				}
				var hits []GlobalSearchItem
				for _, e := range entries {
					cat, ext := classifyCategoryV17(e.Name, e.IsDir)
					if catFilter != "" && catFilter != "all" {
						if catFilter == "doc" && cat != "doc" {
							continue
						} else if catFilter != "doc" && cat != catFilter {
							continue
						}
					}
					hits = append(hits, GlobalSearchItem{
						FileEntry: e,
						DriveID:   d.ID,
						DriveName: d.Name,
						DriveType: d.Type,
						Category:  cat,
						Ext:       ext,
					})
				}
				resSlice[idx] = driveRes{items: hits}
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

	var allItems []GlobalSearchItem
	var driveErrors []DriveErrorNote
	for _, r := range resSlice {
		if r.err != nil {
			driveErrors = append(driveErrors, *r.err)
		}
		allItems = append(allItems, r.items...)
	}
	sort.Slice(allItems, func(i, j int) bool {
		if !allItems[i].ModTime.Equal(allItems[j].ModTime) {
			return allItems[i].ModTime.After(allItems[j].ModTime)
		}
		return strings.ToLower(allItems[i].Name) < strings.ToLower(allItems[j].Name)
	})
	total := len(allItems)
	if len(allItems) > limit {
		allItems = allItems[:limit]
	}
	if allItems == nil {
		allItems = []GlobalSearchItem{}
	}
	if driveErrors == nil {
		driveErrors = []DriveErrorNote{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"query":       q,
		"total":       total,
		"items":       allItems,
		"driveErrors": driveErrors,
	})
}

func walkDriveBounded(ctx context.Context, drv drivers.Driver, root string, maxDepth, maxEntries int) ([]drivers.FileEntry, error) {
	var out []drivers.FileEntry
	visited := map[string]struct{}{}
	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > maxDepth || len(out) >= maxEntries {
			return nil
		}
		if _, ok := visited[dir]; ok {
			return nil
		}
		visited[dir] = struct{}{}
		entries, err := drv.List(ctx, dir)
		if err != nil {
			if depth == 0 {
				return err
			}
			return nil
		}
		for _, e := range entries {
			if len(out) >= maxEntries {
				return nil
			}
			if e.IsDir {
				if err := walk(e.Path, depth+1); err != nil {
					return err
				}
			} else {
				out = append(out, e)
			}
		}
		return nil
	}
	err := walk(root, 0)
	return out, err
}

type CategoryBucket struct {
	Category string             `json:"category"`
	Label    string             `json:"label"`
	Count    int                `json:"count"`
	Bytes    int64              `json:"bytes"`
	Samples  []GlobalSearchItem `json:"samples"`
}

// handleCategoriesSummary aggregates smart file classification across all selected drives.
func (s *Server) handleCategoriesSummary(w http.ResponseWriter, r *http.Request) {
	drives := s.selectTargetDrives(r.URL.Query().Get("driveIds"))
	labels := map[string]string{
		"image":   "图片",
		"video":   "视频",
		"audio":   "音频",
		"doc":     "文档",
		"archive": "压缩包",
		"code":    "代码与配置",
		"other":   "其他文件",
	}
	order := []string{"image", "video", "audio", "doc", "archive", "code", "other"}
	buckets := map[string]*CategoryBucket{}
	for _, k := range order {
		buckets[k] = &CategoryBucket{Category: k, Label: labels[k], Samples: []GlobalSearchItem{}}
	}

	var mu sync.Mutex
	var driveErrors []DriveErrorNote
	var totalFiles int
	var totalBytes int64

	jobs := make(chan drivers.DriveConfig)
	workers := len(drives)
	if workers > 4 {
		workers = 4
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for d := range jobs {
				drv, err := s.getDriver(d.ID)
				if err != nil {
					mu.Lock()
					driveErrors = append(driveErrors, DriveErrorNote{DriveID: d.ID, DriveName: d.Name, Error: RedactSecrets(err.Error())})
					mu.Unlock()
					continue
				}
				ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
				entries, err := walkDriveBounded(ctx, drv, "/", 8, 800)
				cancel()
				if err != nil {
					mu.Lock()
					driveErrors = append(driveErrors, DriveErrorNote{DriveID: d.ID, DriveName: d.Name, Error: RedactSecrets(err.Error())})
					mu.Unlock()
					continue
				}
				mu.Lock()
				for _, e := range entries {
					if e.IsDir {
						continue
					}
					cat, ext := classifyCategoryV17(e.Name, false)
					b := buckets[cat]
					if b == nil {
						b = buckets["other"]
					}
					b.Count++
					b.Bytes += e.Size
					totalFiles++
					totalBytes += e.Size
					if len(b.Samples) < 6 {
						b.Samples = append(b.Samples, GlobalSearchItem{
							FileEntry: e,
							DriveID:   d.ID,
							DriveName: d.Name,
							DriveType: d.Type,
							Category:  cat,
							Ext:       ext,
						})
					}
				}
				mu.Unlock()
			}
		}()
	}
sendCat:
	for _, d := range drives {
		select {
		case jobs <- d:
		case <-r.Context().Done():
			break sendCat
		}
	}
	close(jobs)
	wg.Wait()

	list := make([]CategoryBucket, 0, len(order))
	for _, k := range order {
		list = append(list, *buckets[k])
	}
	if driveErrors == nil {
		driveErrors = []DriveErrorNote{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"totalFiles":  totalFiles,
		"totalBytes":  totalBytes,
		"categories":  list,
		"driveErrors": driveErrors,
	})
}

type UnifiedMediaItem struct {
	GlobalSearchItem
	Media *MediaMeta `json:"media,omitempty"`
}

// handleUnifiedMedia aggregates photos and videos across all mounted drives for the Unified Media Center.
func (s *Server) handleUnifiedMedia(w http.ResponseWriter, r *http.Request) {
	mediaType := strings.TrimSpace(strings.ToLower(r.URL.Query().Get("type")))
	if mediaType == "" {
		mediaType = "all"
	}
	drives := s.selectTargetDrives(r.URL.Query().Get("driveIds"))

	var mu sync.Mutex
	var photos []UnifiedMediaItem
	var videos []UnifiedMediaItem
	var driveErrors []DriveErrorNote

	jobs := make(chan drivers.DriveConfig)
	workers := len(drives)
	if workers > 4 {
		workers = 4
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for d := range jobs {
				drv, err := s.getDriver(d.ID)
				if err != nil {
					mu.Lock()
					driveErrors = append(driveErrors, DriveErrorNote{DriveID: d.ID, DriveName: d.Name, Error: RedactSecrets(err.Error())})
					mu.Unlock()
					continue
				}
				ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
				entries, err := walkDriveBounded(ctx, drv, "/", 8, 800)
				cancel()
				if err != nil {
					mu.Lock()
					driveErrors = append(driveErrors, DriveErrorNote{DriveID: d.ID, DriveName: d.Name, Error: RedactSecrets(err.Error())})
					mu.Unlock()
					continue
				}
				mu.Lock()
				for _, e := range entries {
					if e.IsDir {
						continue
					}
					cat, ext := classifyCategoryV17(e.Name, false)
					if cat == "image" && (mediaType == "all" || mediaType == "image") {
						photos = append(photos, UnifiedMediaItem{
							GlobalSearchItem: GlobalSearchItem{
								FileEntry: e, DriveID: d.ID, DriveName: d.Name, DriveType: d.Type, Category: cat, Ext: ext,
							},
						})
					} else if cat == "video" && (mediaType == "all" || mediaType == "video") {
						mm := ParseMediaFilename(e.Name)
						videos = append(videos, UnifiedMediaItem{
							GlobalSearchItem: GlobalSearchItem{
								FileEntry: e, DriveID: d.ID, DriveName: d.Name, DriveType: d.Type, Category: cat, Ext: ext,
							},
							Media: &mm,
						})
					}
				}
				mu.Unlock()
			}
		}()
	}
sendMedia:
	for _, d := range drives {
		select {
		case jobs <- d:
		case <-r.Context().Done():
			break sendMedia
		}
	}
	close(jobs)
	wg.Wait()

	sort.Slice(photos, func(i, j int) bool { return photos[i].ModTime.After(photos[j].ModTime) })
	sort.Slice(videos, func(i, j int) bool { return videos[i].ModTime.After(videos[j].ModTime) })
	if photos == nil {
		photos = []UnifiedMediaItem{}
	}
	if videos == nil {
		videos = []UnifiedMediaItem{}
	}
	if driveErrors == nil {
		driveErrors = []DriveErrorNote{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"totalPhotos": len(photos),
		"totalVideos": len(videos),
		"photos":      photos,
		"videos":      videos,
		"driveErrors": driveErrors,
	})
}

// handleCrossTransfer enqueues one or more cross-drive copy/move transfer tasks.
func (s *Server) handleCrossTransfer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SrcDriveID   string   `json:"srcDriveId"`
		DstDriveID   string   `json:"dstDriveId"`
		Paths        []string `json:"paths"`
		DstDir       string   `json:"dstDir"`
		Mode         string   `json:"mode"` // "copy" or "move"
		ConflictRule string   `json:"conflictRule"` // "skip", "rename", "overwrite"
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if req.SrcDriveID == "" || req.DstDriveID == "" || len(req.Paths) == 0 {
		writeErr(w, http.StatusBadRequest, errString("srcDriveId, dstDriveId and paths are required"))
		return
	}
	if req.Mode != "copy" && req.Mode != "move" {
		req.Mode = "copy"
	}
	if req.ConflictRule != "skip" && req.ConflictRule != "overwrite" {
		req.ConflictRule = "rename"
	}
	dstDir := cleanVPath(req.DstDir)
	var records []TransferRecord
	for _, rawP := range req.Paths {
		srcPath := cleanVPath(rawP)
		if srcPath == "/" {
			writeErr(w, http.StatusBadRequest, errString("cannot cross-transfer root directory"))
			return
		}
		dstPath := path.Join(dstDir, path.Base(srcPath))
		rec, err := s.transfers.EnqueueCrossTransfer(CrossTransferRequest{
			SrcDriveID:   req.SrcDriveID,
			SrcPath:      srcPath,
			DstDriveID:   req.DstDriveID,
			DstPath:      dstPath,
			Mode:         req.Mode,
			ConflictRule: req.ConflictRule,
		})
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		records = append(records, rec)
	}
	if s.alerts != nil {
		s.alerts.RecordAudit("cross_"+req.Mode, req.SrcDriveID+" -> "+req.DstDriveID, "已加入跨网盘传输队列", map[string]any{
			"count": len(records), "dstDir": dstDir, "conflictRule": req.ConflictRule,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": records, "count": len(records)})
}

func (s *Server) handleSystemMetrics(w http.ResponseWriter, r *http.Request) {
	active, _ := s.transfers.List()
	var rxBps, txBps int64
	for _, t := range active {
		if t.Status != "running" {
			continue
		}
		switch t.Direction {
		case "upload":
			txBps += t.SpeedBps
		case "download":
			rxBps += t.SpeedBps
		case "cross_copy", "cross_move":
			rxBps += t.SpeedBps
			txBps += t.SpeedBps
		}
	}
	m := s.sysmon.Collect(rxBps, txBps)
	writeJSON(w, http.StatusOK, m)
}

type errString string

func (e errString) Error() string { return string(e) }
