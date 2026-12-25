package main

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"clouddeck/drivers"
)

type GlobalSearchItem struct {
	EnrichedFileEntry
	DriveID   string `json:"driveId"`
	DriveName string `json:"driveName"`
}
type GlobalSearchDrive struct {
	DriveID   string `json:"driveId"`
	DriveName string `json:"driveName"`
	Count     int    `json:"count"`
	Limited   bool   `json:"limited"`
	Error     string `json:"error,omitempty"`
}

const globalDriveLimit = 300

// Search each independent driver without letting an inaccessible drive mask
// the others. Keep path identity scoped to its drive and bound response size.
func (s *Server) handleGlobalSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	cat := r.URL.Query().Get("category")
	switch cat {
	case "", "all", "folder", "image", "video", "audio", "doc", "archive", "other":
	default:
		writeJSON(w, 400, map[string]string{"error": "不支持的文件分类"})
		return
	}
	if len(q) > 256 {
		writeJSON(w, 400, map[string]string{"error": "搜索词过长"})
		return
	}
	drives := s.store.ListDrives(true)
	if id := r.URL.Query().Get("driveId"); id != "" {
		filtered := make([]drivers.DriveConfig, 0, 1)
		for _, d := range drives {
			if d.ID == id {
				filtered = append(filtered, d)
			}
		}
		if len(filtered) == 0 {
			writeJSON(w, 404, map[string]string{"error": "网盘不存在"})
			return
		}
		drives = filtered
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	statuses := make([]GlobalSearchDrive, len(drives))
	groups := make([][]GlobalSearchItem, len(drives))
	jobs := make(chan int, len(drives))
	for i, d := range drives {
		statuses[i] = GlobalSearchDrive{DriveID: d.ID, DriveName: d.Name, Error: "未完成（请求超时）"}
		jobs <- i
	}
	close(jobs)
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
				if ctx.Err() != nil {
					return
				}
				d := drives[idx]
				status := &statuses[idx]
				drv, err := s.getDriver(d.ID)
				if err != nil {
					status.Error = "网盘连接不可用"
					continue
				}
				child, done := context.WithTimeout(ctx, 12*time.Second)
				entries, err := drv.Search(child, q, cat)
				done()
				if err != nil {
					status.Error = "搜索失败或超时（可能存在部分结果）"
				} else {
					status.Error = ""
				}
				sort.SliceStable(entries, func(i, j int) bool { return entries[i].ModTime.After(entries[j].ModTime) })
				if len(entries) >= globalDriveLimit {
					status.Limited = true
				}
				if len(entries) > globalDriveLimit {
					entries = entries[:globalDriveLimit]
				}
				status.Count = len(entries)
				for _, entry := range s.enrichEntries(d.ID, entries) {
					groups[idx] = append(groups[idx], GlobalSearchItem{EnrichedFileEntry: entry, DriveID: d.ID, DriveName: d.Name})
				}
			}
		}()
	}
	wg.Wait()
	items := make([]GlobalSearchItem, 0)
	for _, group := range groups {
		items = append(items, group...)
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := strings.ToLower(items[i].Name), strings.ToLower(items[j].Name)
		if a == b {
			return items[i].DriveID+items[i].Path < items[j].DriveID+items[j].Path
		}
		return a < b
	})
	writeJSON(w, 200, map[string]any{"items": items, "drives": statuses, "limitPerDrive": globalDriveLimit})
}
