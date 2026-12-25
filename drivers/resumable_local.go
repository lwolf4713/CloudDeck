package drivers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// A stable private temporary object and verified prefix allow retry to continue
// across a process restart, without replacing an existing destination.
func (d *LocalDriver) UploadResumable(ctx context.Context, dst, id string, src io.ReadSeeker, size int64, wrap func(io.Reader, int64) io.Reader) error {
	full, _, err := d.resolve(dst)
	if err != nil {
		return err
	}
	if _, e := os.Lstat(full); e == nil {
		return ErrAlreadyExists
	} else if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	stage, err := d.uploadCheckpoint(full, id)
	if err != nil {
		return err
	}
	if st, e := os.Lstat(stage); e == nil && !st.Mode().IsRegular() {
		return ErrInvalidPath
	} else if e != nil && !errors.Is(e, os.ErrNotExist) {
		return e
	}
	f, err := os.OpenFile(stage, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	offset := info.Size()
	if offset > size {
		if err = f.Truncate(0); err != nil {
			return err
		}
		offset = 0
	}
	if _, err = src.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if offset > 0 {
		a, b := sha256.New(), sha256.New()
		if _, err = io.CopyN(a, src, offset); err != nil {
			return err
		}
		if _, err = io.CopyN(b, f, offset); err != nil {
			return err
		}
		if string(a.Sum(nil)) != string(b.Sum(nil)) {
			if err = f.Truncate(0); err != nil {
				return err
			}
			offset = 0
		}
	}
	if _, err = src.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	if _, err = f.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(wrap(src, offset), size-offset+1))
	if err != nil {
		_ = f.Sync()
		return err
	}
	if n+offset != size {
		if n+offset > size {
			_ = f.Truncate(0)
		}
		return io.ErrUnexpectedEOF
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = os.Link(stage, full); err != nil {
		return err
	}
	_ = os.Remove(stage)
	return nil
}
func (d *LocalDriver) uploadCheckpoint(full, id string) (string, error) {
	if !strings.HasPrefix(id, "ul-") {
		return "", ErrInvalidPath
	}
	v, e := hex.DecodeString(strings.TrimPrefix(id, "ul-"))
	if e != nil || len(v) != 6 {
		return "", ErrInvalidPath
	}
	return filepath.Join(filepath.Dir(full), ".clouddeck_tmp_"+id+".part"), nil
}
func (d *LocalDriver) ForgetUploadCheckpoint(dst, id string) error {
	full, _, e := d.resolve(dst)
	if e != nil {
		return e
	}
	p, e := d.uploadCheckpoint(full, id)
	if e != nil {
		return e
	}
	st, e := os.Lstat(p)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	if !st.Mode().IsRegular() {
		return ErrInvalidPath
	}
	return os.Remove(p)
}
