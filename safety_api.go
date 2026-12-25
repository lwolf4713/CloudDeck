package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// statusRecorder captures the response status for audit recording.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	if sr.status == 0 {
		sr.status = code
	}
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Write(b []byte) (int, error) {
	if sr.status == 0 {
		sr.status = http.StatusOK
	}
	return sr.ResponseWriter.Write(b)
}

func (sr *statusRecorder) Flush() {
	if f, ok := sr.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (sr *statusRecorder) Unwrap() http.ResponseWriter { return sr.ResponseWriter }

var auditSkipPaths = map[string]bool{
	"/api/alerts/resolve": true,
}

// auditMutation records authenticated state-changing local API calls (never GET/HEAD),
// with secrets scrubbed from the recorded target. Failed calls raise an alert.
func (s *Server) auditMutation(w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
	if s.alerts == nil || r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions || auditSkipPaths[r.URL.Path] {
		next(w, r)
		return
	}
	sr := &statusRecorder{ResponseWriter: w}
	next(sr, r)
	status := sr.status
	if status == 0 {
		status = http.StatusOK
	}
	target := r.URL.Path
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	result, level := "ok", "ok"
	if status >= 500 {
		result, level = "error", "error"
	} else if status >= 400 {
		result, level = "warn", "warn"
	}
	s.alerts.RecordAuditStatus("api_"+strings.ToLower(r.Method), target, fmt.Sprintf("%s %s -> HTTP %d", r.Method, r.URL.Path, status), level, map[string]any{"status": status, "result": result})
	if status >= 400 && !strings.HasPrefix(r.URL.Path, "/api/alerts") {
		sev := "warning"
		if status >= 500 {
			sev = "critical"
		}
		s.alerts.Emit(sev, "api", fmt.Sprintf("操作失败: %s %s", r.Method, r.URL.Path), fmt.Sprintf("HTTP %d", status), "")
	}
}

// ---------- File versions (pre-overwrite snapshots) ----------

func (s *Server) handleVersionList(w http.ResponseWriter, r *http.Request) {
	driveID := strings.TrimSpace(r.URL.Query().Get("driveId"))
	vpath := strings.TrimSpace(r.URL.Query().Get("path"))
	list := s.versions.List(driveID, vpath)
	if list == nil {
		list = []FileVersion{}
	}
	st := s.store.GetSettings()
	writeJSON(w, http.StatusOK, map[string]any{
		"versions":             list,
		"maxVersionsPerFile":   st.MaxVersionsPerFile,
		"recycleRetentionDays": st.RecycleRetentionDays,
	})
}

func (s *Server) handleVersionRestore(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.ID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "version id is required"})
		return
	}
	ver, err := s.versions.Restore(r.Context(), s.getDriver, req.ID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"restored": ver})
}

func (s *Server) handleVersionDelete(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/versions/")
	if id == "" || strings.Contains(id, "/") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid version id"})
		return
	}
	if err := s.versions.Delete(id); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "version not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------- Recycle-bin / version retention policy ----------

func (s *Server) handleRecyclePolicy(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		st := s.store.GetSettings()
		writeJSON(w, http.StatusOK, map[string]any{
			"recycleRetentionDays": st.RecycleRetentionDays,
			"maxVersionsPerFile":   st.MaxVersionsPerFile,
		})
	case http.MethodPost:
		var req struct {
			RecycleRetentionDays int  `json:"recycleRetentionDays"`
			MaxVersionsPerFile   int  `json:"maxVersionsPerFile"`
			PruneNow             bool `json:"pruneNow"`
		}
		if err := decodeJSON(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效请求"})
			return
		}
		if req.RecycleRetentionDays != 0 && (req.RecycleRetentionDays < 1 || req.RecycleRetentionDays > 3650) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "recycleRetentionDays must be between 1 and 3650"})
			return
		}
		if req.MaxVersionsPerFile != 0 && (req.MaxVersionsPerFile < 1 || req.MaxVersionsPerFile > 50) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "maxVersionsPerFile must be between 1 and 50"})
			return
		}
		st := s.store.GetSettings()
		if req.RecycleRetentionDays > 0 {
			st.RecycleRetentionDays = req.RecycleRetentionDays
		}
		if req.MaxVersionsPerFile > 0 {
			st.MaxVersionsPerFile = req.MaxVersionsPerFile
		}
		if err := s.store.SaveSettings(st); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": redactError(err)})
			return
		}
		st = s.store.GetSettings()
		prunedVersions, prunedTrash := 0, 0
		if req.PruneNow {
			prunedVersions = s.versions.PruneExpired(st.RecycleRetentionDays)
			prunedTrash = s.pruneExpiredTrash(r.Context(), st.RecycleRetentionDays)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"recycleRetentionDays": st.RecycleRetentionDays,
			"maxVersionsPerFile":   st.MaxVersionsPerFile,
			"prunedVersions":       prunedVersions,
			"prunedTrash":          prunedTrash,
		})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

// pruneExpiredTrash permanently removes local recycle-bin items older than retentionDays.
// It only runs on explicit user request (pruneNow) and only touches CloudDeck's own trash.
func (s *Server) pruneExpiredTrash(ctx context.Context, retentionDays int) int {
	if retentionDays <= 0 {
		return 0
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -retentionDays)
	removed := 0
	for _, d := range s.store.ListDrives(true) {
		if d.Type != "local" {
			continue
		}
		drv, err := s.getDriver(d.ID)
		if err != nil {
			continue
		}
		items, err := drv.ListTrash(ctx)
		if err != nil {
			continue
		}
		for _, it := range items {
			if !it.DeletedAt.IsZero() && it.DeletedAt.Before(cutoff) {
				if err := drv.DeleteTrash(ctx, it.ID); err == nil {
					removed++
				}
			}
		}
	}
	return removed
}

// ---------- Alerts & audit logs ----------

func (s *Server) handleAlerts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	unres := q.Get("unresolved") == "1" || q.Get("unresolved") == "true"
	list := s.alerts.ListAlerts(q.Get("severity"), q.Get("category"), unres)
	if list == nil {
		list = []AlertItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"summary": s.alerts.Summary(), "alerts": list})
}

func (s *Server) handleAlertResolve(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID  string `json:"id"`
		All bool   `json:"all"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效请求"})
		return
	}
	if req.All {
		n := s.alerts.ResolveAll()
		writeJSON(w, http.StatusOK, map[string]any{"resolved": n, "summary": s.alerts.Summary()})
		return
	}
	if err := s.alerts.ResolveAlert(req.ID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "alert not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "summary": s.alerts.Summary()})
}

func (s *Server) handleAuditLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	action := r.URL.Query().Get("action")
	limit := 200
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	entries := s.alerts.ListAudit(q, action, limit)
	if entries == nil {
		entries = []AuditLogEntry{}
	}
	switch strings.ToLower(r.URL.Query().Get("format")) {
	case "csv":
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="clouddeck-audit.csv"`)
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"Time", "Action", "Target", "Status", "Summary", "Details"})
		for _, e := range entries {
			_ = cw.Write([]string{csvSafe(e.CreatedAt.Format(time.RFC3339)), csvSafe(e.Action), csvSafe(e.Target), csvSafe(e.Status), csvSafe(e.Summary), csvSafe(e.Details)})
		}
		cw.Flush()
	case "json":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="clouddeck-audit.json"`)
		_ = json.NewEncoder(w).Encode(entries)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"logs": entries, "total": len(entries)})
	}
}

// csvSafe prevents spreadsheet formula injection in exported audit logs.
func csvSafe(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}
	return v
}
