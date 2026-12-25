package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"clouddeck/drivers"
)

const maxSyncWalkDepth = 32

type SyncTask struct {
	ID                   string    `json:"id"`
	Name                 string    `json:"name"`
	LocalDir             string    `json:"localDir,omitempty"`
	SourceDriveID        string    `json:"sourceDriveId,omitempty"`
	SourceDir            string    `json:"sourceDir,omitempty"`
	DriveID              string    `json:"driveId"`
	RemoteDir            string    `json:"remoteDir"`
	Mode                 string    `json:"mode"` // incremental, mirror, one_way_a_to_b, one_way_b_to_a, bidirectional
	ConflictRule         string    `json:"conflictRule"` // skip, overwrite, keep_both, keep_newer
	IntervalMinutes      int       `json:"intervalMinutes"`
	DeleteProtectMax     int       `json:"deleteProtectMax,omitempty"`     // default 20
	DeleteProtectPercent int       `json:"deleteProtectPercent,omitempty"` // default 30 (%)
	Enabled              bool      `json:"enabled"`
	LastRunAt            time.Time `json:"lastRunAt,omitempty"`
	LastStatus           string    `json:"lastStatus,omitempty"`
	LastSummary          string    `json:"lastSummary,omitempty"`
	LastLogs             []string  `json:"lastLogs,omitempty"`
}

type SyncAction struct {
	Action     string `json:"action"` // upload, overwrite, keep_both, copy_a_to_b, copy_b_to_a, delete_remote, skip, blocked_delete
	LocalPath  string `json:"localPath,omitempty"`
	SourcePath string `json:"sourcePath,omitempty"`
	RemotePath string `json:"remotePath"`
	Size       int64  `json:"size"`
	Reason     string `json:"reason"`
}

type SyncResult struct {
	DryRun          bool         `json:"dryRun"`
	Uploaded        int          `json:"uploaded"`
	Deleted         int          `json:"deleted"`
	Skipped         int          `json:"skipped"`
	Errors          int          `json:"errors"`
	DeleteProtected bool         `json:"deleteProtected,omitempty"`
	Actions         []SyncAction `json:"actions"`
	Logs            []string     `json:"logs"`
}

type SyncEngine struct {
	store     *Store
	getDriver func(string) (drivers.Driver, error)
	versions  *VersionManager
	alerts    *AlertCenter
	mu        sync.Mutex
	running   map[string]bool
	stopOnce  sync.Once
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
}

func NewSyncEngine(store *Store, getDriver func(string) (drivers.Driver, error)) *SyncEngine {
	ctx, cancel := context.WithCancel(context.Background())
	se := &SyncEngine{
		store:     store,
		getDriver: getDriver,
		running:   map[string]bool{},
		ctx:       ctx,
		cancel:    cancel,
	}
	se.wg.Add(1)
	go se.schedulerLoop()
	return se
}

func (se *SyncEngine) AttachSafety(versions *VersionManager, alerts *AlertCenter) {
	se.mu.Lock()
	se.versions = versions
	se.alerts = alerts
	se.mu.Unlock()
}

func (se *SyncEngine) Stop() {
	se.stopOnce.Do(func() {
		if se.cancel != nil {
			se.cancel()
		}
	})
	se.wg.Wait()
}

func (se *SyncEngine) schedulerLoop() {
	defer se.wg.Done()
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-se.ctx.Done():
			return
		case <-ticker.C:
			tasks := se.store.ListSyncTasks()
			for _, t := range tasks {
				if t.IntervalMinutes > 0 && time.Since(t.LastRunAt) >= time.Duration(t.IntervalMinutes)*time.Minute {
					se.wg.Add(1)
					go func(task SyncTask) {
						defer se.wg.Done()
						_, _ = se.Execute(se.ctx, task, false)
					}(t)
				}
			}
		}
	}
}

func walkRemoteSafe(
	ctx context.Context,
	drv drivers.Driver,
	dir string,
	remoteBase string,
	depth int,
	visited map[string]struct{},
	out map[string]drivers.FileEntry,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if depth > maxSyncWalkDepth {
		return fmt.Errorf("remote directory depth exceeded (%d): %s", maxSyncWalkDepth, dir)
	}
	if _, seen := visited[dir]; seen {
		return nil
	}
	visited[dir] = struct{}{}

	entries, err := drv.List(ctx, dir)
	if err != nil {
		if dir == remoteBase && errors.Is(err, drivers.ErrNotFound) {
			return nil
		}
		return fmt.Errorf("list remote %s: %w", dir, err)
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if e.IsDir {
			if err := walkRemoteSafe(ctx, drv, e.Path, remoteBase, depth+1, visited, out); err != nil {
				return err
			}
			continue
		}
		rel := strings.TrimPrefix(e.Path, remoteBase)
		rel = strings.TrimPrefix(rel, "/")
		out[rel] = e
	}
	return nil
}

func (se *SyncEngine) shouldBlockDelete(task SyncTask, plannedDeletes, totalTargetFiles int) (bool, string) {
	maxDel := task.DeleteProtectMax
	if maxDel <= 0 {
		maxDel = 20
	}
	maxPct := task.DeleteProtectPercent
	if maxPct <= 0 {
		maxPct = 30
	}
	if plannedDeletes > maxDel {
		return true, fmt.Sprintf("计划删除 %d 个文件超过删除保护阈值(%d)，已拦截删除操作", plannedDeletes, maxDel)
	}
	if totalTargetFiles >= 5 && plannedDeletes*100 > totalTargetFiles*maxPct {
		return true, fmt.Sprintf("计划删除 %d/%d 个文件(>%d%%)触发删除保护，已拦截删除操作", plannedDeletes, totalTargetFiles, maxPct)
	}
	return false, ""
}

func (se *SyncEngine) Execute(ctx context.Context, task SyncTask, dryRun bool) (SyncResult, error) {
	// Cross-drive sync path when SourceDriveID is set
	if strings.TrimSpace(task.SourceDriveID) != "" {
		return se.executeCrossDrive(ctx, task, dryRun)
	}
	return se.executeLocalToDrive(ctx, task, dryRun)
}

func (se *SyncEngine) executeLocalToDrive(ctx context.Context, task SyncTask, dryRun bool) (SyncResult, error) {
	if strings.TrimSpace(task.LocalDir) == "" {
		return SyncResult{}, errors.New("localDir or sourceDriveId is required")
	}
	info, err := os.Stat(task.LocalDir)
	if err != nil || !info.IsDir() {
		return SyncResult{}, fmt.Errorf("local directory invalid: %s", task.LocalDir)
	}
	drv, err := se.getDriver(task.DriveID)
	if err != nil {
		return SyncResult{}, err
	}

	se.mu.Lock()
	if task.ID != "" && se.running[task.ID] {
		se.mu.Unlock()
		return SyncResult{}, errors.New("sync task already running")
	}
	if task.ID != "" {
		se.running[task.ID] = true
	}
	versions := se.versions
	alerts := se.alerts
	se.mu.Unlock()
	defer func() {
		if task.ID != "" {
			se.mu.Lock()
			delete(se.running, task.ID)
			se.mu.Unlock()
		}
	}()

	res := SyncResult{DryRun: dryRun}
	logf := func(format string, args ...any) {
		res.Logs = append(res.Logs, fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), RedactSecrets(fmt.Sprintf(format, args...))))
	}

	remoteBase := cleanVPath(task.RemoteDir)
	if !dryRun && remoteBase != "/" {
		_ = drv.Mkdir(ctx, remoteBase)
	}

	remoteFiles := map[string]drivers.FileEntry{}
	remoteScanErr := walkRemoteSafe(ctx, drv, remoteBase, remoteBase, 0, map[string]struct{}{}, remoteFiles)
	if remoteScanErr != nil {
		res.Errors++
		logf("远端扫描失败，已中止删除阶段以防误删: %v", remoteScanErr)
		if task.Mode == "mirror" {
			se.finalizeRun(task, dryRun, &res, alerts)
			return res, fmt.Errorf("mirror sync aborted due to remote scan error: %w", remoteScanErr)
		}
	}

	localFiles := map[string]os.FileInfo{}
	var localScanErr error
	walkErr := filepath.WalkDir(task.LocalDir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			localScanErr = werr
			res.Errors++
			logf("本地扫描出错 (%s): %v", p, werr)
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			localScanErr = err
			res.Errors++
			logf("读取本地文件信息失败 (%s): %v", p, err)
			return nil
		}
		rel, err := filepath.Rel(task.LocalDir, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		localFiles[rel] = fi
		return nil
	})
	if walkErr != nil {
		localScanErr = walkErr
		res.Errors++
		logf("本地目录遍历异常: %v", walkErr)
	}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}

	for rel, lfi := range localFiles {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		localPath := filepath.Join(task.LocalDir, filepath.FromSlash(rel))
		remotePath := path.Join(remoteBase, rel)
		rf, exists := remoteFiles[rel]

		if !exists {
			res.Actions = append(res.Actions, SyncAction{
				Action: "upload", LocalPath: localPath, RemotePath: remotePath, Size: lfi.Size(), Reason: "新文件",
			})
			if !dryRun {
				if err := uploadLocalFile(ctx, drv, localPath, remotePath, lfi.Size()); err != nil {
					res.Errors++
					logf("上传失败 %s: %v", rel, err)
				} else {
					res.Uploaded++
					logf("已上传 %s (%d B)", rel, lfi.Size())
				}
			} else {
				res.Uploaded++
			}
			continue
		}

		if rf.Size == lfi.Size() && absDuration(rf.ModTime.Sub(lfi.ModTime())) < 2*time.Second {
			res.Skipped++
			continue
		}

		switch task.ConflictRule {
		case "skip":
			res.Skipped++
			res.Actions = append(res.Actions, SyncAction{
				Action: "skip", LocalPath: localPath, RemotePath: remotePath, Size: lfi.Size(), Reason: "目标已存在(跳过)",
			})
		case "keep_both":
			ext := path.Ext(remotePath)
			base := strings.TrimSuffix(remotePath, ext)
			newRemote := fmt.Sprintf("%s.conflict-%s%s", base, time.Now().Format("20060102-150405"), ext)
			res.Actions = append(res.Actions, SyncAction{
				Action: "keep_both", LocalPath: localPath, RemotePath: newRemote, Size: lfi.Size(), Reason: "冲突保留副本",
			})
			if !dryRun {
				if err := uploadLocalFile(ctx, drv, localPath, newRemote, lfi.Size()); err != nil {
					res.Errors++
					logf("上传副本失败 %s: %v", rel, err)
				} else {
					res.Uploaded++
					logf("已保留副本 %s", newRemote)
				}
			} else {
				res.Uploaded++
			}
		default: // overwrite or keep_newer
			if task.ConflictRule == "keep_newer" && rf.ModTime.After(lfi.ModTime()) {
				res.Skipped++
				continue
			}
			res.Actions = append(res.Actions, SyncAction{
				Action: "overwrite", LocalPath: localPath, RemotePath: remotePath, Size: lfi.Size(), Reason: "本地已更新(覆盖)",
			})
			if !dryRun {
				if versions != nil {
					_, _ = versions.SnapshotFromDriver(ctx, drv, task.DriveID, remotePath, "同步覆盖前自动快照")
				}
				if err := uploadLocalFile(ctx, drv, localPath, remotePath, lfi.Size()); err != nil {
					res.Errors++
					logf("覆盖失败 %s: %v", rel, err)
				} else {
					res.Uploaded++
					logf("已覆盖 %s", rel)
				}
			} else {
				res.Uploaded++
			}
		}
	}

	if task.Mode == "mirror" {
		if localScanErr != nil || remoteScanErr != nil {
			logf("因扫描阶段发生错误，镜像模式已安全跳过所有远端删除操作")
		} else {
			var toDelete []string
			for rel := range remoteFiles {
				if _, ok := localFiles[rel]; !ok {
					toDelete = append(toDelete, rel)
				}
			}
			blocked, blockMsg := se.shouldBlockDelete(task, len(toDelete), len(remoteFiles))
			if blocked {
				res.DeleteProtected = true
				logf("删除保护已触发: %s", blockMsg)
				for _, rel := range toDelete {
					rf := remoteFiles[rel]
					res.Actions = append(res.Actions, SyncAction{
						Action: "blocked_delete", RemotePath: rf.Path, Size: rf.Size, Reason: "触发删除保护已拦截",
					})
				}
				if !dryRun && alerts != nil {
					alerts.Emit("critical", "sync", "同步删除保护已触发: "+task.Name, blockMsg, task.DriveID)
				}
			} else {
				for _, rel := range toDelete {
					rf := remoteFiles[rel]
					res.Actions = append(res.Actions, SyncAction{
						Action: "delete_remote", RemotePath: rf.Path, Size: rf.Size, Reason: "镜像清理远端多余文件",
					})
					if !dryRun {
						if err := drv.Delete(ctx, rf.Path, false); err != nil {
							res.Errors++
							logf("删除远端失败 %s: %v", rel, err)
						} else {
							res.Deleted++
							logf("已移入回收站 %s", rel)
						}
					} else {
						res.Deleted++
					}
				}
			}
		}
	}

	se.finalizeRun(task, dryRun, &res, alerts)
	return res, nil
}

func (se *SyncEngine) executeCrossDrive(ctx context.Context, task SyncTask, dryRun bool) (SyncResult, error) {
	drvA, err := se.getDriver(task.SourceDriveID)
	if err != nil {
		return SyncResult{}, fmt.Errorf("source drive: %w", err)
	}
	drvB, err := se.getDriver(task.DriveID)
	if err != nil {
		return SyncResult{}, fmt.Errorf("target drive: %w", err)
	}

	se.mu.Lock()
	if task.ID != "" && se.running[task.ID] {
		se.mu.Unlock()
		return SyncResult{}, errors.New("sync task already running")
	}
	if task.ID != "" {
		se.running[task.ID] = true
	}
	versions := se.versions
	alerts := se.alerts
	se.mu.Unlock()
	defer func() {
		if task.ID != "" {
			se.mu.Lock()
			delete(se.running, task.ID)
			se.mu.Unlock()
		}
	}()

	res := SyncResult{DryRun: dryRun}
	logf := func(format string, args ...any) {
		res.Logs = append(res.Logs, fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), RedactSecrets(fmt.Sprintf(format, args...))))
	}

	baseA := cleanVPath(task.SourceDir)
	baseB := cleanVPath(task.RemoteDir)
	if !dryRun {
		if baseA != "/" {
			_ = drvA.Mkdir(ctx, baseA)
		}
		if baseB != "/" {
			_ = drvB.Mkdir(ctx, baseB)
		}
	}

	filesA := map[string]drivers.FileEntry{}
	filesB := map[string]drivers.FileEntry{}
	errA := walkRemoteSafe(ctx, drvA, baseA, baseA, 0, map[string]struct{}{}, filesA)
	errB := walkRemoteSafe(ctx, drvB, baseB, baseB, 0, map[string]struct{}{}, filesB)
	if errA != nil {
		res.Errors++
		logf("源网盘 A 扫描失败: %v", errA)
	}
	if errB != nil {
		res.Errors++
		logf("目标网盘 B 扫描失败: %v", errB)
	}
	if task.Mode == "mirror" && (errA != nil || errB != nil) {
		se.finalizeRun(task, dryRun, &res, alerts)
		return res, fmt.Errorf("cross-drive mirror sync aborted due to scan error: errA=%v errB=%v", errA, errB)
	}

	copyFile := func(srcDrv, dstDrv drivers.Driver, dstDriveID, srcPath, dstPath string, snapshot bool) error {
		if snapshot && versions != nil {
			_, _ = versions.SnapshotFromDriver(ctx, dstDrv, dstDriveID, dstPath, "跨网盘同步覆盖前自动快照")
		}
		return copyBetweenDrivers(ctx, se.store.DataDir(), srcDrv, dstDrv, srcPath, dstPath)
	}

	mode := task.Mode
	if mode == "" {
		mode = "one_way_a_to_b"
	}

	// A -> B pass
	if mode == "one_way_a_to_b" || mode == "mirror" || mode == "incremental" || mode == "bidirectional" {
		for rel, fa := range filesA {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			dstPath := path.Join(baseB, rel)
			fb, existsB := filesB[rel]
			if !existsB {
				res.Actions = append(res.Actions, SyncAction{
					Action: "copy_a_to_b", SourcePath: fa.Path, RemotePath: dstPath, Size: fa.Size, Reason: "A 新增 -> B",
				})
				if !dryRun {
					if err := copyFile(drvA, drvB, task.DriveID, fa.Path, dstPath, false); err != nil {
						res.Errors++
						logf("A->B 失败 %s: %v", rel, err)
					} else {
						res.Uploaded++
						logf("A->B 已同步 %s", rel)
					}
				} else {
					res.Uploaded++
				}
				continue
			}
			if fa.Size == fb.Size && absDuration(fa.ModTime.Sub(fb.ModTime)) < 2*time.Second {
				res.Skipped++
				continue
			}
			switch task.ConflictRule {
			case "skip":
				res.Skipped++
			case "keep_both":
				ext := path.Ext(dstPath)
				stem := strings.TrimSuffix(dstPath, ext)
				alt := fmt.Sprintf("%s.conflict-%s%s", stem, time.Now().Format("20060102-150405"), ext)
				res.Actions = append(res.Actions, SyncAction{
					Action: "keep_both", SourcePath: fa.Path, RemotePath: alt, Size: fa.Size, Reason: "冲突保留副本",
				})
				if !dryRun {
					if err := copyFile(drvA, drvB, task.DriveID, fa.Path, alt, false); err != nil {
						res.Errors++
						logf("A->B 副本失败 %s: %v", rel, err)
					} else {
						res.Uploaded++
					}
				} else {
					res.Uploaded++
				}
			case "keep_newer":
				if fa.ModTime.After(fb.ModTime) {
					res.Actions = append(res.Actions, SyncAction{
						Action: "copy_a_to_b", SourcePath: fa.Path, RemotePath: dstPath, Size: fa.Size, Reason: "A 较新 -> 覆盖 B",
					})
					if !dryRun {
						if err := copyFile(drvA, drvB, task.DriveID, fa.Path, dstPath, true); err != nil {
							res.Errors++
							logf("A->B 覆盖失败 %s: %v", rel, err)
						} else {
							res.Uploaded++
						}
					} else {
						res.Uploaded++
					}
				} else {
					res.Skipped++
				}
			default: // overwrite
				res.Actions = append(res.Actions, SyncAction{
					Action: "copy_a_to_b", SourcePath: fa.Path, RemotePath: dstPath, Size: fa.Size, Reason: "覆盖 B",
				})
				if !dryRun {
					if err := copyFile(drvA, drvB, task.DriveID, fa.Path, dstPath, true); err != nil {
						res.Errors++
						logf("A->B 覆盖失败 %s: %v", rel, err)
					} else {
						res.Uploaded++
					}
				} else {
					res.Uploaded++
				}
			}
		}
	}

	// B -> A pass (for bidirectional or one_way_b_to_a)
	if mode == "one_way_b_to_a" || mode == "bidirectional" {
		for rel, fb := range filesB {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			dstPathA := path.Join(baseA, rel)
			fa, existsA := filesA[rel]
			if !existsA {
				res.Actions = append(res.Actions, SyncAction{
					Action: "copy_b_to_a", SourcePath: fb.Path, RemotePath: dstPathA, Size: fb.Size, Reason: "B 新增 -> A",
				})
				if !dryRun {
					if err := copyFile(drvB, drvA, task.SourceDriveID, fb.Path, dstPathA, false); err != nil {
						res.Errors++
						logf("B->A 失败 %s: %v", rel, err)
					} else {
						res.Uploaded++
						logf("B->A 已同步 %s", rel)
					}
				} else {
					res.Uploaded++
				}
				continue
			}
			if mode == "one_way_b_to_a" || (task.ConflictRule == "keep_newer" && fb.ModTime.After(fa.ModTime)) {
				if fa.Size == fb.Size && absDuration(fa.ModTime.Sub(fb.ModTime)) < 2*time.Second {
					continue
				}
				res.Actions = append(res.Actions, SyncAction{
					Action: "copy_b_to_a", SourcePath: fb.Path, RemotePath: dstPathA, Size: fb.Size, Reason: "B 较新 -> 覆盖 A",
				})
				if !dryRun {
					if err := copyFile(drvB, drvA, task.SourceDriveID, fb.Path, dstPathA, true); err != nil {
						res.Errors++
						logf("B->A 覆盖失败 %s: %v", rel, err)
					} else {
						res.Uploaded++
					}
				} else {
					res.Uploaded++
				}
			}
		}
	}

	// Mirror delete pass with Delete Protection Guard
	if mode == "mirror" {
		if errA != nil || errB != nil {
			logf("因扫描阶段发生错误，已安全中止跨网盘镜像删除")
		} else {
			var toDelete []string
			for rel := range filesB {
				if _, ok := filesA[rel]; !ok {
					toDelete = append(toDelete, rel)
				}
			}
			blocked, blockMsg := se.shouldBlockDelete(task, len(toDelete), len(filesB))
			if blocked {
				res.DeleteProtected = true
				logf("删除保护已触发: %s", blockMsg)
				for _, rel := range toDelete {
					fb := filesB[rel]
					res.Actions = append(res.Actions, SyncAction{
						Action: "blocked_delete", RemotePath: fb.Path, Size: fb.Size, Reason: "触发删除保护已拦截",
					})
				}
				if !dryRun && alerts != nil {
					alerts.Emit("critical", "sync", "跨网盘同步删除保护已触发: "+task.Name, blockMsg, task.DriveID)
				}
			} else {
				for _, rel := range toDelete {
					fb := filesB[rel]
					res.Actions = append(res.Actions, SyncAction{
						Action: "delete_remote", RemotePath: fb.Path, Size: fb.Size, Reason: "镜像清理目标多余文件",
					})
					if !dryRun {
						if err := drvB.Delete(ctx, fb.Path, false); err != nil {
							res.Errors++
							logf("删除目标失败 %s: %v", rel, err)
						} else {
							res.Deleted++
						}
					} else {
						res.Deleted++
					}
				}
			}
		}
	}

	se.finalizeRun(task, dryRun, &res, alerts)
	return res, nil
}

func (se *SyncEngine) finalizeRun(task SyncTask, dryRun bool, res *SyncResult, alerts *AlertCenter) {
	if dryRun {
		return
	}
	status := "ok"
	if res.DeleteProtected {
		status = "protected"
	} else if res.Errors > 0 {
		status = "partial"
		if alerts != nil {
			alerts.Emit("warning", "sync", "同步任务存在异常: "+task.Name, fmt.Sprintf("同步 %d，删除 %d，错误 %d", res.Uploaded, res.Deleted, res.Errors), task.DriveID)
		}
	}
	summary := fmt.Sprintf("同步 %d，删除 %d，跳过 %d，错误 %d", res.Uploaded, res.Deleted, res.Skipped, res.Errors)
	if res.DeleteProtected {
		summary += "（已触发删除保护）"
	}
	if task.ID != "" {
		logs := res.Logs
		if len(logs) > 50 {
			logs = logs[len(logs)-50:]
		}
		_ = se.store.UpdateSyncTaskRun(task.ID, time.Now().UTC(), status, summary, logs)
	}
	if alerts != nil {
		alerts.RecordAuditStatus("sync_run", task.Name, summary, status, map[string]any{
			"uploaded": res.Uploaded, "deleted": res.Deleted, "errors": res.Errors, "deleteProtected": res.DeleteProtected,
		})
	}
}

func copyBetweenDrivers(ctx context.Context, dataDir string, srcDrv, dstDrv drivers.Driver, srcPath, dstPath string) error {
	stageDir := filepath.Join(dataDir, "tmp-xfer")
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(stageDir, "sync-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	rc, _, _, err := srcDrv.Open(ctx, srcPath, 0, 0)
	if err != nil {
		_ = tmp.Close()
		return err
	}
	n, copyErr := io.Copy(tmp, rc)
	_ = rc.Close()
	closeErr := tmp.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}

	parent := path.Dir(dstPath)
	if parent != "/" && parent != "." {
		_ = dstDrv.Mkdir(ctx, parent)
	}
	uf, err := os.Open(tmpName)
	if err != nil {
		return err
	}
	defer uf.Close()
	return dstDrv.Upload(ctx, dstPath, uf, n)
}

func uploadLocalFile(ctx context.Context, drv drivers.Driver, localPath, remotePath string, size int64) error {
	parent := path.Dir(remotePath)
	if parent != "/" && parent != "." {
		_ = drv.Mkdir(ctx, parent)
	}
	f, err := os.Open(localPath)
	if err != nil {
		return err
	}
	defer f.Close()
	return drv.Upload(ctx, remotePath, f, size)
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}
