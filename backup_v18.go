package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"clouddeck/drivers"
)

type BackupPlan struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	SrcDriveID     string    `json:"srcDriveId"`
	SrcPath        string    `json:"srcPath"`
	DstDriveID     string    `json:"dstDriveId"`
	DstPath        string    `json:"dstPath"`
	Schedule       string    `json:"schedule"` // manual, daily, weekly, monthly
	RetentionCount int       `json:"retentionCount"`
	Enabled        bool      `json:"enabled"`
	AutoRetry      bool      `json:"autoRetry"`
	LastRunAt      time.Time `json:"lastRunAt,omitempty"`
	LastStatus     string    `json:"lastStatus,omitempty"` // healthy, warning, failed
}

type BackupReport struct {
	ID                 string    `json:"id"`
	PlanID             string    `json:"planId"`
	PlanName           string    `json:"planName"`
	BackupRoot         string    `json:"backupRoot"`
	StartedAt          time.Time `json:"startedAt"`
	FinishedAt         time.Time `json:"finishedAt"`
	DurationMs         int64     `json:"durationMs"`
	FilesScanned       int       `json:"filesScanned"`
	FilesCopied        int       `json:"filesCopied"`
	FilesVerified      int       `json:"filesVerified"`
	ChecksumMismatches int       `json:"checksumMismatches"`
	Errors             int       `json:"errors"`
	TotalBytes         int64     `json:"totalBytes"`
	Health             string    `json:"health"` // healthy, warning, failed
	Logs               []string  `json:"logs"`
}

type backupDiskState struct {
	Plans   []BackupPlan   `json:"plans"`
	Reports []BackupReport `json:"reports"`
}

type BackupManager struct {
	mu        sync.RWMutex
	dataDir   string
	path      string
	getDriver func(string) (drivers.Driver, error)
	alerts    *AlertCenter
	onFailure func(planID, errMsg string)
	plans     []BackupPlan
	reports   []BackupReport
	running   map[string]bool
	stopOnce  sync.Once
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
}

func NewBackupManager(dataDir string, getDriver func(string) (drivers.Driver, error), alerts *AlertCenter) *BackupManager {
	ctx, cancel := context.WithCancel(context.Background())
	bm := &BackupManager{
		dataDir:   dataDir,
		path:      filepath.Join(dataDir, "backups.json"),
		getDriver: getDriver,
		alerts:    alerts,
		running:   map[string]bool{},
		ctx:       ctx,
		cancel:    cancel,
	}
	bm.load()
	bm.wg.Add(1)
	go bm.schedulerLoop()
	return bm
}

func (bm *BackupManager) SetFailureHook(fn func(planID, errMsg string)) {
	bm.mu.Lock()
	bm.onFailure = fn
	bm.mu.Unlock()
}

func (bm *BackupManager) Stop() {
	bm.stopOnce.Do(func() {
		if bm.cancel != nil {
			bm.cancel()
		}
	})
	bm.wg.Wait()
}

func (bm *BackupManager) load() {
	raw, err := os.ReadFile(bm.path)
	if err != nil {
		return
	}
	var st backupDiskState
	if err := json.Unmarshal(raw, &st); err == nil {
		bm.plans = st.Plans
		bm.reports = st.Reports
	}
}

func (bm *BackupManager) saveLocked() {
	raw, err := json.MarshalIndent(backupDiskState{
		Plans:   bm.plans,
		Reports: bm.reports,
	}, "", "  ")
	if err != nil {
		return
	}
	_ = atomicWriteFile(bm.path, raw, 0o600)
}

func scheduleInterval(sched string) time.Duration {
	switch sched {
	case "daily":
		return 24 * time.Hour
	case "weekly":
		return 7 * 24 * time.Hour
	case "monthly":
		return 30 * 24 * time.Hour
	default:
		return 0
	}
}

func (bm *BackupManager) schedulerLoop() {
	defer bm.wg.Done()
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-bm.ctx.Done():
			return
		case <-ticker.C:
			plans := bm.ListPlans()
			for _, p := range plans {
				if !p.Enabled {
					continue
				}
				iv := scheduleInterval(p.Schedule)
				if iv > 0 && time.Since(p.LastRunAt) >= iv {
					bm.wg.Add(1)
					go func(planID string) {
						defer bm.wg.Done()
						_, _ = bm.RunPlan(bm.ctx, planID)
					}(p.ID)
				}
			}
		}
	}
}

func (bm *BackupManager) ListPlans() []BackupPlan {
	bm.mu.RLock()
	defer bm.mu.RUnlock()
	out := make([]BackupPlan, len(bm.plans))
	copy(out, bm.plans)
	return out
}

func (bm *BackupManager) ListReports() []BackupReport {
	bm.mu.RLock()
	defer bm.mu.RUnlock()
	out := make([]BackupReport, len(bm.reports))
	copy(out, bm.reports)
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	return out
}

func (bm *BackupManager) UpsertPlan(p BackupPlan) (BackupPlan, error) {
	if strings.TrimSpace(p.Name) == "" {
		return p, errors.New("backup plan name is required")
	}
	if p.SrcDriveID == "" || p.DstDriveID == "" {
		return p, errors.New("srcDriveId and dstDriveId are required")
	}
	p.SrcPath = cleanVPath(p.SrcPath)
	p.DstPath = cleanVPath(p.DstPath)
	if p.Schedule == "" {
		p.Schedule = "daily"
	}
	if p.RetentionCount < 1 {
		p.RetentionCount = 5
	}
	bm.mu.Lock()
	defer bm.mu.Unlock()
	if p.ID == "" {
		idHex, err := randomHexStrict(5)
		if err != nil {
			return p, err
		}
		p.ID = "bkp-" + idHex
	}
	replaced := false
	for i := range bm.plans {
		if bm.plans[i].ID == p.ID {
			p.LastRunAt = bm.plans[i].LastRunAt
			p.LastStatus = bm.plans[i].LastStatus
			bm.plans[i] = p
			replaced = true
			break
		}
	}
	if !replaced {
		bm.plans = append(bm.plans, p)
	}
	bm.saveLocked()
	return p, nil
}

func (bm *BackupManager) DeletePlan(id string) error {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	next := make([]BackupPlan, 0, len(bm.plans))
	for _, p := range bm.plans {
		if p.ID != id {
			next = append(next, p)
		}
	}
	bm.plans = next
	bm.saveLocked()
	return nil
}

func sanitizeBackupFolderName(name string) string {
	name = strings.TrimSpace(name)
	replacer := strings.NewReplacer("/", "_", "\\", "_", ":", "_", "*", "_", "?", "_", "\"", "_", "<", "_", ">", "_", "|", "_")
	out := replacer.Replace(name)
	if out == "" {
		out = "backup"
	}
	return out
}

func sha256DriverFile(ctx context.Context, drv drivers.Driver, vpath string) (string, int64, error) {
	rc, _, _, err := drv.Open(ctx, vpath, 0, 0)
	if err != nil {
		return "", 0, err
	}
	defer rc.Close()
	h := sha256.New()
	n, err := io.Copy(h, rc)
	if err != nil {
		return "", n, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// RunPlan executes a backup plan, computes SHA-256 on source & destination for every file,
// persists a BackupReport, enforces retention count, and emits alerts on any failure/mismatch.
func (bm *BackupManager) RunPlan(ctx context.Context, planID string) (BackupReport, error) {
	bm.mu.Lock()
	var plan BackupPlan
	found := false
	for _, p := range bm.plans {
		if p.ID == planID {
			plan = p
			found = true
			break
		}
	}
	if !found {
		bm.mu.Unlock()
		return BackupReport{}, os.ErrNotExist
	}
	if bm.running[planID] {
		bm.mu.Unlock()
		return BackupReport{}, errors.New("backup plan is already running")
	}
	bm.running[planID] = true
	failHook := bm.onFailure
	bm.mu.Unlock()
	defer func() {
		bm.mu.Lock()
		delete(bm.running, planID)
		bm.mu.Unlock()
	}()

	started := time.Now().UTC()
	repID, _ := randomHexStrict(5)
	backupRoot := path.Join(plan.DstPath, fmt.Sprintf("%s-%s", sanitizeBackupFolderName(plan.Name), started.Format("20060102-150405")))
	rep := BackupReport{
		ID:         "brep-" + repID,
		PlanID:     plan.ID,
		PlanName:   plan.Name,
		BackupRoot: backupRoot,
		StartedAt:  started,
		Health:     "healthy",
		Logs:       []string{},
	}
	logf := func(format string, args ...any) {
		rep.Logs = append(rep.Logs, fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), RedactSecrets(fmt.Sprintf(format, args...))))
	}

	srcDrv, err := bm.getDriver(plan.SrcDriveID)
	if err != nil {
		rep.Errors++
		rep.Health = "failed"
		logf("无法打开源网盘: %v", err)
		bm.finalizeReport(plan, rep, failHook)
		return rep, err
	}
	dstDrv, err := bm.getDriver(plan.DstDriveID)
	if err != nil {
		rep.Errors++
		rep.Health = "failed"
		logf("无法打开目标网盘: %v", err)
		bm.finalizeReport(plan, rep, failHook)
		return rep, err
	}

	srcFiles := map[string]drivers.FileEntry{}
	if err := walkRemoteSafe(ctx, srcDrv, plan.SrcPath, plan.SrcPath, 0, map[string]struct{}{}, srcFiles); err != nil {
		rep.Errors++
		rep.Health = "failed"
		logf("源目录扫描失败: %v", err)
		bm.finalizeReport(plan, rep, failHook)
		return rep, err
	}
	rep.FilesScanned = len(srcFiles)
	_ = dstDrv.Mkdir(ctx, backupRoot)

	stageDir := filepath.Join(bm.dataDir, "tmp-backup")
	_ = os.MkdirAll(stageDir, 0o700)

	for rel, fe := range srcFiles {
		if ctx.Err() != nil {
			rep.Errors++
			logf("备份被取消: %v", ctx.Err())
			break
		}
		dstFile := path.Join(backupRoot, rel)
		parent := path.Dir(dstFile)
		if parent != "/" && parent != "." {
			_ = dstDrv.Mkdir(ctx, parent)
		}

		tmp, terr := os.CreateTemp(stageDir, "bkp-*.tmp")
		if terr != nil {
			rep.Errors++
			logf("创建临时文件失败 %s: %v", rel, terr)
			continue
		}
		tmpName := tmp.Name()
		rc, _, _, oerr := srcDrv.Open(ctx, fe.Path, 0, 0)
		if oerr != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
			rep.Errors++
			logf("读取源文件失败 %s: %v", rel, oerr)
			continue
		}
		srcHash := sha256.New()
		n, cerr := io.Copy(io.MultiWriter(tmp, srcHash), rc)
		_ = rc.Close()
		closeErr := tmp.Close()
		if cerr != nil || closeErr != nil {
			_ = os.Remove(tmpName)
			rep.Errors++
			logf("读取流失败 %s: %v/%v", rel, cerr, closeErr)
			continue
		}
		srcSum := hex.EncodeToString(srcHash.Sum(nil))

		uf, uoerr := os.Open(tmpName)
		if uoerr != nil {
			_ = os.Remove(tmpName)
			rep.Errors++
			continue
		}
		uerr := dstDrv.Upload(ctx, dstFile, uf, n)
		_ = uf.Close()
		_ = os.Remove(tmpName)
		if uerr != nil {
			rep.Errors++
			logf("写入备份目标失败 %s: %v", rel, uerr)
			continue
		}
		rep.FilesCopied++
		rep.TotalBytes += n

		// Integrity Check: re-read destination and verify SHA-256 matches source
		dstSum, dstN, verr := sha256DriverFile(ctx, dstDrv, dstFile)
		if verr != nil {
			rep.Errors++
			logf("完整性校验读取失败 %s: %v", rel, verr)
			continue
		}
		if dstSum != srcSum || dstN != n {
			rep.ChecksumMismatches++
			logf("SHA-256 校验不一致 %s (src=%s dst=%s)", rel, srcSum[:12], dstSum[:12])
		} else {
			rep.FilesVerified++
		}
	}

	if rep.ChecksumMismatches > 0 || (rep.FilesScanned > 0 && rep.FilesCopied == 0 && rep.Errors > 0) {
		rep.Health = "failed"
	} else if rep.Errors > 0 {
		rep.Health = "warning"
	} else {
		rep.Health = "healthy"
	}
	logf("备份完成: 扫描 %d，复制 %d，SHA-256 校验通过 %d，不一致 %d，错误 %d",
		rep.FilesScanned, rep.FilesCopied, rep.FilesVerified, rep.ChecksumMismatches, rep.Errors)

	// Retention pruning: keep only the newest RetentionCount backup snapshots for this plan
	if rep.Health == "healthy" && plan.RetentionCount > 0 {
		bm.pruneOldBackups(ctx, dstDrv, plan)
	}

	bm.finalizeReport(plan, rep, failHook)
	return rep, nil
}

func (bm *BackupManager) pruneOldBackups(ctx context.Context, dstDrv drivers.Driver, plan BackupPlan) {
	entries, err := dstDrv.List(ctx, plan.DstPath)
	if err != nil {
		return
	}
	prefix := sanitizeBackupFolderName(plan.Name) + "-"
	var dirs []drivers.FileEntry
	for _, e := range entries {
		if e.IsDir && strings.HasPrefix(e.Name, prefix) {
			dirs = append(dirs, e)
		}
	}
	if len(dirs) <= plan.RetentionCount {
		return
	}
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].Name > dirs[j].Name })
	for _, old := range dirs[plan.RetentionCount:] {
		_ = dstDrv.Delete(ctx, old.Path, false)
	}
}

func (bm *BackupManager) finalizeReport(plan BackupPlan, rep BackupReport, failHook func(string, string)) {
	rep.FinishedAt = time.Now().UTC()
	rep.DurationMs = rep.FinishedAt.Sub(rep.StartedAt).Milliseconds()
	if len(rep.Logs) > 80 {
		rep.Logs = rep.Logs[len(rep.Logs)-80:]
	}

	bm.mu.Lock()
	for i := range bm.plans {
		if bm.plans[i].ID == plan.ID {
			bm.plans[i].LastRunAt = rep.FinishedAt
			bm.plans[i].LastStatus = rep.Health
			break
		}
	}
	bm.reports = append([]BackupReport{rep}, bm.reports...)
	if len(bm.reports) > 100 {
		bm.reports = bm.reports[:100]
	}
	bm.saveLocked()
	bm.mu.Unlock()

	if bm.alerts != nil {
		status := "ok"
		if rep.Health == "warning" {
			status = "warn"
			bm.alerts.Emit("warning", "backup", "备份存在部分错误: "+plan.Name, fmt.Sprintf("校验通过 %d/%d，错误 %d", rep.FilesVerified, rep.FilesScanned, rep.Errors), plan.DstDriveID)
		} else if rep.Health == "failed" {
			status = "error"
			bm.alerts.Emit("critical", "backup", "备份失败或完整性校验异常: "+plan.Name, fmt.Sprintf("校验不一致 %d，错误 %d", rep.ChecksumMismatches, rep.Errors), plan.DstDriveID)
		}
		bm.alerts.RecordAuditStatus("backup_run", plan.Name, fmt.Sprintf("健康状态=%s，校验通过 %d/%d", rep.Health, rep.FilesVerified, rep.FilesScanned), status, map[string]any{
			"reportId": rep.ID, "mismatches": rep.ChecksumMismatches, "errors": rep.Errors,
		})
	}
	if rep.Health == "failed" && failHook != nil {
		go failHook(plan.ID, fmt.Sprintf("backup %s failed (mismatches=%d, errors=%d)", plan.Name, rep.ChecksumMismatches, rep.Errors))
	}
}
