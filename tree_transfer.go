package main

import (
	"clouddeck/drivers"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const maxTreeEntries = 5000

type TreeEntry struct {
	Path     string    `json:"path"`
	ID       string    `json:"id,omitempty"`
	Dir      bool      `json:"dir"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}

func transferStat(ctx context.Context, d drivers.Driver, p string) (drivers.FileEntry, error) {
	if p == "/" && d.Type() == "s3" {
		_, e := d.List(ctx, p)
		return drivers.FileEntry{Path: p, Name: "/", IsDir: true}, e
	}
	f, e := d.Stat(ctx, p)
	if errors.Is(e, drivers.ErrNotFound) && d.Type() == "s3" {
		items, err := d.List(ctx, path.Dir(p))
		if err != nil {
			return f, err
		}
		for _, item := range items {
			if item.Path == p && item.IsDir {
				return item, nil
			}
		}
	}
	return f, e
}
func collectTree(ctx context.Context, drv drivers.Driver, root string) ([]TreeEntry, int64, error) {
	if v, ok := drv.(interface {
		ValidateTransferTree(context.Context, string) error
	}); ok {
		if e := v.ValidateTransferTree(ctx, root); e != nil {
			return nil, 0, e
		}
	}
	out := []TreeEntry{}
	total := int64(0)
	seen := map[string]bool{}
	var visit func(string, int) error
	visit = func(dir string, depth int) error {
		if depth > 64 {
			return errors.New("Folder nesting exceeds 64 levels")
		}
		list, err := drv.List(ctx, dir)
		if err != nil {
			return err
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Path < list[j].Path })
		for _, f := range list {
			if e := ctx.Err(); e != nil {
				return e
			}
			p, e := drivers.CleanRemotePath(f.Path)
			if e != nil || p == dir || path.Dir(p) != dir || seen[strings.ToLower(p)] || reservedAuto(p) {
				return errors.New("Unsafe, duplicate or reserved folder entry")
			}
			if len(out) >= maxTreeEntries {
				return errors.New("Folder exceeds 5000 entries")
			}
			seen[strings.ToLower(p)] = true
			if !f.IsDir && (f.Size < 0 || f.Size > 1<<60 || total > 1<<60-f.Size) {
				return errors.New("Invalid file size")
			}
			out = append(out, TreeEntry{Path: p, ID: f.ID, Dir: f.IsDir, Size: f.Size, Modified: f.ModTime})
			if f.IsDir {
				if e = visit(p, depth+1); e != nil {
					return e
				}
			} else {
				total += f.Size
			}
		}
		return nil
	}
	err := visit(root, 0)
	return out, total, err
}
func sameEntry(f drivers.FileEntry, e TreeEntry) bool {
	return f.IsDir == e.Dir && (e.Dir || f.Size == e.Size) && (e.ID == "" || f.ID == e.ID) && (e.Modified.IsZero() || f.ModTime.Equal(e.Modified))
}
func (tm *TransferManager) fingerprint(id string) string {
	d, ok := tm.store.GetDrive(id)
	if !ok {
		return ""
	}
	return mountFingerprint(tm.store, d)
}
func (tm *TransferManager) checkMounts(r TransferRecord) error {
	if r.SourceMount != "" && tm.fingerprint(r.DriveID) != r.SourceMount {
		return errors.New("Source mount changed; create a new task")
	}
	if r.TargetMount != "" && tm.fingerprint(r.TargetDriveID) != r.TargetMount {
		return errors.New("Destination mount changed; create a new task")
	}
	return nil
}
func remoteJoin(root, original, p string) string {
	return path.Join(root, strings.TrimPrefix(p, original+"/"))
}
func ensureDirectory(ctx context.Context, d drivers.Driver, p string) error {
	f, e := transferStat(ctx, d, p)
	if e == nil {
		if f.IsDir {
			return nil
		}
		return drivers.ErrAlreadyExists
	}
	if !errors.Is(e, drivers.ErrNotFound) {
		return e
	}
	return d.Mkdir(ctx, p)
}
func pauseTransfer(ctx context.Context, t *activeTransfer) error {
	for t.paused.Load() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.resumeC:
		case <-time.After(100 * time.Millisecond):
		}
	}
	return ctx.Err()
}
func (tm *TransferManager) copyTreeFile(ctx context.Context, t *activeTransfer, src, dst drivers.Driver, e TreeEntry, target string, offset int64) error {
	f, err := transferStat(ctx, src, e.Path)
	if err != nil {
		return err
	}
	if !sameEntry(f, e) {
		return errors.New("Source file changed")
	}
	if existing, err := transferStat(ctx, dst, target); err == nil {
		if existing.IsDir || existing.Size != e.Size {
			return drivers.ErrAlreadyExists
		}
		a, err := hashFull(ctx, src, e.Path)
		if err != nil {
			return err
		}
		b, err := hashFull(ctx, dst, target)
		if err != nil {
			return err
		}
		if a != b {
			return drivers.ErrAlreadyExists
		}
	} else {
		if !errors.Is(err, drivers.ErrNotFound) {
			return err
		}
		writer, ok := dst.(drivers.NewFileWriter)
		if !ok {
			return drivers.ErrUnsupported
		}
		rc, _, _, err := src.Open(ctx, e.Path, 0, 0)
		if err != nil {
			return err
		}
		h := sha256.New()
		pr := &progressReader{ctx: ctx, r: io.TeeReader(io.LimitReader(rc, e.Size+1), h), task: t, limiter: tm.limiter, started: time.Now(), offset: offset}
		err = writer.UploadNew(ctx, target, pr, e.Size)
		rc.Close()
		if err != nil {
			return err
		}
		got, err := hashFull(ctx, dst, target)
		if err != nil {
			return err
		}
		if pr.done != e.Size || got.Size != e.Size || got.SHA256 != hex.EncodeToString(h.Sum(nil)) {
			return errors.New("Destination verification failed")
		}
	}
	t.mu.Lock()
	t.rec.DoneBytes = offset + e.Size
	t.mu.Unlock()
	return nil
}
func verifyTreePlan(ctx context.Context, src drivers.Driver, r TransferRecord) error {
	root, e := transferStat(ctx, src, r.RemotePath)
	if e != nil {
		return e
	}
	if !root.IsDir {
		return errors.New("Source folder missing")
	}
	plan, _, e := collectTree(ctx, src, r.RemotePath)
	if e != nil {
		return e
	}
	if len(plan) != len(r.Tree) {
		return errors.New("Source folder changed")
	}
	for i, f := range plan {
		old := r.Tree[i]
		if f.Path != old.Path || f.ID != old.ID || f.Dir != old.Dir || f.Size != old.Size || !f.Modified.Equal(old.Modified) {
			return errors.New("Source folder changed")
		}
	}
	return nil
}
func (tm *TransferManager) runCrossTree(ctx context.Context, t *activeTransfer, src drivers.Driver, r TransferRecord) error {
	dst, err := tm.getDriver(r.TargetDriveID)
	if err != nil {
		return err
	}
	if err = verifyTreePlan(ctx, src, r); err != nil {
		return err
	}
	if err = ensureDirectory(ctx, dst, r.TargetPath); err != nil {
		return err
	}
	offset := int64(0)
	for _, e := range r.Tree {
		if err = pauseTransfer(ctx, t); err != nil {
			return err
		}
		target := remoteJoin(r.TargetPath, r.RemotePath, e.Path)
		if e.Dir {
			err = ensureDirectory(ctx, dst, target)
		} else {
			err = tm.copyTreeFile(ctx, t, src, dst, e, target, offset)
			offset += e.Size
		}
		if err != nil {
			return fmt.Errorf("%s: %w", e.Path, err)
		}
	}
	if err = verifyTreePlan(ctx, src, r); err != nil {
		return err
	}
	if !r.MoveSource {
		return nil
	}
	if src.Type() != "local" {
		return drivers.ErrUnsupported
	}
	if err = beginVerification(ctx, t); err != nil {
		return err
	}
	now, _, err := collectTree(ctx, src, r.RemotePath)
	if err != nil {
		return err
	}
	if len(now) != len(r.Tree) {
		return errors.New("Source folder changed; not removed")
	}
	for i, e := range now {
		before := r.Tree[i]
		if e.Path != before.Path || e.ID != before.ID || e.Dir != before.Dir || e.Size != before.Size || !e.Modified.Equal(before.Modified) {
			return errors.New("Source folder changed; not removed")
		}
		if !e.Dir {
			a, err := hashFull(ctx, src, e.Path)
			if err != nil {
				return err
			}
			b, err := hashFull(ctx, dst, remoteJoin(r.TargetPath, r.RemotePath, e.Path))
			if err != nil || a != b {
				return errors.New("Source/destination verification failed; not removed")
			}
		}
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return src.Delete(ctx, r.RemotePath, false)
}
func localTreePath(root, original, p string) (string, error) {
	rel := strings.TrimPrefix(p, original+"/")
	if rel == p || rel == "" {
		return "", drivers.ErrInvalidPath
	}
	cur := root
	for _, s := range strings.Split(rel, "/") {
		if !filepath.IsLocal(s) || s == "." || s == ".." || strings.ContainsAny(s, `\:*?"<>|`) || strings.HasSuffix(s, ".") || strings.HasSuffix(s, " ") {
			return "", drivers.ErrInvalidPath
		}
		cur = filepath.Join(cur, s)
		if f, e := os.Lstat(cur); e == nil && f.Mode()&os.ModeSymlink != 0 {
			return "", drivers.ErrInvalidPath
		} else if e != nil && !errors.Is(e, os.ErrNotExist) {
			return "", e
		}
	}
	return cur, nil
}
func treeStage(r TransferRecord) string {
	return filepath.Join(filepath.Dir(r.LocalPath), ".clouddeck_tmp_tree_"+r.ID)
}
func (tm *TransferManager) runDownloadTree(ctx context.Context, t *activeTransfer, src drivers.Driver, r TransferRecord) error {
	if !validDownloadID(r.ID) || !filepath.IsAbs(r.LocalPath) {
		return drivers.ErrInvalidPath
	}
	if _, e := os.Lstat(r.LocalPath); e == nil {
		return drivers.ErrAlreadyExists
	} else if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	if err := verifyTreePlan(ctx, src, r); err != nil {
		return err
	}
	stage := treeStage(r)
	if e := os.Mkdir(stage, 0700); e != nil && !errors.Is(e, os.ErrExist) {
		return e
	}
	if f, e := os.Lstat(stage); e != nil || !f.IsDir() || f.Mode()&os.ModeSymlink != 0 {
		return drivers.ErrInvalidPath
	}
	dst, err := drivers.NewLocalDriver(drivers.DriveConfig{RootPath: stage})
	if err != nil {
		return err
	}
	offset := int64(0)
	for _, e := range r.Tree {
		if err = pauseTransfer(ctx, t); err != nil {
			return err
		}
		target, err := localTreePath(stage, r.RemotePath, e.Path)
		if err != nil {
			return err
		}
		if e.Dir {
			if err = os.MkdirAll(target, 0755); err != nil {
				return err
			}
			continue
		}
		targetRemote := "/" + strings.TrimPrefix(e.Path, r.RemotePath+"/")
		if err = tm.copyTreeFile(ctx, t, src, dst, e, targetRemote, offset); err != nil {
			return fmt.Errorf("%s: %w", e.Path, err)
		}
		offset += e.Size
	}
	if err = beginVerification(ctx, t); err != nil {
		return err
	}
	if err = verifyTreePlan(ctx, src, r); err != nil {
		return err
	}
	// Ensure only manifest entries are published, even after a restart.
	actual, _, err := collectTree(ctx, dst, "/")
	if err != nil {
		return err
	}
	if len(actual) != len(r.Tree) {
		return errors.New("Unexpected staging entries; folder not published")
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return publishFolder(stage, r.LocalPath)
}
