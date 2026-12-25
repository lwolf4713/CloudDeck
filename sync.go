package main

import (
	"context"
	"errors"
	"fmt"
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
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	LocalDir        string    `json:"localDir"`
	DriveID         string    `json:"driveId"`
	RemoteDir       string    `json:"remoteDir"`
	Mode            string    `json:"mode"`         // "incremental" or "mirror"
	ConflictRule    string    `json:"conflictRule"` // "skip", "overwrite", "keep_both"
	IntervalMinutes int       `json:"intervalMinutes"`
	LastRunAt       time.Time `json:"lastRunAt,omitempty"`
	LastStatus      string    `json:"lastStatus,omitempty"`
	LastSummary     string    `json:"lastSummary,omitempty"`
	LastLogs        []string  `json:"lastLogs,omitempty"`
}

type SyncAction struct {
	Action     string `json:"action"` // upload, overwrite, keep_both, delete_remote, skip
	LocalPath  string `json:"localPath,omitempty"`
	RemotePath string `json:"remotePath"`
	Size       int64  `json:"size"`
	Reason     string `json:"reason"`
}

type SyncResult struct {
	DryRun   bool         `json:"dryRun"`
	Uploaded int          `json:"uploaded"`
	Deleted  int          `json:"deleted"`
	Skipped  int          `json:"skipped"`
	Errors   int          `json:"errors"`
	Actions  []SyncAction `json:"actions"`
	Logs     []string     `json:"logs"`
}

type SyncEngine struct {
	store     *Store
	getDriver func(string) (drivers.Driver, error)
	mu        sync.Mutex
	running   map[string]bool
	versions  *VersionManager
	alerts    *AlertCenter
	stopOnce  sync.Once
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
}

// AttachSafety wires pre-overwrite version snapshots and the alert/audit center (from v1.8).
func (se *SyncEngine) AttachSafety(versions *VersionManager, alerts *AlertCenter) {
	se.mu.Lock()
	se.versions = versions
	se.alerts = alerts
	se.mu.Unlock()
}

func (se *SyncEngine) safety() (*VersionManager, *AlertCenter) {
	se.mu.Lock()
	defer se.mu.Unlock()
	return se.versions, se.alerts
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
		// First-time sync to a not-yet-created remote root directory is normal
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

func (se *SyncEngine) Execute(ctx context.Context, task SyncTask, dryRun bool) (SyncResult, error) {
	if strings.TrimSpace(task.LocalDir) == "" {
		return SyncResult{}, errors.New("localDir is required")
	}
	info, err := os.Stat(task.LocalDir)
	if err != nil || !info.IsDir() {
		return SyncResult{}, errors.New("localDir does not exist or is not a directory")
	}
	drv, err := se.getDriver(task.DriveID)
	if err != nil {
		return SyncResult{}, err
	}
	remoteBase, err := drivers.CleanRemotePath(task.RemoteDir)
	if err != nil {
		return SyncResult{}, err
	}
	if !dryRun {
		se.mu.Lock()
		if se.running[task.ID] {
			se.mu.Unlock()
			return SyncResult{}, errors.New("sync task already running")
		}
		se.running[task.ID] = true
		se.mu.Unlock()
		defer func() {
			se.mu.Lock()
			delete(se.running, task.ID)
			se.mu.Unlock()
		}()
	}

	// Index remote files recursively under remoteBase with cycle/depth/error checks
	remoteFiles := map[string]drivers.FileEntry{}
	remoteScanErr := walkRemoteSafe(ctx, drv, remoteBase, remoteBase, 0, map[string]struct{}{}, remoteFiles)
	if remoteScanErr != nil && task.Mode == "mirror" {
		return SyncResult{}, fmt.Errorf("abort mirror sync due to remote scan error: %w", remoteScanErr)
	}

	res := SyncResult{DryRun: dryRun, Actions: []SyncAction{}, Logs: []string{}}
	if remoteScanErr != nil {
		res.Errors++
		res.Logs = append(res.Logs, fmt.Sprintf("WARN remote scan: %v", remoteScanErr))
	}
	localSeen := map[string]bool{}
	var localScanErr error

	err = filepath.WalkDir(task.LocalDir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			if localScanErr == nil {
				localScanErr = fmt.Errorf("scan local %s: %w", p, werr)
			}
			res.Errors++
			res.Logs = append(res.Logs, fmt.Sprintf("ERROR scan local %s: %v", p, werr))
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		relFS, err := filepath.Rel(task.LocalDir, p)
		if err != nil {
			if localScanErr == nil {
				localScanErr = err
			}
			return nil
		}
		rel := filepath.ToSlash(relFS)
		localSeen[rel] = true
		fi, err := d.Info()
		if err != nil {
			if localScanErr == nil {
				localScanErr = fmt.Errorf("stat local %s: %w", p, err)
			}
			res.Errors++
			res.Logs = append(res.Logs, fmt.Sprintf("ERROR stat local %s: %v", rel, err))
			return nil
		}
		targetRemote := path.Join(remoteBase, rel)
		rem, exists := remoteFiles[rel]

		if !exists {
			res.Actions = append(res.Actions, SyncAction{
				Action: "upload", LocalPath: p, RemotePath: targetRemote, Size: fi.Size(), Reason: "new file",
			})
			if !dryRun {
				if uerr := uploadLocalFile(ctx, drv, p, targetRemote, fi.Size()); uerr != nil {
					res.Errors++
					res.Logs = append(res.Logs, fmt.Sprintf("ERROR upload %s: %v", rel, uerr))
				} else {
					res.Uploaded++
					res.Logs = append(res.Logs, fmt.Sprintf("UPLOAD %s (%d B)", rel, fi.Size()))
				}
			} else {
				res.Uploaded++
			}
			return nil
		}

		// File exists on remote — check if identical (same size and remote >= local modTime within 2s)
		if rem.Size == fi.Size() && !fi.ModTime().UTC().After(rem.ModTime.UTC().Add(2*time.Second)) {
			res.Skipped++
			res.Actions = append(res.Actions, SyncAction{
				Action: "skip", LocalPath: p, RemotePath: targetRemote, Size: fi.Size(), Reason: "up to date",
			})
			return nil
		}

		switch task.ConflictRule {
		case "skip":
			res.Skipped++
			res.Actions = append(res.Actions, SyncAction{
				Action: "skip", LocalPath: p, RemotePath: targetRemote, Size: fi.Size(), Reason: "conflict: skip",
			})
			res.Logs = append(res.Logs, fmt.Sprintf("SKIP %s (conflict rule: skip)", rel))
		case "keep_both":
			ext := path.Ext(targetRemote)
			base := strings.TrimSuffix(targetRemote, ext)
			suffix, rerr := randomHexStrict(3)
			if rerr != nil {
				suffix = fmt.Sprintf("%d", time.Now().UnixNano()%1000000)
			}
			altRemote := fmt.Sprintf("%s_conflict_%s_%s%s", base, time.Now().Format("20060102_150405"), suffix, ext)
			res.Actions = append(res.Actions, SyncAction{
				Action: "keep_both", LocalPath: p, RemotePath: altRemote, Size: fi.Size(), Reason: "conflict: keep both",
			})
			if !dryRun {
				if uerr := uploadLocalFile(ctx, drv, p, altRemote, fi.Size()); uerr != nil {
					res.Errors++
					res.Logs = append(res.Logs, fmt.Sprintf("ERROR keep_both %s: %v", rel, uerr))
				} else {
					res.Uploaded++
					res.Logs = append(res.Logs, fmt.Sprintf("KEEP_BOTH %s -> %s", rel, altRemote))
				}
			} else {
				res.Uploaded++
			}
		default: // overwrite
			res.Actions = append(res.Actions, SyncAction{
				Action: "overwrite", LocalPath: p, RemotePath: targetRemote, Size: fi.Size(), Reason: "conflict: overwrite",
			})
			if !dryRun {
				if versions, _ := se.safety(); versions != nil {
					_, _ = versions.SnapshotFromDriver(ctx, drv, task.DriveID, targetRemote, "同步覆盖前自动快照")
				}
				if uerr := uploadLocalFile(ctx, drv, p, targetRemote, fi.Size()); uerr != nil {
					res.Errors++
					res.Logs = append(res.Logs, fmt.Sprintf("ERROR overwrite %s: %v", rel, uerr))
				} else {
					res.Uploaded++
					res.Logs = append(res.Logs, fmt.Sprintf("OVERWRITE %s (%d B)", rel, fi.Size()))
				}
			} else {
				res.Uploaded++
			}
		}
		return nil
	})
	if err != nil {
		return res, err
	}

	// Mirror mode: remove remote files not present locally — ONLY when both local & remote scans succeeded
	if task.Mode == "mirror" {
		if remoteScanErr != nil {
			return res, fmt.Errorf("abort mirror delete due to remote scan error: %w", remoteScanErr)
		}
		if localScanErr != nil {
			return res, fmt.Errorf("abort mirror delete due to local scan error: %w", localScanErr)
		}
		for rel, rem := range remoteFiles {
			if err := ctx.Err(); err != nil {
				return res, err
			}
			if !localSeen[rel] {
				res.Actions = append(res.Actions, SyncAction{
					Action: "delete_remote", RemotePath: rem.Path, Size: rem.Size, Reason: "mirror cleanup",
				})
				if !dryRun {
					if derr := drv.Delete(ctx, rem.Path, false); derr != nil {
						res.Errors++
						res.Logs = append(res.Logs, fmt.Sprintf("ERROR delete %s: %v", rel, derr))
					} else {
						res.Deleted++
						res.Logs = append(res.Logs, fmt.Sprintf("DELETE_REMOTE %s", rel))
					}
				} else {
					res.Deleted++
				}
			}
		}
	}

	for i, l := range res.Logs {
		res.Logs[i] = RedactSecrets(l)
	}
	if !dryRun && task.ID != "" {
		status := "ok"
		if res.Errors > 0 {
			status = "partial"
		}
		summary := fmt.Sprintf("上传 %d / 删除 %d / 跳过 %d / 错误 %d", res.Uploaded, res.Deleted, res.Skipped, res.Errors)
		logs := res.Logs
		if len(logs) > 40 {
			logs = logs[:40]
		}
		_ = se.store.UpdateSyncTaskRun(task.ID, time.Now().UTC(), status, summary, logs)
	}
	if !dryRun {
		if _, alerts := se.safety(); alerts != nil {
			summary := fmt.Sprintf("上传 %d / 删除 %d / 跳过 %d / 错误 %d", res.Uploaded, res.Deleted, res.Skipped, res.Errors)
			st := "ok"
			if res.Errors > 0 {
				st = "warn"
				alerts.Emit("warning", "sync", "同步任务存在异常: "+task.Name, summary, task.DriveID)
			}
			alerts.RecordAuditStatus("sync_run", task.Name, summary, st, map[string]any{"taskId": task.ID, "mode": task.Mode})
		}
	}
	return res, nil
}

func uploadLocalFile(ctx context.Context, drv drivers.Driver, localPath, remotePath string, size int64) error {
	dir := path.Dir(remotePath)
	if dir != "/" && dir != "." {
		_ = drv.Mkdir(ctx, dir)
	}
	f, err := os.Open(localPath)
	if err != nil {
		return err
	}
	defer f.Close()
	return drv.Upload(ctx, remotePath, f, size)
}
