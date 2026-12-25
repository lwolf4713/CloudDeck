package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"clouddeck/drivers"
)

type AutomationRule struct {
	ID                  string    `json:"id"`
	Name                string    `json:"name"`
	Enabled             bool      `json:"enabled"`
	TriggerType         string    `json:"triggerType"` // on_upload, schedule, on_size_threshold, on_failure
	TriggerDriveID      string    `json:"triggerDriveId,omitempty"`
	TriggerPath         string    `json:"triggerPath,omitempty"`
	SizeThresholdMB     int64     `json:"sizeThresholdMB,omitempty"`
	ScheduleIntervalMin int       `json:"scheduleIntervalMin,omitempty"`
	ActionType          string    `json:"actionType"` // auto_classify, cross_copy, cross_move, run_backup, retry_failed
	TargetDriveID       string    `json:"targetDriveId,omitempty"`
	TargetPath          string    `json:"targetPath,omitempty"`
	OrganizeStrategy    string    `json:"organizeStrategy,omitempty"` // type, date, type_and_date, size
	BackupPlanID        string    `json:"backupPlanId,omitempty"`
	ConflictRule        string    `json:"conflictRule,omitempty"`
	MaxRetries          int       `json:"maxRetries,omitempty"`
	LastRunAt           time.Time `json:"lastRunAt,omitempty"`
	LastStatus          string    `json:"lastStatus,omitempty"`
	LastSummary         string    `json:"lastSummary,omitempty"`
}

type AutomationActionRecord struct {
	Kind       string `json:"kind"` // move, copy, backup, retry
	SrcDriveID string `json:"srcDriveId,omitempty"`
	SrcPath    string `json:"srcPath,omitempty"`
	DstDriveID string `json:"dstDriveId,omitempty"`
	DstPath    string `json:"dstPath,omitempty"`
	Size       int64  `json:"size,omitempty"`
	Status     string `json:"status"` // planned, done, failed, undone
	Detail     string `json:"detail,omitempty"`
}

type AutomationRun struct {
	ID         string                   `json:"id"`
	RuleID     string                   `json:"ruleId"`
	RuleName   string                   `json:"ruleName"`
	Trigger    string                   `json:"trigger"` // preview, manual, on_upload, on_size_threshold, schedule, on_failure
	DryRun     bool                     `json:"dryRun"`
	Status     string                   `json:"status"` // ok, warn, failed
	Summary    string                   `json:"summary"`
	StartedAt  time.Time                `json:"startedAt"`
	FinishedAt time.Time                `json:"finishedAt"`
	Actions    []AutomationActionRecord `json:"actions"`
	Undone     bool                     `json:"undone"`
	UndoneAt   time.Time                `json:"undoneAt,omitempty"`
}

type automationDiskState struct {
	Rules []AutomationRule `json:"rules"`
	Runs  []AutomationRun  `json:"runs"`
}

type AutomationEvent struct {
	DriveID string
	Path    string
	Size    int64
	Kind    string // "backup" or "transfer"
	RefID   string
	ErrMsg  string
}

type AutomationEngine struct {
	mu          sync.RWMutex
	dataDir     string
	path        string
	getDriver   func(string) (drivers.Driver, error)
	transfers   *TransferManager
	backups     *BackupManager
	versions    *VersionManager
	alerts      *AlertCenter
	rules       []AutomationRule
	runs        []AutomationRun
	retryCounts map[string]int
	stopOnce    sync.Once
	ctx         context.Context
	cancel      context.CancelFunc
	wg          sync.WaitGroup
}

func NewAutomationEngine(
	dataDir string,
	getDriver func(string) (drivers.Driver, error),
	transfers *TransferManager,
	backups *BackupManager,
	versions *VersionManager,
	alerts *AlertCenter,
) *AutomationEngine {
	ctx, cancel := context.WithCancel(context.Background())
	ae := &AutomationEngine{
		dataDir:     dataDir,
		path:        filepath.Join(dataDir, "automation.json"),
		getDriver:   getDriver,
		transfers:   transfers,
		backups:     backups,
		versions:    versions,
		alerts:      alerts,
		retryCounts: map[string]int{},
		ctx:         ctx,
		cancel:      cancel,
	}
	ae.load()
	ae.wg.Add(1)
	go ae.schedulerLoop()
	return ae
}

func (ae *AutomationEngine) Stop() {
	ae.stopOnce.Do(func() {
		if ae.cancel != nil {
			ae.cancel()
		}
	})
	ae.wg.Wait()
}

func (ae *AutomationEngine) load() {
	raw, err := os.ReadFile(ae.path)
	if err != nil {
		return
	}
	var st automationDiskState
	if err := json.Unmarshal(raw, &st); err == nil {
		ae.rules = st.Rules
		ae.runs = st.Runs
	}
}

func (ae *AutomationEngine) saveLocked() {
	raw, err := json.MarshalIndent(automationDiskState{
		Rules: ae.rules,
		Runs:  ae.runs,
	}, "", "  ")
	if err != nil {
		return
	}
	_ = atomicWriteFile(ae.path, raw, 0o600)
}

func (ae *AutomationEngine) schedulerLoop() {
	defer ae.wg.Done()
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ae.ctx.Done():
			return
		case <-ticker.C:
			rules := ae.ListRules()
			for _, r := range rules {
				if !r.Enabled || r.TriggerType != "schedule" || r.ScheduleIntervalMin <= 0 {
					continue
				}
				if time.Since(r.LastRunAt) >= time.Duration(r.ScheduleIntervalMin)*time.Minute {
					ae.wg.Add(1)
					go func(ruleID string) {
						defer ae.wg.Done()
						_, _ = ae.ExecuteRule(ae.ctx, ruleID, false, "schedule", nil)
					}(r.ID)
				}
			}
		}
	}
}

func (ae *AutomationEngine) ListRules() []AutomationRule {
	ae.mu.RLock()
	defer ae.mu.RUnlock()
	out := make([]AutomationRule, len(ae.rules))
	copy(out, ae.rules)
	return out
}

func (ae *AutomationEngine) ListRuns() []AutomationRun {
	ae.mu.RLock()
	defer ae.mu.RUnlock()
	out := make([]AutomationRun, len(ae.runs))
	copy(out, ae.runs)
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	return out
}

func (ae *AutomationEngine) UpsertRule(r AutomationRule) (AutomationRule, error) {
	if strings.TrimSpace(r.Name) == "" {
		return r, errors.New("rule name is required")
	}
	if r.TriggerType == "" {
		r.TriggerType = "on_upload"
	}
	if r.ActionType == "" {
		r.ActionType = "auto_classify"
	}
	if r.TriggerPath != "" {
		r.TriggerPath = cleanVPath(r.TriggerPath)
	}
	if r.TargetPath != "" {
		r.TargetPath = cleanVPath(r.TargetPath)
	}
	if r.ConflictRule == "" {
		r.ConflictRule = "rename"
	}
	if r.MaxRetries <= 0 {
		r.MaxRetries = 2
	}
	ae.mu.Lock()
	defer ae.mu.Unlock()
	if r.ID == "" {
		idHex, err := randomHexStrict(5)
		if err != nil {
			return r, err
		}
		r.ID = "rule-" + idHex
	}
	replaced := false
	for i := range ae.rules {
		if ae.rules[i].ID == r.ID {
			r.LastRunAt = ae.rules[i].LastRunAt
			r.LastStatus = ae.rules[i].LastStatus
			r.LastSummary = ae.rules[i].LastSummary
			ae.rules[i] = r
			replaced = true
			break
		}
	}
	if !replaced {
		ae.rules = append(ae.rules, r)
	}
	ae.saveLocked()
	return r, nil
}

func (ae *AutomationEngine) ToggleRule(id string, enabled bool) (AutomationRule, error) {
	ae.mu.Lock()
	defer ae.mu.Unlock()
	for i := range ae.rules {
		if ae.rules[i].ID == id {
			ae.rules[i].Enabled = enabled
			ae.saveLocked()
			return ae.rules[i], nil
		}
	}
	return AutomationRule{}, os.ErrNotExist
}

func (ae *AutomationEngine) DeleteRule(id string) error {
	ae.mu.Lock()
	defer ae.mu.Unlock()
	next := make([]AutomationRule, 0, len(ae.rules))
	for _, r := range ae.rules {
		if r.ID != id {
			next = append(next, r)
		}
	}
	ae.rules = next
	ae.saveLocked()
	return nil
}

func pathMatchesPrefix(vpath, prefix string) bool {
	if prefix == "" || prefix == "/" {
		return true
	}
	vpath = cleanVPath(vpath)
	prefix = cleanVPath(prefix)
	return vpath == prefix || strings.HasPrefix(vpath, prefix+"/")
}

// OnFileUploaded dispatches matching on_upload and on_size_threshold automation rules asynchronously.
func (ae *AutomationEngine) OnFileUploaded(driveID, vpath string, size int64) {
	vpath = cleanVPath(vpath)
	rules := ae.ListRules()
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		if r.TriggerDriveID != "" && r.TriggerDriveID != driveID {
			continue
		}
		if !pathMatchesPrefix(vpath, r.TriggerPath) {
			continue
		}
		matched := false
		if r.TriggerType == "on_upload" {
			matched = true
		} else if r.TriggerType == "on_size_threshold" && r.SizeThresholdMB > 0 && size >= r.SizeThresholdMB*1024*1024 {
			matched = true
		}
		if matched {
			ev := &AutomationEvent{DriveID: driveID, Path: vpath, Size: size}
			ae.wg.Add(1)
			go func(ruleID, trig string, e *AutomationEvent) {
				defer ae.wg.Done()
				_, _ = ae.ExecuteRule(ae.ctx, ruleID, false, trig, e)
			}(r.ID, r.TriggerType, ev)
		}
	}
}

// OnTaskFailed dispatches matching on_failure rules (with bounded retry count).
func (ae *AutomationEngine) OnTaskFailed(kind, refID, errMsg string) {
	rules := ae.ListRules()
	for _, r := range rules {
		if !r.Enabled || r.TriggerType != "on_failure" {
			continue
		}
		key := r.ID + ":" + kind + ":" + refID
		ae.mu.Lock()
		used := ae.retryCounts[key]
		maxR := r.MaxRetries
		if maxR <= 0 {
			maxR = 2
		}
		if used >= maxR {
			ae.mu.Unlock()
			continue
		}
		ae.retryCounts[key] = used + 1
		ae.mu.Unlock()

		ev := &AutomationEvent{Kind: kind, RefID: refID, ErrMsg: errMsg}
		ae.wg.Add(1)
		go func(ruleID string, e *AutomationEvent) {
			defer ae.wg.Done()
			_, _ = ae.ExecuteRule(ae.ctx, ruleID, false, "on_failure", e)
		}(r.ID, ev)
	}
}

// ExecuteRule runs a rule in either Dry-Run preview mode (zero mutations) or real execution mode.
func (ae *AutomationEngine) ExecuteRule(ctx context.Context, ruleID string, dryRun bool, trigger string, ev *AutomationEvent) (AutomationRun, error) {
	ae.mu.RLock()
	var rule AutomationRule
	found := false
	for _, r := range ae.rules {
		if r.ID == ruleID {
			rule = r
			found = true
			break
		}
	}
	ae.mu.RUnlock()
	if !found {
		return AutomationRun{}, os.ErrNotExist
	}

	runHex, _ := randomHexStrict(5)
	run := AutomationRun{
		ID:        "arun-" + runHex,
		RuleID:    rule.ID,
		RuleName:  rule.Name,
		Trigger:   trigger,
		DryRun:    dryRun,
		Status:    "ok",
		StartedAt: time.Now().UTC(),
		Actions:   []AutomationActionRecord{},
	}

	switch rule.ActionType {
	case "run_backup":
		planID := rule.BackupPlanID
		if planID == "" && ev != nil && ev.Kind == "backup" {
			planID = ev.RefID
		}
		if planID == "" {
			run.Status = "failed"
			run.Summary = "未配置目标备份计划"
		} else if dryRun {
			run.Actions = append(run.Actions, AutomationActionRecord{
				Kind: "backup", Detail: "将执行备份计划 " + planID, Status: "planned",
			})
			run.Summary = "预演：将执行 1 个备份计划"
		} else if ae.backups != nil {
			rep, err := ae.backups.RunPlan(ctx, planID)
			if err != nil || rep.Health == "failed" {
				run.Status = "failed"
				run.Summary = "自动备份执行失败"
				run.Actions = append(run.Actions, AutomationActionRecord{Kind: "backup", Status: "failed", Detail: rep.ID})
			} else {
				run.Summary = fmt.Sprintf("备份完成，SHA-256 校验通过 %d/%d", rep.FilesVerified, rep.FilesScanned)
				run.Actions = append(run.Actions, AutomationActionRecord{Kind: "backup", Status: "done", Detail: rep.ID})
			}
		}

	case "retry_failed":
		if ev != nil && ev.Kind == "backup" && ev.RefID != "" {
			if dryRun {
				run.Actions = append(run.Actions, AutomationActionRecord{Kind: "retry", Status: "planned", Detail: "将重试失败备份 " + ev.RefID})
				run.Summary = "预演：将重试失败备份"
			} else if ae.backups != nil {
				_, err := ae.backups.RunPlan(ctx, ev.RefID)
				if err != nil {
					run.Status = "failed"
					run.Summary = "重试备份失败: " + RedactSecrets(err.Error())
				} else {
					run.Summary = "已自动重试备份计划 " + ev.RefID
					run.Actions = append(run.Actions, AutomationActionRecord{Kind: "retry", Status: "done", Detail: ev.RefID})
				}
			}
		} else if ae.transfers != nil {
			active, _ := ae.transfers.List()
			retried := 0
			for _, t := range active {
				if t.Status != "failed" {
					continue
				}
				if ev != nil && ev.Kind == "transfer" && ev.RefID != "" && t.ID != ev.RefID {
					continue
				}
				if dryRun {
					run.Actions = append(run.Actions, AutomationActionRecord{Kind: "retry", Status: "planned", Detail: "将重试传输任务 " + t.FileName})
					retried++
				} else if err := ae.transfers.Retry(t.ID); err == nil {
					run.Actions = append(run.Actions, AutomationActionRecord{Kind: "retry", Status: "done", Detail: "已重试 " + t.FileName})
					retried++
				}
			}
			run.Summary = fmt.Sprintf("处理失败任务 %d 个", retried)
		}

	case "auto_classify", "cross_copy", "cross_move":
		srcDriveID := rule.TriggerDriveID
		if ev != nil && ev.DriveID != "" {
			srcDriveID = ev.DriveID
		}
		if srcDriveID == "" {
			run.Status = "failed"
			run.Summary = "未配置触发源网盘"
			break
		}
		srcDrv, err := ae.getDriver(srcDriveID)
		if err != nil {
			run.Status = "failed"
			run.Summary = "无法访问源网盘: " + RedactSecrets(err.Error())
			break
		}

		// Collect candidate files
		var candidates []drivers.FileEntry
		if ev != nil && ev.Path != "" {
			if st, serr := srcDrv.Stat(ctx, ev.Path); serr == nil && !st.IsDir {
				candidates = append(candidates, st)
			}
		} else {
			scanDir := cleanVPath(rule.TriggerPath)
			if entries, lerr := srcDrv.List(ctx, scanDir); lerr == nil {
				minBytes := rule.SizeThresholdMB * 1024 * 1024
				for _, e := range entries {
					if e.IsDir {
						continue
					}
					if rule.TriggerType == "on_size_threshold" && minBytes > 0 && e.Size < minBytes {
						continue
					}
					candidates = append(candidates, e)
				}
			}
		}

		dstDriveID := rule.TargetDriveID
		if dstDriveID == "" {
			dstDriveID = srcDriveID
		}
		dstDrv, derr := ae.getDriver(dstDriveID)
		if derr != nil {
			run.Status = "failed"
			run.Summary = "无法访问目标网盘: " + RedactSecrets(derr.Error())
			break
		}
		targetBase := cleanVPath(rule.TargetPath)
		if targetBase == "" {
			targetBase = cleanVPath(rule.TriggerPath)
		}

		doneCount, failCount := 0, 0
		for _, fe := range candidates {
			var dstPath string
			if rule.ActionType == "auto_classify" {
				folder, _ := classifyArchiveFolder(fe.Name)
				sub := folder
				if rule.OrganizeStrategy == "date" {
					sub = fe.ModTime.Format("2006/01")
				} else if rule.OrganizeStrategy == "type_and_date" {
					sub = path.Join(folder, fe.ModTime.Format("2006/01"))
				}
				dstPath = path.Join(targetBase, sub, fe.Name)
			} else {
				dstPath = path.Join(targetBase, fe.Name)
			}
			if dstDriveID == srcDriveID && dstPath == fe.Path {
				continue
			}

			actKind := "move"
			if rule.ActionType == "cross_copy" {
				actKind = "copy"
			}
			act := AutomationActionRecord{
				Kind:       actKind,
				SrcDriveID: srcDriveID,
				SrcPath:    fe.Path,
				DstDriveID: dstDriveID,
				DstPath:    dstPath,
				Size:       fe.Size,
				Status:     "planned",
			}
			if dryRun {
				run.Actions = append(run.Actions, act)
				doneCount++
				continue
			}

			parent := path.Dir(dstPath)
			if parent != "/" && parent != "." {
				_ = dstDrv.Mkdir(ctx, parent)
			}
			finalDst, skipped, existed, cerr := resolveConflictPath(ctx, dstDrv, dstPath, rule.ConflictRule)
			if cerr != nil {
				act.Status = "failed"
				act.Detail = RedactSecrets(cerr.Error())
				failCount++
			} else if skipped {
				act.Status = "skipped"
			} else {
				act.DstPath = finalDst
				if existed && rule.ConflictRule == "overwrite" && ae.versions != nil {
					_, _ = ae.versions.SnapshotFromDriver(ctx, dstDrv, dstDriveID, finalDst, "自动化规则覆盖前快照")
				}
				var execErr error
				if srcDriveID == dstDriveID && actKind == "move" {
					execErr = srcDrv.Move(ctx, fe.Path, finalDst)
				} else {
					execErr = copyBetweenDrivers(ctx, ae.dataDir, srcDrv, dstDrv, fe.Path, finalDst)
					if execErr == nil && actKind == "move" {
						// Verify destination exists & size matches before deleting source
						if st, verr := dstDrv.Stat(ctx, finalDst); verr != nil || st.Size != fe.Size {
							execErr = errors.New("destination verification failed; source preserved")
						} else {
							execErr = srcDrv.Delete(ctx, fe.Path, false)
						}
					}
				}
				if execErr != nil {
					act.Status = "failed"
					act.Detail = RedactSecrets(execErr.Error())
					failCount++
				} else {
					act.Status = "done"
					doneCount++
				}
			}
			run.Actions = append(run.Actions, act)
		}
		if failCount > 0 {
			run.Status = "warn"
		}
		if dryRun {
			run.Summary = fmt.Sprintf("预演：匹配 %d 个文件", doneCount)
		} else {
			run.Summary = fmt.Sprintf("已处理 %d 个文件（失败 %d）", doneCount, failCount)
		}
	}

	run.FinishedAt = time.Now().UTC()
	if !dryRun {
		ae.mu.Lock()
		for i := range ae.rules {
			if ae.rules[i].ID == rule.ID {
				ae.rules[i].LastRunAt = run.FinishedAt
				ae.rules[i].LastStatus = run.Status
				ae.rules[i].LastSummary = run.Summary
				break
			}
		}
		ae.runs = append([]AutomationRun{run}, ae.runs...)
		if len(ae.runs) > 100 {
			ae.runs = ae.runs[:100]
		}
		ae.saveLocked()
		ae.mu.Unlock()

		if ae.alerts != nil {
			if run.Status == "failed" {
				ae.alerts.Emit("warning", "automation", "自动化规则执行失败: "+rule.Name, run.Summary, rule.TriggerDriveID)
			}
			ae.alerts.RecordAuditStatus("automation_run", rule.Name, run.Summary, run.Status, map[string]any{
				"runId": run.ID, "trigger": trigger, "actions": len(run.Actions),
			})
		}
	}
	return run, nil
}

// UndoRun reverses file moves/copies recorded in a completed automation run.
func (ae *AutomationEngine) UndoRun(ctx context.Context, runID string) (AutomationRun, error) {
	ae.mu.RLock()
	var target AutomationRun
	found := false
	for _, r := range ae.runs {
		if r.ID == runID {
			target = r
			found = true
			break
		}
	}
	ae.mu.RUnlock()
	if !found {
		return AutomationRun{}, os.ErrNotExist
	}
	if target.Undone {
		return target, errors.New("automation run already undone")
	}
	reverted := 0
	for i := len(target.Actions) - 1; i >= 0; i-- {
		act := &target.Actions[i]
		if act.Status != "done" {
			continue
		}
		if act.Kind == "move" && act.SrcDriveID != "" && act.DstDriveID != "" {
			srcDrv, err1 := ae.getDriver(act.SrcDriveID)
			dstDrv, err2 := ae.getDriver(act.DstDriveID)
			if err1 != nil || err2 != nil {
				continue
			}
			parent := path.Dir(act.SrcPath)
			if parent != "/" && parent != "." {
				_ = srcDrv.Mkdir(ctx, parent)
			}
			var uerr error
			if act.SrcDriveID == act.DstDriveID {
				uerr = dstDrv.Move(ctx, act.DstPath, act.SrcPath)
			} else {
				uerr = copyBetweenDrivers(ctx, ae.dataDir, dstDrv, srcDrv, act.DstPath, act.SrcPath)
				if uerr == nil {
					_ = dstDrv.Delete(ctx, act.DstPath, false)
				}
			}
			if uerr == nil {
				act.Status = "undone"
				reverted++
			} else {
				act.Detail = "撤销失败: " + RedactSecrets(uerr.Error())
			}
		} else if act.Kind == "copy" && act.DstDriveID != "" && act.DstPath != "" {
			if dstDrv, err := ae.getDriver(act.DstDriveID); err == nil {
				if derr := dstDrv.Delete(ctx, act.DstPath, false); derr == nil {
					act.Status = "undone"
					reverted++
				}
			}
		}
	}
	target.Undone = true
	target.UndoneAt = time.Now().UTC()

	ae.mu.Lock()
	for i := range ae.runs {
		if ae.runs[i].ID == runID {
			ae.runs[i] = target
			break
		}
	}
	ae.saveLocked()
	ae.mu.Unlock()

	if ae.alerts != nil {
		ae.alerts.RecordAudit("automation_undo", target.RuleName, fmt.Sprintf("已撤销自动化执行，回滚 %d 项操作", reverted), map[string]any{"runId": runID})
	}
	return target, nil
}
