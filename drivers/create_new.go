package drivers

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// NewFileWriter is deliberately separate from Upload: copying between drives
// must never silently overwrite an existing destination.
type NewFileWriter interface {
	UploadNew(ctx context.Context, dst string, r io.Reader, size int64) error
}

func (d *LocalDriver) UploadNew(ctx context.Context, dst string, r io.Reader, size int64) error {
	full, _, err := d.resolve(dst)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(full), ".clouddeck_tmp_*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	n, err := io.Copy(tmp, r)
	if err != nil {
		return err
	}
	if n != size {
		return io.ErrUnexpectedEOF
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	// Hard-link publication is atomic and fails rather than replacing a name.
	// Filesystems without hard-link support fail safely.
	return os.Link(tmp.Name(), full)
}

func (d *WebDAVDriver) UploadNew(ctx context.Context, dst string, r io.Reader, size int64) error {
	// The destination is protected by MOVE Overwrite:F rather than a separate
	// stat/PUT race. Upload to a fresh random name first.
	id, err := newTransferName()
	if err != nil {
		return err
	}
	temp := path.Join(path.Dir(dst), ".clouddeck_tmp_"+id)
	tu, _, err := d.fullURL(temp)
	if err != nil {
		return err
	}
	du, _, err := d.fullURL(dst)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, tu, r)
	if err != nil {
		return err
	}
	if size == 0 {
		req.Body = http.NoBody
	}
	req.ContentLength = size
	req.Header.Set("If-None-Match", "*")
	if d.username != "" || d.password != "" {
		req.SetBasicAuth(d.username, d.password)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusPreconditionFailed {
		return ErrAlreadyExists
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("staging PUT: status %d", resp.StatusCode)
	}
	// Do not delete a staging name when creation itself was not confirmed.
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = d.Delete(cleanup, temp, true)
	}()
	st, err := d.Stat(ctx, temp)
	if err != nil {
		return err
	}
	if st.IsDir || st.Size != size {
		return errors.New("staged file size mismatch")
	}
	resp, err = d.doReq(ctx, "MOVE", tu, nil, map[string]string{"Destination": du, "Overwrite": "F"})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusPreconditionFailed {
		return ErrAlreadyExists
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("publish MOVE: status %d", resp.StatusCode)
	}
	return nil
}

const MaxSafeS3Upload int64 = 5 * 1024 * 1024 * 1024

func (d *S3Driver) UploadNew(ctx context.Context, dst string, r io.Reader, size int64) error {
	if size < 0 || size > MaxSafeS3Upload {
		return errors.New("S3 单文件跨盘传输暂限 5 GiB")
	}
	clean, err := CleanRemotePath(dst)
	if err != nil {
		return err
	}
	// Spool to a private temporary file, not unbounded RAM. S3 signs the payload hash.
	f, err := os.CreateTemp("", "clouddeck-s3-*.part")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(r, size+1))
	if err != nil {
		return err
	}
	if n != size {
		return io.ErrUnexpectedEOF
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	_, _, mime := ClassifyFile(path.Base(clean), false)
	client := *d.client
	client.Timeout = 30 * time.Minute
	resp, err := d.signAndDoReader(ctx, http.MethodPut, strings.TrimPrefix(clean, "/"), nil, f, size, hex.EncodeToString(h.Sum(nil)), map[string]string{"Content-Type": mime, "If-None-Match": "*"}, &client)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusPreconditionFailed || resp.StatusCode == http.StatusConflict {
		return ErrAlreadyExists
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("conditional S3 PUT: status %d", resp.StatusCode)
	}
	return nil
}

func newTransferName() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
