package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"time"

	"clouddeck/drivers"
)

type CrossDriveRequest struct {
	DriveID       string   `json:"driveId"`
	TargetDriveID string   `json:"targetDriveId"`
	Paths         []string `json:"paths"`
	TargetDir     string   `json:"targetDir"`
	Move          bool     `json:"move"`
	ConfirmMove   bool     `json:"confirmMove"`
}

// Validate the complete batch before inserting tasks. Insertion is all-or-none.
func (tm *TransferManager) EnqueueCross(ctx context.Context, req CrossDriveRequest) ([]TransferRecord, error) {
	if req.DriveID == "" || req.TargetDriveID == "" || req.DriveID == req.TargetDriveID {
		return nil, errors.New("请选择不同的源和目标网盘")
	}
	if len(req.Paths) == 0 || len(req.Paths) > 100 {
		return nil, errors.New("每批请选择 1–100 个文件")
	}
	if req.Move && !req.ConfirmMove {
		return nil, errors.New("移动需要明确确认")
	}
	src, err := tm.getDriver(req.DriveID)
	if err != nil {
		return nil, err
	}
	dst, err := tm.getDriver(req.TargetDriveID)
	if err != nil {
		return nil, err
	}
	if _, ok := dst.(drivers.NewFileWriter); !ok {
		return nil, errors.New("目标网盘暂不支持跨盘写入")
	}
	// WebDAV and S3 have no portable recycle-bin guarantee. Never silently
	// turn a cross-drive move into a permanent deletion.
	if req.Move && src.Type() != "local" {
		return nil, errors.New("跨盘移动目前仅支持本地源网盘；其他网盘请使用复制")
	}
	dir, err := drivers.CleanRemotePath(req.TargetDir)
	if err != nil {
		return nil, err
	}
	if dst.Type() == "s3" {
		if _, err = dst.List(ctx, dir); err != nil {
			return nil, err
		}
	} else {
		st, e := dst.Stat(ctx, dir)
		if e != nil {
			return nil, e
		}
		if !st.IsDir {
			return nil, errors.New("目标必须是现有文件夹")
		}
	}
	records := make([]TransferRecord, 0, len(req.Paths))
	tasks := make([]*activeTransfer, 0, len(req.Paths))
	seen := map[string]bool{}
	for _, p := range req.Paths {
		clean, e := drivers.CleanRemotePath(p)
		if e != nil {
			return nil, e
		}
		if clean == "/" {
			return nil, errors.New("不支持转移根目录")
		}
		st, e := transferStat(ctx, src, clean)
		if e != nil {
			return nil, e
		}
		if reservedAuto(clean) || (!st.IsDir && st.Size < 0) {
			return nil, errors.New("Reserved path or unknown file size")
		}
		var tree []TreeEntry
		if st.IsDir {
			var size int64
			tree, size, e = collectTree(ctx, src, clean)
			if e != nil {
				return nil, e
			}
			st.Size = size
			if dst.Type() == "s3" {
				for _, f := range tree {
					if !f.Dir && f.Size > drivers.MaxSafeS3Upload {
						return nil, errors.New("S3 file exceeds safe size limit")
					}
				}
			}
		}
		if src.Type() == "local" && dst.Type() == "local" {
			a, aok := tm.store.GetDrive(req.DriveID)
			b, bok := tm.store.GetDrive(req.TargetDriveID)
			if aok && bok && localOverlap(localActual(a.RootPath, clean), localActual(b.RootPath, path.Join(dir, path.Base(clean)))) {
				return nil, errors.New("Source and destination overlap")
			}
		}
		target := path.Join(dir, path.Base(clean))
		key := strings.ToLower(target)
		if seen[key] {
			return nil, errors.New("所选文件含同名目标，请分批处理")
		}
		seen[key] = true
		if dst.Type() == "s3" && !st.IsDir && st.Size > drivers.MaxSafeS3Upload {
			return nil, errors.New("S3 单文件跨盘传输暂限 5 GiB")
		}
		if _, e = transferStat(ctx, dst, target); e == nil {
			return nil, fmt.Errorf("目标已存在：%s", target)
		} else if !errors.Is(e, drivers.ErrNotFound) {
			return nil, e
		}
		id, e := randomHexStrict(12)
		if e != nil {
			return nil, e
		}
		rec := TransferRecord{IsFolder: st.IsDir, Tree: tree, SourceMount: tm.fingerprint(req.DriveID), TargetMount: tm.fingerprint(req.TargetDriveID), ID: "cross-" + id, Direction: "cross", DriveID: req.DriveID, TargetDriveID: req.TargetDriveID, TargetPath: target, MoveSource: req.Move, SourceFileID: st.ID, SourceModTime: st.ModTime, FileName: path.Base(clean), RemotePath: clean, TotalBytes: st.Size, Status: "queued", CreatedAt: time.Now().UTC()}
		records = append(records, rec)
		tasks = append(tasks, &activeTransfer{rec: rec, resumeC: make(chan struct{}, 1)})
	}
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if tm.closed {
		return nil, errors.New("transfer manager is closed")
	}
	if cap(tm.queue)-len(tm.queue) < len(tasks) {
		return nil, errors.New("transfer queue is full")
	}
	for _, other := range tm.tasks {
		other.mu.Lock()
		existing := other.rec
		other.mu.Unlock()
		if existing.Direction == "cross" && existing.Status != "completed" && existing.TargetDriveID == req.TargetDriveID {
			for _, r := range records {
				if pathWithin(existing.TargetPath, r.TargetPath) || pathWithin(r.TargetPath, existing.TargetPath) {
					return nil, errors.New("Destination already has a pending transfer")
				}
			}
		}
	}
	if err := tm.store.SavePendingCrossBatch(records); err != nil {
		return nil, err
	}
	for i := range records {
		records[i].Tree = nil
		records[i].SourceMount = ""
		records[i].TargetMount = ""
	}
	for _, t := range tasks {
		t.generation = 1
		tm.tasks[t.rec.ID] = t
		tm.queue <- transferQueueItem{task: t, generation: 1}
	}
	return records, nil
}

func hashFull(ctx context.Context, drv drivers.Driver, p string) (drivers.HashResult, error) {
	rc, _, _, err := drv.Open(ctx, p, 0, 0)
	if err != nil {
		return drivers.HashResult{}, err
	}
	defer rc.Close()
	return drivers.ComputeHashes(&contextReader{ctx: ctx, r: rc})
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func (tm *TransferManager) runCross(ctx context.Context, t *activeTransfer, src drivers.Driver, rec TransferRecord) error {
	dst, err := tm.getDriver(rec.TargetDriveID)
	if err != nil {
		return err
	}
	_, ok := dst.(drivers.NewFileWriter)
	if !ok {
		return errors.New("目标网盘不支持安全写入")
	}
	if rec.MoveSource && src.Type() != "local" {
		return errors.New("源网盘不支持安全移入回收站")
	}
	e := TreeEntry{Path: rec.RemotePath, ID: rec.SourceFileID, Size: rec.TotalBytes, Modified: rec.SourceModTime}
	if err = tm.copyTreeFile(ctx, t, src, dst, e, rec.TargetPath, 0); err != nil {
		return err
	}
	if err = beginVerification(ctx, t); err != nil {
		return err
	}
	st, err := src.Stat(ctx, rec.RemotePath)
	if err != nil {
		return err
	}
	got, err := hashFull(ctx, dst, rec.TargetPath)
	if err != nil {
		return err
	}
	if !rec.MoveSource {
		return nil
	}
	// Source might have changed after the download. Re-read and check metadata
	// immediately before the recoverable delete. Provider-side concurrent writes
	// cannot be fully excluded by the generic Driver interface.
	current, err := hashFull(ctx, src, rec.RemotePath)
	if err != nil {
		return fmt.Errorf("源文件复核失败，未删除：%w", err)
	}
	if current.Size != got.Size || current.SHA256 != got.SHA256 {
		return errors.New("源文件已变化，未删除")
	}
	final, err := src.Stat(ctx, rec.RemotePath)
	if err != nil {
		return err
	}
	if final.IsDir || final.Size != st.Size || !final.ModTime.Equal(st.ModTime) {
		return errors.New("源文件属性已变化，未删除")
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = src.Delete(ctx, rec.RemotePath, false); err != nil {
		return fmt.Errorf("目标已校验，但源文件移入回收站失败：%w", err)
	}
	return nil
}

func (s *Server) handleCrossDrive(w http.ResponseWriter, r *http.Request) {
	var req CrossDriveRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "无效的请求"})
		return
	}
	records, err := s.transfers.EnqueueCross(r.Context(), req)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": redactError(err)})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"transfers": records})
}

// Complete in-flight pause before entering a non-pausing verification phase.
func beginVerification(ctx context.Context, t *activeTransfer) error {
	for {
		t.mu.Lock()
		if ctx.Err() != nil {
			t.mu.Unlock()
			return ctx.Err()
		}
		if !t.paused.Load() {
			t.rec.Phase = "verifying"
			t.rec.SpeedBps = 0
			t.rec.ETASeconds = 0
			t.mu.Unlock()
			return nil
		}
		t.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.resumeC:
		case <-time.After(100 * time.Millisecond):
		}
	}
}
