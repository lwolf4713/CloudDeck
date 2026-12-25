package main

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"
)

func (s *Server) handleIndexStatus(w http.ResponseWriter, r *http.Request) {
	if !s.index.Ready() {
		writeJSON(w, 503, map[string]string{"error": "索引库不可用"})
		return
	}
	statuses, e := s.index.Status()
	if e != nil {
		autoHTTPError(w, e)
		return
	}
	folders, e := s.index.Folders()
	if e != nil {
		autoHTTPError(w, e)
		return
	}
	groups, e := s.index.Groups(r.Context(), nil)
	if e != nil {
		autoHTTPError(w, e)
		return
	}
	writeJSON(w, 200, map[string]any{"drives": statuses, "busy": s.index.Busy(), "folders": folders, "groups": groups, "pluginPresets": s.plugins.folders()})
}
func (s *Server) handleIndexBuild(w http.ResponseWriter, r *http.Request) {
	var q struct {
		DriveID        string `json:"driveId"`
		Content        bool   `json:"content"`
		ConfirmContent bool   `json:"confirmContent"`
	}
	if decodeJSON(r, &q) != nil || q.Content && !q.ConfirmContent {
		writeJSON(w, 400, map[string]string{"error": "内容索引需要明确同意在本地存储明文索引"})
		return
	}
	if e := s.index.Start(q.DriveID, q.Content); e != nil {
		autoHTTPError(w, e)
		return
	}
	writeJSON(w, 202, map[string]bool{"ok": true})
}
func (s *Server) handleIndexCancel(w http.ResponseWriter, r *http.Request) {
	if e := s.index.Cancel(); e != nil {
		autoHTTPError(w, e)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
func indexQueryFrom(r *http.Request) IndexQuery {
	v := r.URL.Query()
	return IndexQuery{Query: v.Get("q"), DriveID: v.Get("driveId"), Category: v.Get("category"), MinBytes: parseIndexInt(v.Get("minBytes")), MaxBytes: parseIndexInt(v.Get("maxBytes")), Before: v.Get("before"), After: v.Get("after"), Page: int(parseIndexInt(v.Get("page"))), Limit: int(parseIndexInt(v.Get("limit")))}
}
func (s *Server) handleIndexSearch(w http.ResponseWriter, r *http.Request) {
	ctx, c := context.WithTimeout(r.Context(), 20*time.Second)
	defer c()
	out, e := s.index.Search(ctx, indexQueryFrom(r), nil)
	if e != nil {
		autoHTTPError(w, e)
		return
	}
	writeJSON(w, 200, out)
}
func (s *Server) handleIndexFolders(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case "POST":
		var f SavedFolder
		if decodeJSON(r, &f) != nil {
			writeJSON(w, 400, map[string]string{"error": "无效文件夹"})
			return
		}
		f, e := s.index.SaveFolder(f)
		if e != nil {
			autoHTTPError(w, e)
			return
		}
		writeJSON(w, 200, f)
	case "DELETE":
		if e := s.index.DeleteFolder(r.URL.Query().Get("id")); e != nil {
			autoHTTPError(w, e)
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	default:
		writeJSON(w, 405, map[string]string{"error": "method not allowed"})
	}
}

type VersionEntry struct {
	SnapshotID string    `json:"snapshotId"`
	Index      int       `json:"index"`
	Created    time.Time `json:"created"`
	File       BackupRef `json:"file"`
	Healthy    string    `json:"healthy"`
}

func (s *Server) handleVersions(w http.ResponseWriter, r *http.Request) {
	st, _ := s.automation.State()
	drive, p := r.URL.Query().Get("driveId"), strings.ToLower(r.URL.Query().Get("q"))
	out := []VersionEntry{}
	for _, ss := range st.Snapshots {
		for i, f := range ss.Files {
			if drive != "" && f.OriginalDrive != drive {
				continue
			}
			if p != "" && !strings.Contains(strings.ToLower(f.OriginalPath), p) {
				continue
			}
			out = append(out, VersionEntry{SnapshotID: ss.ID, Index: i, Created: ss.Created, File: f, Healthy: ss.Healthy})
			if len(out) >= 2000 {
				break
			}
		}
		if len(out) >= 2000 {
			break
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	writeJSON(w, 200, map[string]any{"items": out, "limited": len(out) >= 2000})
}
