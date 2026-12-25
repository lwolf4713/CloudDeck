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
	stopC     chan struct{}
}

func NewSyncEngine(store *Store, getDriver func(string) (drivers.Driver, error)) *SyncEngine {
	se := &SyncEngine{
		store:     store,
		getDriver: getDriver,
		running:   map[string]bool{},
		stopC:     make(chan struct{}),
	}
	go se.schedulerLoop()
	return se
}

func (se *SyncEngine) Stop() {
	select {
	case <-se.stopC:
	default:
		close(se.stopC)
	}
}

func (se *SyncEngine) schedulerLoop() {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-se.stopC:
			return
		case <-ticker.C:
			tasks := se.store.ListSyncTasks()
			for _, t := range tasks {
				if t.IntervalMinutes > 0 && time.Since(t.LastRunAt) >= time.Duration(t.IntervalMinutes)*time.Minute {
					go func(task SyncTask) {
						_, _ = se.Execute(context.Background(), task, false)
					}(t)
				}
			}
		}
	}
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

	// Index remote files recursively under remoteBase
	remoteFiles := map[string]drivers.FileEntry{}
	var walkRemote func(dir string)
	walkRemote = func(dir string) {
		entries, err := drv.List(ctx, dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if e.IsDir {
				walkRemote(e.Path)
			} else {
				rel := strings.TrimPrefix(e.Path, remoteBase)
				rel = strings.TrimPrefix(rel, "/")
				remoteFiles[rel] = e
			}
		}
	}
	walkRemote(remoteBase)

	res := SyncResult{DryRun: dryRun, Actions: []SyncAction{}, Logs: []string{}}
	localSeen := map[string]bool{}

	err = filepath.WalkDir(task.LocalDir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		relFS, err := filepath.Rel(task.LocalDir, p)
		if err != nil {
			return nil
		}
		rel := filepath.ToSlash(relFS)
		localSeen[rel] = true
		fi, err := d.Info()
		if err != nil {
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
			altRemote := fmt.Sprintf("%s_conflict_%s%s", base, time.Now().Format("20060102_150405"), ext)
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

	// Mirror mode: remove remote files not present locally
	if task.Mode == "mirror" {
		for rel, rem := range remoteFiles {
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

	if !dryRun && task.ID != "" {
		task.LastRunAt = time.Now().UTC()
		if res.Errors > 0 {
			task.LastStatus = "partial"
		} else {
			task.LastStatus = "ok"
		}
		task.LastSummary = fmt.Sprintf("上传 %d / 删除 %d / 跳过 %d / 错误 %d", res.Uploaded, res.Deleted, res.Skipped, res.Errors)
		if len(res.Logs) > 40 {
			task.LastLogs = res.Logs[:40]
		} else {
			task.LastLogs = res.Logs
		}
		_, _ = se.store.UpsertSyncTask(task)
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
