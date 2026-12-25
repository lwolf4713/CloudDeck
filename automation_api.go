package main

import (
	"clouddeck/drivers"
	"context"
	"errors"
	"net/http"
	"path"
	"strings"
	"time"
)

func (s *Server) handleAutoState(w http.ResponseWriter, r *http.Request) {
	st, bad := s.automation.State()
	writeJSON(w, 200, map[string]any{"state": st, "storageError": bad})
}
func (s *Server) handleAutoRules(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case "POST":
		var rule AutoRule
		if decodeJSON(r, &rule) != nil {
			writeJSON(w, 400, map[string]string{"error": "无效规则"})
			return
		}
		x, e := s.automation.SaveRule(rule)
		if e != nil {
			autoHTTPError(w, e)
			return
		}
		writeJSON(w, 200, x)
	case "DELETE":
		if e := s.automation.DeleteRule(r.URL.Query().Get("id")); e != nil {
			autoHTTPError(w, e)
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	default:
		writeJSON(w, 405, map[string]string{"error": "method not allowed"})
	}
}
func autoHTTPError(w http.ResponseWriter, e error) {
	code := 400
	if errors.Is(e, drivers.ErrNotFound) {
		code = 404
	}
	writeJSON(w, code, map[string]string{"error": redactError(e)})
}

type autoRunRequest struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

func (s *Server) handleAutoPreview(w http.ResponseWriter, r *http.Request) {
	var q autoRunRequest
	if decodeJSON(r, &q) != nil {
		writeJSON(w, 400, map[string]string{"error": "无效请求"})
		return
	}
	p, e := s.automation.Preview(r.Context(), q.ID)
	if e != nil {
		autoHTTPError(w, e)
		return
	}
	writeJSON(w, 200, p)
}
func (s *Server) handleAutoRun(w http.ResponseWriter, r *http.Request) {
	var q autoRunRequest
	if decodeJSON(r, &q) != nil {
		writeJSON(w, 400, map[string]string{"error": "无效请求"})
		return
	}
	if e := s.automation.Start(q.ID, q.Token); e != nil {
		autoHTTPError(w, e)
		return
	}
	writeJSON(w, 202, map[string]bool{"ok": true})
}
func (s *Server) handleAutoCancel(w http.ResponseWriter, r *http.Request) {
	var q autoRunRequest
	if decodeJSON(r, &q) != nil {
		writeJSON(w, 400, map[string]string{"error": "无效请求"})
		return
	}
	if e := s.automation.Cancel(q.ID); e != nil {
		autoHTTPError(w, e)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

type DuplicateCleanup struct {
	RuleID     string `json:"ruleId"`
	Token      string `json:"token"`
	SHA256     string `json:"sha256"`
	KeepDrive  string `json:"keepDrive"`
	KeepPath   string `json:"keepPath"`
	TrashDrive string `json:"trashDrive"`
	TrashPath  string `json:"trashPath"`
	Confirm    bool   `json:"confirm"`
}

func (a *AutoEngine) CleanupDuplicate(ctx context.Context, q DuplicateCleanup) error {
	a.cleanupMu.Lock()
	defer a.cleanupMu.Unlock()
	if !q.Confirm {
		return errors.New("必须确认移入回收站")
	}
	a.mu.Lock()
	p, ok := a.previews[q.Token]
	r, exists := a.findLocked(q.RuleID)
	if !ok || !exists || r.Kind != "duplicates" || p.RuleID != r.ID || p.Revision != r.Revision || time.Now().After(p.Expires) {
		a.mu.Unlock()
		return errors.New("请重新生成查重预演")
	}
	var keep, trash *AutoFile
	for _, g := range p.Duplicates {
		if g.SHA256 == q.SHA256 {
			for i := range g.Files {
				f := g.Files[i]
				if f.Drive == q.KeepDrive && f.Path == q.KeepPath {
					keep = &f
				}
				if f.Drive == q.TrashDrive && f.Path == q.TrashPath {
					trash = &f
				}
			}
		}
	}
	if keep == nil || trash == nil || !a.disjoint(keep.Drive, keep.Path, trash.Drive, trash.Path) {
		a.mu.Unlock()
		return errors.New("候选不匹配或重复位置不独立")
	}
	// Consume the preview, so a cleanup cannot replay against stale candidates.
	delete(a.previews, q.Token)
	a.mu.Unlock()
	src, e := a.getDriver(keep.Drive)
	if e != nil {
		return errors.New("保留网盘不可用")
	}
	dst, e := a.getDriver(trash.Drive)
	if e != nil || dst.Type() != "local" {
		return errors.New("仅本地文件支持安全回收")
	}
	h, e := hashFull(ctx, src, keep.Path)
	if e != nil || h.SHA256 != q.SHA256 || h.Size != keep.Size {
		return errors.New("保留文件已变化，已终止")
	}
	h, e = hashFull(ctx, dst, trash.Path)
	if e != nil || h.SHA256 != q.SHA256 || h.Size != trash.Size {
		return errors.New("候选文件已变化，已终止")
	}
	st, e := dst.Stat(ctx, trash.Path)
	if e != nil || st.IsDir || st.Size != trash.Size || (!trash.Modified.IsZero() && !st.ModTime.Equal(trash.Modified)) {
		return errors.New("候选属性已变化，已终止")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Journal intent before the one recoverable deletion. Crash => interrupted.
	a.mu.Lock()
	id, e := randomHexStrict(12)
	if e != nil {
		a.mu.Unlock()
		return e
	}
	j := AutoJob{ID: id, RuleID: r.ID, RuleName: r.Name, Kind: "cleanup", Revision: r.Revision, Status: "running", Started: time.Now().UTC(), Actions: []AutoAction{{Source: *trash, TargetDrive: keep.Drive, TargetPath: keep.Path, Kind: "trash-duplicate"}}}
	old := a.state.Jobs
	a.state.Jobs = append([]AutoJob{j}, old...)
	if len(a.state.Jobs) > autoJobLimit {
		a.state.Jobs = a.state.Jobs[:autoJobLimit]
	}
	if e = a.saveLocked(); e != nil {
		a.state.Jobs = old
		a.mu.Unlock()
		return e
	}
	a.mu.Unlock()
	e = dst.Delete(ctx, trash.Path, false)
	j.Status = "completed"
	j.Actions[0].Result = "移入回收站"
	if e != nil {
		j.Status = "failed"
		j.Error = "回收操作失败"
		j.Actions[0].Result = "请检查回收站与源文件"
	}
	a.mu.Lock()
	j.Ended = time.Now().UTC()
	for i := range a.state.Jobs {
		if a.state.Jobs[i].ID == j.ID {
			a.state.Jobs[i] = j
			break
		}
	}
	if a.saveLocked() != nil {
		a.stateError = true
	}
	a.mu.Unlock()
	if e != nil {
		return errors.New("回收操作失败，请检查回收站")
	}
	return nil
}
func (s *Server) handleAutoCleanup(w http.ResponseWriter, r *http.Request) {
	var q DuplicateCleanup
	if decodeJSON(r, &q) != nil {
		writeJSON(w, 400, map[string]string{"error": "无效请求"})
		return
	}
	if e := s.automation.CleanupDuplicate(r.Context(), q); e != nil {
		autoHTTPError(w, e)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
func (a *AutoEngine) Snapshot(id string) (BackupSnapshot, bool) {
	st, _ := a.State()
	for _, ss := range st.Snapshots {
		if ss.ID == id {
			return ss, true
		}
	}
	return BackupSnapshot{}, false
}
func (a *AutoEngine) VerifySnapshot(ctx context.Context, id string) (BackupSnapshot, error) {
	ss, ok := a.Snapshot(id)
	if !ok {
		return ss, drivers.ErrNotFound
	}
	ss.Healthy = "verified"
	ss.CheckedAt = time.Now().UTC()
	seen := map[string]bool{}
	for _, ref := range ss.Files {
		if ctx.Err() != nil {
			return ss, ctx.Err()
		}
		key := ref.TargetDrive + "\x00" + ref.ObjectPath
		if seen[key] {
			continue
		}
		seen[key] = true
		drv, e := a.getDriver(ref.TargetDrive)
		if e != nil {
			ss.Healthy = "unavailable"
			break
		}
		h, e := hashFull(ctx, drv, ref.ObjectPath)
		if e != nil {
			ss.Healthy = "unavailable"
			break
		}
		if h.Size != ref.Size || h.SHA256 != ref.SHA256 {
			ss.Healthy = "corrupt"
			break
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, x := range a.state.Snapshots {
		if x.ID == id {
			old := x
			a.state.Snapshots[i] = ss
			if e := a.saveLocked(); e != nil {
				a.state.Snapshots[i] = old
				return ss, e
			}
			return ss, nil
		}
	}
	return ss, drivers.ErrNotFound
}

type restoreRequest struct {
	SnapshotID  string `json:"snapshotId"`
	Index       int    `json:"index"`
	TargetDrive string `json:"targetDrive"`
	TargetPath  string `json:"targetPath"`
}

func (a *AutoEngine) Restore(ctx context.Context, q restoreRequest) error {
	ss, ok := a.Snapshot(q.SnapshotID)
	if !ok || q.Index < 0 || q.Index >= len(ss.Files) {
		return drivers.ErrNotFound
	}
	f := ss.Files[q.Index]
	p, e := drivers.CleanRemotePath(q.TargetPath)
	if e != nil || p == "/" || reservedAuto(p) || strings.HasSuffix(q.TargetPath, "/") || q.TargetDrive == "" {
		return errors.New("请输入新的恢复文件路径")
	}
	if !a.disjoint(f.TargetDrive, f.ObjectPath, q.TargetDrive, p) {
		return errors.New("恢复目标与备份对象重叠")
	}
	x := AutoAction{Source: AutoFile{Drive: f.TargetDrive, Path: f.ObjectPath, Size: f.Size, SHA256: f.SHA256}, TargetDrive: q.TargetDrive, TargetPath: p, Kind: "restore"}
	if e = a.verifiedCopy(ctx, x); e != nil {
		return errors.New("恢复失败：目标已存在且不同、权限不足或备份校验失败")
	}
	return nil
}
func (s *Server) handleAutoVerify(w http.ResponseWriter, r *http.Request) {
	var q struct {
		ID string `json:"id"`
	}
	if decodeJSON(r, &q) != nil {
		writeJSON(w, 400, map[string]string{"error": "无效请求"})
		return
	}
	ss, e := s.automation.VerifySnapshot(r.Context(), q.ID)
	if e != nil {
		autoHTTPError(w, e)
		return
	}
	writeJSON(w, 200, ss)
}
func (s *Server) handleAutoRestore(w http.ResponseWriter, r *http.Request) {
	var q restoreRequest
	if decodeJSON(r, &q) != nil {
		writeJSON(w, 400, map[string]string{"error": "无效请求"})
		return
	}
	if path.Base(q.TargetPath) == "." {
		writeJSON(w, 400, map[string]string{"error": "请输入文件名"})
		return
	}
	if e := s.automation.Restore(r.Context(), q); e != nil {
		autoHTTPError(w, e)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
func (s *Server) handleAutoRemoveSnapshot(w http.ResponseWriter, r *http.Request) {
	var q struct {
		ID      string `json:"id"`
		Confirm bool   `json:"confirm"`
	}
	if decodeJSON(r, &q) != nil || !q.Confirm {
		writeJSON(w, 400, map[string]string{"error": "需要明确确认"})
		return
	}
	a := s.automation
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, ss := range a.state.Snapshots {
		if ss.ID == q.ID {
			old := append([]BackupSnapshot(nil), a.state.Snapshots...)
			a.state.Snapshots = append(a.state.Snapshots[:i], a.state.Snapshots[i+1:]...)
			if e := a.saveLocked(); e != nil {
				a.state.Snapshots = old
				autoHTTPError(w, e)
				return
			}
			writeJSON(w, 200, map[string]bool{"ok": true})
			return
		}
	}
	autoHTTPError(w, drivers.ErrNotFound)
}
