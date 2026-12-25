package main

import (
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

)

func writeErr(w http.ResponseWriter, code int, err error) {
	msg := "unknown error"
	if err != nil {
		msg = RedactSecrets(err.Error())
	}
	writeJSON(w, code, map[string]string{"error": msg})
}

// ---------- File Versions & Recycle Policy ----------

func (s *Server) handleVersions(w http.ResponseWriter, r *http.Request) {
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
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == "" {
		writeErr(w, http.StatusBadRequest, errString("version id is required"))
		return
	}
	ver, err := s.versions.Restore(r.Context(), s.getDriver, req.ID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.alerts.RecordAudit("version_restore", ver.DriveID+":"+ver.OriginalPath, "已恢复历史版本 "+ver.ID, map[string]any{"sha256": ver.SHA256})
	writeJSON(w, http.StatusOK, map[string]any{"restored": ver})
}

func (s *Server) handleVersionDelete(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/versions/")
	if id == "" || strings.Contains(id, "/") {
		writeErr(w, http.StatusBadRequest, errString("invalid version id"))
		return
	}
	if err := s.versions.Delete(id); err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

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
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		st := s.store.GetSettings()
		if req.RecycleRetentionDays >= 1 && req.RecycleRetentionDays <= 3650 {
			st.RecycleRetentionDays = req.RecycleRetentionDays
		}
		if req.MaxVersionsPerFile >= 1 && req.MaxVersionsPerFile <= 50 {
			st.MaxVersionsPerFile = req.MaxVersionsPerFile
		}
		if err := s.store.SaveSettings(st); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		prunedVersions, prunedTrash := 0, 0
		if req.PruneNow {
			prunedVersions = s.versions.PruneExpired(st.RecycleRetentionDays)
			prunedTrash = s.pruneExpiredTrash(r.Context(), st.RecycleRetentionDays)
		}
		s.alerts.RecordAudit("recycle_policy", "settings", fmt.Sprintf("回收站保留 %d 天，每文件保留 %d 个版本", st.RecycleRetentionDays, st.MaxVersionsPerFile), map[string]any{
			"prunedVersions": prunedVersions, "prunedTrash": prunedTrash,
		})
		writeJSON(w, http.StatusOK, map[string]any{
			"recycleRetentionDays": st.RecycleRetentionDays,
			"maxVersionsPerFile":   st.MaxVersionsPerFile,
			"prunedVersions":       prunedVersions,
			"prunedTrash":          prunedTrash,
		})
	default:
		writeErr(w, http.StatusMethodNotAllowed, errString("method not allowed"))
	}
}

func (s *Server) pruneExpiredTrash(ctx context.Context, retentionDays int) int {
	if retentionDays <= 0 {
		return 0
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -retentionDays)
	removed := 0
	for _, d := range s.store.ListDrives(true) {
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

// ---------- Smart Organizer (Preview / Execute / Undo) ----------

func (s *Server) handleSmartOrganize(w http.ResponseWriter, r *http.Request) {
	var req SmartOrganizeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if req.DriveID == "" {
		if id, err := s.resolveDefaultDriveID(""); err == nil {
			req.DriveID = id
		}
	}
	batch, err := s.organizer.Run(r.Context(), req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, batch)
}

func (s *Server) handleSmartOrganizeRuns(w http.ResponseWriter, r *http.Request) {
	runs := s.organizer.ListRuns()
	if runs == nil {
		runs = []OrganizeBatchRun{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (s *Server) handleSmartOrganizeUndo(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RunID string `json:"runId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.RunID == "" {
		writeErr(w, http.StatusBadRequest, errString("runId is required"))
		return
	}
	batch, err := s.organizer.Undo(r.Context(), req.RunID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, batch)
}

// ---------- Scheduled Backup & Integrity Reports ----------

func (s *Server) handleBackupPlans(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		plans := s.backups.ListPlans()
		reports := s.backups.ListReports()
		if plans == nil {
			plans = []BackupPlan{}
		}
		if reports == nil {
			reports = []BackupReport{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"plans": plans, "reports": reports})
	case http.MethodPost:
		var plan BackupPlan
		if err := json.NewDecoder(r.Body).Decode(&plan); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		saved, err := s.backups.UpsertPlan(plan)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		s.alerts.RecordAudit("backup_plan_save", saved.Name, "保存定时备份计划 ("+saved.Schedule+")", map[string]any{"planId": saved.ID})
		writeJSON(w, http.StatusOK, saved)
	default:
		writeErr(w, http.StatusMethodNotAllowed, errString("method not allowed"))
	}
}

func (s *Server) handleBackupPlanItem(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/backups/plans/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeErr(w, http.StatusBadRequest, errString("missing plan id"))
		return
	}
	planID := parts[0]
	if len(parts) == 2 && parts[1] == "run" && r.Method == http.MethodPost {
		rep, err := s.backups.RunPlan(r.Context(), planID)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"report": rep, "error": RedactSecrets(err.Error())})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"report": rep})
		return
	}
	if len(parts) == 1 && r.Method == http.MethodDelete {
		_ = s.backups.DeletePlan(planID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	writeErr(w, http.StatusMethodNotAllowed, errString("unsupported backup plan route"))
}

// ---------- Automation Rules Engine ----------

func (s *Server) handleAutomationRules(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		rules := s.automation.ListRules()
		runs := s.automation.ListRuns()
		if rules == nil {
			rules = []AutomationRule{}
		}
		if runs == nil {
			runs = []AutomationRun{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"rules": rules, "runs": runs})
	case http.MethodPost:
		var rule AutomationRule
		if err := json.NewDecoder(r.Body).Decode(&rule); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		saved, err := s.automation.UpsertRule(rule)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		s.alerts.RecordAudit("automation_rule_save", saved.Name, "保存自动化规则 ("+saved.TriggerType+" -> "+saved.ActionType+")", map[string]any{"ruleId": saved.ID})
		writeJSON(w, http.StatusOK, saved)
	default:
		writeErr(w, http.StatusMethodNotAllowed, errString("method not allowed"))
	}
}

func (s *Server) handleAutomationRuleItem(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/automation/rules/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeErr(w, http.StatusBadRequest, errString("missing rule id"))
		return
	}
	ruleID := parts[0]
	if len(parts) == 2 && r.Method == http.MethodPost {
		switch parts[1] {
		case "preview":
			run, err := s.automation.ExecuteRule(r.Context(), ruleID, true, "preview", nil)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
			writeJSON(w, http.StatusOK, run)
			return
		case "run":
			run, err := s.automation.ExecuteRule(r.Context(), ruleID, false, "manual", nil)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
			writeJSON(w, http.StatusOK, run)
			return
		case "toggle":
			var req struct {
				Enabled bool `json:"enabled"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
			rule, err := s.automation.ToggleRule(ruleID, req.Enabled)
			if err != nil {
				writeErr(w, http.StatusNotFound, err)
				return
			}
			writeJSON(w, http.StatusOK, rule)
			return
		}
	}
	if len(parts) == 1 && r.Method == http.MethodDelete {
		_ = s.automation.DeleteRule(ruleID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	writeErr(w, http.StatusMethodNotAllowed, errString("unsupported automation rule route"))
}

func (s *Server) handleAutomationRunItem(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/automation/runs/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 2 && parts[1] == "undo" && r.Method == http.MethodPost {
		run, err := s.automation.UndoRun(r.Context(), parts[0])
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, run)
		return
	}
	writeErr(w, http.StatusMethodNotAllowed, errString("unsupported automation run route"))
}

// ---------- Cross-Drive Duplicate Finder (v1.8 upgrade) ----------

func (s *Server) handleCrossDuplicates(w http.ResponseWriter, r *http.Request) {
	drives := s.selectTargetDrives(r.URL.Query().Get("driveIds"))
	type dupEntry struct {
		DriveID   string    `json:"driveId"`
		DriveName string    `json:"driveName"`
		Path      string    `json:"path"`
		Name      string    `json:"name"`
		Size      int64     `json:"size"`
		ModTime   time.Time `json:"modTime"`
	}
	bySize := map[int64][]dupEntry{}
	var scanned int
	for _, d := range drives {
		drv, err := s.getDriver(d.ID)
		if err != nil {
			continue
		}
		entries, err := walkDriveBounded(r.Context(), drv, "/", 8, 800)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir || e.Size == 0 {
				continue
			}
			scanned++
			bySize[e.Size] = append(bySize[e.Size], dupEntry{
				DriveID: d.ID, DriveName: d.Name, Path: e.Path, Name: e.Name, Size: e.Size, ModTime: e.ModTime,
			})
		}
	}

	type crossDupGroup struct {
		Hash        string     `json:"hash"`
		Size        int64      `json:"size"`
		Reclaimable int64      `json:"reclaimable"`
		Files       []dupEntry `json:"files"`
	}
	byHash := map[string][]dupEntry{}
	for _, list := range bySize {
		if len(list) < 2 {
			continue
		}
		for _, item := range list {
			drv, err := s.getDriver(item.DriveID)
			if err != nil {
				continue
			}
			rc, _, _, err := drv.Open(r.Context(), item.Path, 0, 0)
			if err != nil {
				continue
			}
			h := sha256.New()
			_, cerr := io.Copy(h, rc)
			_ = rc.Close()
			if cerr != nil {
				continue
			}
			sum := hex.EncodeToString(h.Sum(nil))
			byHash[sum] = append(byHash[sum], item)
		}
	}
	var groups []crossDupGroup
	var totalReclaim int64
	for sum, files := range byHash {
		if len(files) < 2 {
			continue
		}
		sort.Slice(files, func(i, j int) bool { return files[i].ModTime.After(files[j].ModTime) })
		reclaim := files[0].Size * int64(len(files)-1)
		totalReclaim += reclaim
		groups = append(groups, crossDupGroup{
			Hash: sum[:16], Size: files[0].Size, Reclaimable: reclaim, Files: files,
		})
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].Reclaimable > groups[j].Reclaimable })
	if groups == nil {
		groups = []crossDupGroup{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"scanned":          scanned,
		"groupCount":       len(groups),
		"reclaimableBytes": totalReclaim,
		"groups":           groups,
	})
}

// ---------- Alerts & Audit Log Center ----------

func (s *Server) handleAlerts(w http.ResponseWriter, r *http.Request) {
	sev := r.URL.Query().Get("severity")
	cat := r.URL.Query().Get("category")
	unres := r.URL.Query().Get("unresolved") == "1"
	list := s.alerts.ListAlerts(sev, cat, unres)
	if list == nil {
		list = []AlertItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"summary": s.alerts.Summary(),
		"alerts":  list,
	})
}

func (s *Server) handleAlertResolve(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID  string `json:"id"`
		All bool   `json:"all"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if req.All {
		n := s.alerts.ResolveAll()
		writeJSON(w, http.StatusOK, map[string]any{"resolved": n, "summary": s.alerts.Summary()})
		return
	}
	if err := s.alerts.ResolveAlert(req.ID); err != nil {
		writeErr(w, http.StatusNotFound, err)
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
	format := strings.ToLower(r.URL.Query().Get("format"))
	entries := s.alerts.ListAudit(q, action, limit)
	if entries == nil {
		entries = []AuditLogEntry{}
	}
	if format == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="clouddeck-audit.csv"`)
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"Time", "Action", "Target", "Status", "Summary", "Details"})
		for _, e := range entries {
			_ = cw.Write([]string{e.CreatedAt.Format(time.RFC3339), e.Action, e.Target, e.Status, e.Summary, e.Details})
		}
		cw.Flush()
		return
	}
	if format == "json" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="clouddeck-audit.json"`)
		_ = json.NewEncoder(w).Encode(entries)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"logs": entries, "total": len(entries)})
}
