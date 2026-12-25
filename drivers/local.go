package drivers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const localTrashDirName = ".clouddeck_trash"

type LocalDriver struct {
	root    string
	trashMu sync.Mutex
}

func NewLocalDriver(cfg DriveConfig) (*LocalDriver, error) {
	if strings.TrimSpace(cfg.RootPath) == "" {
		return nil, errors.New("local drive rootPath is required")
	}
	abs, err := filepath.Abs(cfg.RootPath)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, err
	}
	realRoot, err := filepath.EvalSymlinks(abs)
	if err != nil {
		realRoot = abs
	}
	return &LocalDriver{root: realRoot}, nil
}

func (d *LocalDriver) Type() string { return "local" }

// resolve safely maps a virtual path (e.g. "/docs/a.txt") inside d.root, rejecting traversal or symlink escapes.
func (d *LocalDriver) resolve(vpath string) (string, string, error) {
	clean, err := CleanRemotePath(vpath)
	if err != nil {
		return "", "", err
	}
	rel := strings.TrimPrefix(clean, "/")
	if rel == localTrashDirName || strings.HasPrefix(rel, localTrashDirName+"/") {
		return "", "", ErrInvalidPath
	}
	full := filepath.Join(d.root, filepath.FromSlash(rel))
	if !isWithin(d.root, full) {
		return "", "", ErrInvalidPath
	}
	// Check symlink escape on existing path or deepest existing ancestor
	check := full
	for {
		if realP, err := filepath.EvalSymlinks(check); err == nil {
			if !isWithin(d.root, realP) {
				return "", "", ErrInvalidPath
			}
			break
		}
		parent := filepath.Dir(check)
		if parent == check {
			break
		}
		check = parent
	}
	return full, clean, nil
}

func isWithin(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (d *LocalDriver) Test(ctx context.Context) error {
	info, err := os.Stat(d.root)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("rootPath is not a directory")
	}
	return nil
}

func (d *LocalDriver) Quota(ctx context.Context) (QuotaInfo, error) {
	return diskQuota(d.root)
}

func (d *LocalDriver) entryFromInfo(vpath string, info os.FileInfo) FileEntry {
	cat, ext, mime := ClassifyFile(info.Name(), info.IsDir())
	size := info.Size()
	if info.IsDir() {
		size = 0
	}
	return FileEntry{
		ID:       vpath,
		Name:     info.Name(),
		Path:     vpath,
		IsDir:    info.IsDir(),
		Size:     size,
		ModTime:  info.ModTime().UTC(),
		MimeType: mime,
		Category: cat,
		Ext:      ext,
	}
}

func (d *LocalDriver) List(ctx context.Context, dirPath string) ([]FileEntry, error) {
	full, clean, err := d.resolve(dirPath)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(full)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	out := make([]FileEntry, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if name == localTrashDirName || strings.HasPrefix(name, ".clouddeck_tmp_") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		childPath := path.Join(clean, name)
		out = append(out, d.entryFromInfo(childPath, info))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func (d *LocalDriver) Stat(ctx context.Context, filePath string) (FileEntry, error) {
	full, clean, err := d.resolve(filePath)
	if err != nil {
		return FileEntry{}, err
	}
	info, err := os.Stat(full)
	if err != nil {
		if os.IsNotExist(err) {
			return FileEntry{}, ErrNotFound
		}
		return FileEntry{}, err
	}
	return d.entryFromInfo(clean, info), nil
}

func (d *LocalDriver) Mkdir(ctx context.Context, dirPath string) error {
	full, _, err := d.resolve(dirPath)
	if err != nil {
		return err
	}
	return os.MkdirAll(full, 0o755)
}

type limitedFileReader struct {
	f *os.File
	r io.Reader
}

func (l *limitedFileReader) Read(p []byte) (int, error) { return l.r.Read(p) }
func (l *limitedFileReader) Close() error               { return l.f.Close() }

func (d *LocalDriver) Open(ctx context.Context, filePath string, offset, length int64) (io.ReadCloser, int64, string, error) {
	full, _, err := d.resolve(filePath)
	if err != nil {
		return nil, 0, "", err
	}
	f, err := os.Open(full)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, "", ErrNotFound
		}
		return nil, 0, "", err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, "", err
	}
	if info.IsDir() {
		f.Close()
		return nil, 0, "", errors.New("cannot open directory as file")
	}
	_, _, mime := ClassifyFile(info.Name(), false)
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			f.Close()
			return nil, 0, "", err
		}
	}
	if length > 0 {
		return &limitedFileReader{f: f, r: io.LimitReader(f, length)}, info.Size(), mime, nil
	}
	return f, info.Size(), mime, nil
}

func (d *LocalDriver) Upload(ctx context.Context, filePath string, r io.Reader, size int64) error {
	full, _, err := d.resolve(filePath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(full), ".clouddeck_tmp_*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			tmp.Close()
			os.Remove(tmpPath)
		}
	}()
	buf := make([]byte, 64*1024)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		n, rerr := r.Read(buf)
		if n > 0 {
			if _, werr := tmp.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, full); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (d *LocalDriver) Rename(ctx context.Context, oldPath, newPath string) error {
	return d.Move(ctx, oldPath, newPath)
}

func (d *LocalDriver) Move(ctx context.Context, srcPath, dstPath string) error {
	src, _, err := d.resolve(srcPath)
	if err != nil {
		return err
	}
	dst, _, err := d.resolve(dstPath)
	if err != nil {
		return err
	}
	if src == dst {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.Rename(src, dst)
}

func (d *LocalDriver) Copy(ctx context.Context, srcPath, dstPath string) error {
	src, _, err := d.resolve(srcPath)
	if err != nil {
		return err
	}
	dst, _, err := d.resolve(dstPath)
	if err != nil {
		return err
	}
	return copyRecursive(ctx, src, dst)
}

func copyRecursive(ctx context.Context, src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if info.IsDir() {
		if err := os.MkdirAll(dst, info.Mode()); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := copyRecursive(ctx, filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func (d *LocalDriver) trashDir() string {
	return filepath.Join(d.root, localTrashDirName)
}

func (d *LocalDriver) trashMetaPath() string {
	return filepath.Join(d.trashDir(), "meta.json")
}

func (d *LocalDriver) loadTrashMetaLocked() ([]TrashItem, error) {
	b, err := os.ReadFile(d.trashMetaPath())
	if err != nil {
		if os.IsNotExist(err) {
			return []TrashItem{}, nil
		}
		return nil, err
	}
	var items []TrashItem
	if err := json.Unmarshal(b, &items); err != nil {
		return []TrashItem{}, nil
	}
	return items, nil
}

func (d *LocalDriver) saveTrashMetaLocked(items []TrashItem) error {
	if err := os.MkdirAll(d.trashDir(), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return err
	}
	tmp := d.trashMetaPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, d.trashMetaPath())
}

func randomID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (d *LocalDriver) Delete(ctx context.Context, filePath string, permanent bool) error {
	full, clean, err := d.resolve(filePath)
	if err != nil {
		return err
	}
	if clean == "/" {
		return ErrInvalidPath
	}
	info, err := os.Stat(full)
	if err != nil {
		if os.IsNotExist(err) {
			return ErrNotFound
		}
		return err
	}
	if permanent {
		return os.RemoveAll(full)
	}
	d.trashMu.Lock()
	defer d.trashMu.Unlock()
	if err := os.MkdirAll(d.trashDir(), 0o755); err != nil {
		return err
	}
	items, err := d.loadTrashMetaLocked()
	if err != nil {
		return err
	}
	id := randomID()
	dst := filepath.Join(d.trashDir(), id)
	if err := os.Rename(full, dst); err != nil {
		return err
	}
	size := info.Size()
	if info.IsDir() {
		size = dirSize(dst)
	}
	items = append(items, TrashItem{
		ID:           id,
		Name:         info.Name(),
		OriginalPath: clean,
		IsDir:        info.IsDir(),
		Size:         size,
		DeletedAt:    time.Now().UTC(),
	})
	if err := d.saveTrashMetaLocked(items); err != nil {
		if _, statErr := os.Lstat(full); os.IsNotExist(statErr) {
			if rollback := os.Rename(dst, full); rollback != nil {
				return errors.Join(err, rollback)
			}
		}
		return err
	}
	return nil
}

func dirSize(p string) int64 {
	var total int64
	_ = filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

func (d *LocalDriver) ListTrash(ctx context.Context) ([]TrashItem, error) {
	d.trashMu.Lock()
	defer d.trashMu.Unlock()
	items, err := d.loadTrashMetaLocked()
	if err != nil {
		return nil, err
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].DeletedAt.After(items[j].DeletedAt)
	})
	return items, nil
}

func (d *LocalDriver) RestoreTrash(ctx context.Context, trashID string) error {
	d.trashMu.Lock()
	defer d.trashMu.Unlock()
	items, err := d.loadTrashMetaLocked()
	if err != nil {
		return err
	}
	idx := -1
	for i, it := range items {
		if it.ID == trashID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return ErrNotFound
	}
	it := items[idx]
	src := filepath.Join(d.trashDir(), it.ID)
	dst, _, err := d.resolve(it.OriginalPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(dst); err == nil {
		ext := filepath.Ext(dst)
		base := strings.TrimSuffix(dst, ext)
		dst = base + "_restored_" + it.ID[:4] + ext
	}
	if err := os.Rename(src, dst); err != nil {
		return err
	}
	items = append(items[:idx], items[idx+1:]...)
	return d.saveTrashMetaLocked(items)
}

func (d *LocalDriver) DeleteTrash(ctx context.Context, trashID string) error {
	d.trashMu.Lock()
	defer d.trashMu.Unlock()
	items, err := d.loadTrashMetaLocked()
	if err != nil {
		return err
	}
	idx := -1
	for i, it := range items {
		if it.ID == trashID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return ErrNotFound
	}
	_ = os.RemoveAll(filepath.Join(d.trashDir(), trashID))
	items = append(items[:idx], items[idx+1:]...)
	return d.saveTrashMetaLocked(items)
}

func (d *LocalDriver) EmptyTrash(ctx context.Context) error {
	d.trashMu.Lock()
	defer d.trashMu.Unlock()
	if err := os.RemoveAll(d.trashDir()); err != nil {
		return err
	}
	return nil
}

func (d *LocalDriver) Search(ctx context.Context, query string, category string) ([]FileEntry, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	catFilter := strings.ToLower(strings.TrimSpace(category))
	var results []FileEntry
	err := filepath.WalkDir(d.root, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if p == d.root {
			return nil
		}
		name := de.Name()
		if name == localTrashDirName || strings.HasPrefix(name, ".clouddeck_tmp_") {
			if de.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(d.root, p)
		if err != nil {
			return nil
		}
		vpath := "/" + filepath.ToSlash(rel)
		info, err := de.Info()
		if err != nil {
			return nil
		}
		entry := d.entryFromInfo(vpath, info)
		if catFilter != "" && catFilter != "all" && entry.Category != catFilter {
			return nil
		}
		if q != "" && !strings.Contains(strings.ToLower(entry.Name), q) && !strings.Contains(strings.ToLower(entry.Ext), q) {
			return nil
		}
		results = append(results, entry)
		if len(results) >= 2000 {
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil && !errors.Is(err, filepath.SkipAll) {
		return nil, err
	}
	return results, nil
}

func (d *LocalDriver) Hash(ctx context.Context, filePath string) (HashResult, error) {
	rc, _, _, err := d.Open(ctx, filePath, 0, 0)
	if err != nil {
		return HashResult{}, err
	}
	defer rc.Close()
	return ComputeHashes(rc)
}

// Reject symbolic links and hidden transfer/private folders rather than silently
// omitting them in a recursive transfer (especially a move).
func (d *LocalDriver) ValidateTransferTree(ctx context.Context, p string) error {
	full, _, e := d.resolve(p)
	if e != nil {
		return e
	}
	count := 0
	return filepath.WalkDir(full, func(name string, de fs.DirEntry, e error) error {
		count++
		if count > 5001 {
			return errors.New("Folder exceeds 5000 entries")
		}
		if e != nil {
			return e
		}
		if e = ctx.Err(); e != nil {
			return e
		}
		if de.Type()&os.ModeSymlink != 0 {
			return errors.New("Symbolic links in folder transfers are not supported")
		}
		if name != full && (de.Name() == localTrashDirName || strings.HasPrefix(de.Name(), ".clouddeck_tmp_") || strings.HasPrefix(de.Name(), ".clouddeck-download-")) {
			return errors.New("Folder contains private transfer data")
		}
		return nil
	})
}
