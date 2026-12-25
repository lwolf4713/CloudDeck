package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"clouddeck/drivers"
)

func validDownloadID(id string) bool {
	if !strings.HasPrefix(id, "dl-") {
		return false
	}
	raw, err := hex.DecodeString(strings.TrimPrefix(id, "dl-"))
	return err == nil && len(raw) == 6
}
func downloadPart(rec TransferRecord) string {
	return filepath.Join(filepath.Dir(rec.LocalPath), ".clouddeck-download-"+rec.ID+".part")
}
func (tm *TransferManager) runDownload(ctx context.Context, t *activeTransfer, drv drivers.Driver, remotePath, localPath string) error {
	t.mu.Lock()
	rec := t.rec
	t.mu.Unlock()
	if !validDownloadID(rec.ID) {
		return errors.New("invalid download ID")
	}
	if _, err := os.Lstat(localPath); err == nil {
		return errors.New("下载目标已存在，不会覆盖")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	st, err := drv.Stat(ctx, remotePath)
	if err != nil {
		return err
	}
	if st.IsDir || st.Size != rec.TotalBytes || (!rec.SourceModTime.IsZero() && !st.ModTime.Equal(rec.SourceModTime)) || (rec.SourceFileID != "" && st.ID != rec.SourceFileID) {
		return errors.New("源文件已变化；请移除旧任务并重新下载")
	}
	if err = os.MkdirAll(filepath.Dir(localPath), 0755); err != nil {
		return err
	}
	part := downloadPart(rec)
	f, err := os.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if errors.Is(err, os.ErrExist) {
		info, e := os.Lstat(part)
		if e != nil {
			return e
		}
		if !info.Mode().IsRegular() {
			return errors.New("断点文件不是普通文件")
		}
		f, err = os.OpenFile(part, os.O_RDWR, 0600)
	}
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	offset := info.Size()
	if offset > st.Size {
		if err = f.Truncate(0); err != nil {
			return err
		}
		offset = 0
	}
	resumed := offset > 0
	// Unsupported range requests restart from byte zero rather than append
	// an untrusted full response to the partial file.
	if offset < st.Size || st.Size == 0 {
		rc, total, _, e := drv.Open(ctx, remotePath, offset, 0)
		if e != nil && offset > 0 && ctx.Err() == nil {
			if err = f.Truncate(0); err != nil {
				return err
			}
			offset = 0
			resumed = false
			rc, total, _, e = drv.Open(ctx, remotePath, 0, 0)
		}
		if e != nil {
			return e
		}
		defer rc.Close()
		if total > 0 && total != st.Size {
			return errors.New("远端文件大小已变化")
		}
		if _, err = f.Seek(offset, io.SeekStart); err != nil {
			return err
		}
		t.mu.Lock()
		t.rec.DoneBytes = offset
		t.mu.Unlock()
		pr := &progressReader{ctx: ctx, r: rc, task: t, limiter: tm.limiter, started: time.Now(), offset: offset}
		n, e := io.Copy(f, io.LimitReader(pr, st.Size-offset+1))
		if e != nil {
			return e
		}
		if offset+n != st.Size {
			if offset+n > st.Size {
				_ = f.Truncate(0)
			}
			return io.ErrUnexpectedEOF
		}
	}
	if err = f.Sync(); err != nil {
		return err
	}
	final, err := drv.Stat(ctx, remotePath)
	if err != nil {
		return err
	}
	if final.Size != st.Size || !final.ModTime.Equal(st.ModTime) || final.ID != st.ID {
		return errors.New("下载期间源文件已变化")
	}
	if resumed {
		if err = beginVerification(ctx, t); err != nil {
			return err
		}
		// Full re-read is intentional: verify accumulated bytes before publishing.
		// The network cost is disclosed, but prevents silent mixed-version files.
		if _, err = f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		localHash, e := drivers.ComputeHashes(&contextReader{ctx: ctx, r: f})
		if e != nil {
			return e
		}
		remoteHash, e := hashFull(ctx, drv, remotePath)
		if e != nil {
			return e
		}
		if localHash.Size != remoteHash.Size || localHash.SHA256 != remoteHash.SHA256 {
			_ = f.Truncate(0)
			t.mu.Lock()
			t.rec.DoneBytes = 0
			t.mu.Unlock()
			return errors.New("断点内容校验不符；再次重试将从头下载")
		}
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = os.Link(part, localPath); err != nil {
		return fmt.Errorf("无法无覆盖地保存下载文件：%w", err)
	}
	_ = os.Remove(part)
	return nil
}

func (tm *TransferManager) ForgetDownload(id string) error {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	t, ok := tm.tasks[id]
	if !ok {
		return os.ErrNotExist
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.running || t.rec.Direction != "download" || !validDownloadID(id) || (t.rec.Status != "failed" && t.rec.Status != "canceled") {
		return errors.New("仅能移除已停止的异常下载")
	}
	if t.rec.IsFolder {
		stage := treeStage(t.rec)
		if info, e := os.Lstat(stage); e == nil {
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return errors.New("Invalid folder checkpoint")
			}
			if e = os.RemoveAll(stage); e != nil {
				return e
			}
		} else if !errors.Is(e, os.ErrNotExist) {
			return e
		}
		if e := tm.store.RemovePendingDownload(id); e != nil {
			return e
		}
		delete(tm.tasks, id)
		return nil
	}
	part := downloadPart(t.rec)
	if info, err := os.Lstat(part); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("不移除非普通断点文件")
		}
		if err = os.Remove(part); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := tm.store.RemovePendingDownload(id); err != nil {
		return err
	}
	delete(tm.tasks, id)
	return nil
}
