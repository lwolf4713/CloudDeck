package drivers

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

type WebDAVDriver struct {
	endpoint string
	basePath string
	username string
	password string
	client   *http.Client
}

func NewWebDAVDriver(cfg DriveConfig) (*WebDAVDriver, error) {
	if err := ValidateEndpoint(cfg.Endpoint, cfg.AllowPrivate); err != nil {
		return nil, err
	}
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/"))
	if err != nil {
		return nil, err
	}
	return &WebDAVDriver{
		endpoint: u.String(),
		basePath: strings.TrimRight(u.Path, "/"),
		username: cfg.Username,
		password: cfg.Password,
		client:   &http.Client{Timeout: 60 * time.Second},
	}, nil
}

func (d *WebDAVDriver) Type() string { return "webdav" }

func (d *WebDAVDriver) fullURL(vpath string) (string, string, error) {
	clean, err := CleanRemotePath(vpath)
	if err != nil {
		return "", "", err
	}
	parts := strings.Split(strings.TrimPrefix(clean, "/"), "/")
	enc := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			enc = append(enc, url.PathEscape(p))
		}
	}
	u := d.endpoint
	if len(enc) > 0 {
		u += "/" + strings.Join(enc, "/")
	} else {
		u += "/"
	}
	return u, clean, nil
}

func (d *WebDAVDriver) doReq(ctx context.Context, method, rawURL string, body io.Reader, headers map[string]string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	if d.username != "" || d.password != "" {
		req.SetBasicAuth(d.username, d.password)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return d.client.Do(req)
}

func (d *WebDAVDriver) Test(ctx context.Context) error {
	_, err := d.List(ctx, "/")
	return err
}

func (d *WebDAVDriver) Quota(ctx context.Context) (QuotaInfo, error) {
	u, _, err := d.fullURL("/")
	if err != nil {
		return QuotaInfo{}, err
	}
	propBody := `<?xml version="1.0" encoding="utf-8"?><D:propfind xmlns:D="DAV:"><D:prop><D:quota-available-bytes/><D:quota-used-bytes/></D:prop></D:propfind>`
	resp, err := d.doReq(ctx, "PROPFIND", u, strings.NewReader(propBody), map[string]string{
		"Depth":        "0",
		"Content-Type": "application/xml; charset=utf-8",
	})
	if err != nil {
		return QuotaInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return QuotaInfo{}, nil
	}
	var ms davMultistatus
	if err := xml.NewDecoder(resp.Body).Decode(&ms); err != nil || len(ms.Responses) == 0 {
		return QuotaInfo{}, nil
	}
	for _, ps := range ms.Responses[0].PropStats {
		used := ps.Prop.QuotaUsed
		avail := ps.Prop.QuotaAvailable
		if used > 0 || avail > 0 {
			return QuotaInfo{Total: used + avail, Used: used, Free: avail}, nil
		}
	}
	return QuotaInfo{}, nil
}

type davMultistatus struct {
	Responses []davResponse `xml:"response"`
}
type davResponse struct {
	Href      string        `xml:"href"`
	PropStats []davPropStat `xml:"propstat"`
}
type davPropStat struct {
	Prop   davProp `xml:"prop"`
	Status string  `xml:"status"`
}
type davProp struct {
	DisplayName    string          `xml:"displayname"`
	ContentLength  int64           `xml:"getcontentlength"`
	LastModified   string          `xml:"getlastmodified"`
	ContentType    string          `xml:"getcontenttype"`
	ResourceType   davResourceType `xml:"resourcetype"`
	QuotaUsed      int64           `xml:"quota-used-bytes"`
	QuotaAvailable int64           `xml:"quota-available-bytes"`
}
type davResourceType struct {
	Collection *struct{} `xml:"collection"`
}

func (d *WebDAVDriver) propfind(ctx context.Context, vpath, depth string) ([]FileEntry, error) {
	u, clean, err := d.fullURL(vpath)
	if err != nil {
		return nil, err
	}
	propBody := `<?xml version="1.0" encoding="utf-8"?><D:propfind xmlns:D="DAV:"><D:prop><D:displayname/><D:getcontentlength/><D:getlastmodified/><D:getcontenttype/><D:resourcetype/></D:prop></D:propfind>`
	resp, err := d.doReq(ctx, "PROPFIND", u, strings.NewReader(propBody), map[string]string{
		"Depth":        depth,
		"Content-Type": "application/xml; charset=utf-8",
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, ErrUnauthorized
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("webdav PROPFIND failed: status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	var ms davMultistatus
	if err := xml.Unmarshal(raw, &ms); err != nil {
		return nil, err
	}
	out := make([]FileEntry, 0, len(ms.Responses))
	for _, r := range ms.Responses {
		hrefPath := r.Href
		if parsed, err := url.Parse(hrefPath); err == nil {
			hrefPath = parsed.Path
		}
		if decoded, err := url.PathUnescape(hrefPath); err == nil {
			hrefPath = decoded
		}
		if d.basePath != "" && strings.HasPrefix(hrefPath, d.basePath) {
			hrefPath = strings.TrimPrefix(hrefPath, d.basePath)
		}
		entryPath, err := CleanRemotePath(hrefPath)
		if err != nil {
			continue
		}
		if depth == "1" && entryPath == clean {
			continue
		}
		var prop davProp
		for _, ps := range r.PropStats {
			if strings.Contains(ps.Status, "200") || prop.LastModified == "" {
				prop = ps.Prop
				if strings.Contains(ps.Status, "200") {
					break
				}
			}
		}
		isDir := prop.ResourceType.Collection != nil || strings.HasSuffix(r.Href, "/")
		name := path.Base(entryPath)
		if name == "/" || name == "." {
			name = prop.DisplayName
		}
		modTime := time.Time{}
		if prop.LastModified != "" {
			if t, err := http.ParseTime(prop.LastModified); err == nil {
				modTime = t.UTC()
			} else if t, err := time.Parse(time.RFC3339, prop.LastModified); err == nil {
				modTime = t.UTC()
			}
		}
		cat, ext, mime := ClassifyFile(name, isDir)
		if prop.ContentType != "" && !isDir {
			mime = prop.ContentType
		}
		size := prop.ContentLength
		if isDir {
			size = 0
		}
		out = append(out, FileEntry{
			ID:       entryPath,
			Name:     name,
			Path:     entryPath,
			IsDir:    isDir,
			Size:     size,
			ModTime:  modTime,
			MimeType: mime,
			Category: cat,
			Ext:      ext,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func (d *WebDAVDriver) List(ctx context.Context, dirPath string) ([]FileEntry, error) {
	return d.propfind(ctx, dirPath, "1")
}

func (d *WebDAVDriver) Stat(ctx context.Context, filePath string) (FileEntry, error) {
	items, err := d.propfind(ctx, filePath, "0")
	if err != nil {
		return FileEntry{}, err
	}
	if len(items) == 0 {
		return FileEntry{}, ErrNotFound
	}
	return items[0], nil
}

func (d *WebDAVDriver) Mkdir(ctx context.Context, dirPath string) error {
	u, _, err := d.fullURL(dirPath)
	if err != nil {
		return err
	}
	resp, err := d.doReq(ctx, "MKCOL", u, nil, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusMethodNotAllowed {
		return fmt.Errorf("webdav MKCOL failed: status %d", resp.StatusCode)
	}
	return nil
}

func (d *WebDAVDriver) Open(ctx context.Context, filePath string, offset, length int64) (io.ReadCloser, int64, string, error) {
	u, _, err := d.fullURL(filePath)
	if err != nil {
		return nil, 0, "", err
	}
	headers := map[string]string{}
	if offset > 0 || length > 0 {
		if length > 0 {
			headers["Range"] = fmt.Sprintf("bytes=%d-%d", offset, offset+length-1)
		} else {
			headers["Range"] = fmt.Sprintf("bytes=%d-", offset)
		}
	}
	resp, err := d.doReq(ctx, http.MethodGet, u, nil, headers)
	if err != nil {
		return nil, 0, "", err
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, 0, "", ErrNotFound
	}
	if resp.StatusCode >= 400 {
		resp.Body.Close()
		return nil, 0, "", fmt.Errorf("webdav GET failed: status %d", resp.StatusCode)
	}
	if offset > 0 && (resp.StatusCode != http.StatusPartialContent || !strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", offset))) {
		resp.Body.Close()
		return nil, 0, "", fmt.Errorf("server does not support requested range")
	}
	total := resp.ContentLength
	if cr := resp.Header.Get("Content-Range"); cr != "" {
		if idx := strings.LastIndex(cr, "/"); idx > 0 {
			if n, err := strconv.ParseInt(cr[idx+1:], 10, 64); err == nil {
				total = n
			}
		}
	}
	mime := resp.Header.Get("Content-Type")
	if mime == "" {
		_, _, mime = ClassifyFile(path.Base(filePath), false)
	}
	return resp.Body, total, mime, nil
}

func (d *WebDAVDriver) Upload(ctx context.Context, filePath string, r io.Reader, size int64) error {
	u, _, err := d.fullURL(filePath)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, r)
	if err != nil {
		return err
	}
	if size >= 0 {
		req.ContentLength = size
	}
	if d.username != "" || d.password != "" {
		req.SetBasicAuth(d.username, d.password)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("webdav PUT failed: status %d", resp.StatusCode)
	}
	return nil
}

func (d *WebDAVDriver) Rename(ctx context.Context, oldPath, newPath string) error {
	return d.Move(ctx, oldPath, newPath)
}

func (d *WebDAVDriver) Move(ctx context.Context, srcPath, dstPath string) error {
	srcU, _, err := d.fullURL(srcPath)
	if err != nil {
		return err
	}
	dstU, _, err := d.fullURL(dstPath)
	if err != nil {
		return err
	}
	resp, err := d.doReq(ctx, "MOVE", srcU, nil, map[string]string{
		"Destination": dstU,
		"Overwrite":   "T",
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("webdav MOVE failed: status %d", resp.StatusCode)
	}
	return nil
}

func (d *WebDAVDriver) Copy(ctx context.Context, srcPath, dstPath string) error {
	srcU, _, err := d.fullURL(srcPath)
	if err != nil {
		return err
	}
	dstU, _, err := d.fullURL(dstPath)
	if err != nil {
		return err
	}
	resp, err := d.doReq(ctx, "COPY", srcU, nil, map[string]string{
		"Destination": dstU,
		"Overwrite":   "T",
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("webdav COPY failed: status %d", resp.StatusCode)
	}
	return nil
}

func (d *WebDAVDriver) Delete(ctx context.Context, filePath string, permanent bool) error {
	u, _, err := d.fullURL(filePath)
	if err != nil {
		return err
	}
	resp, err := d.doReq(ctx, http.MethodDelete, u, nil, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("webdav DELETE failed: status %d", resp.StatusCode)
	}
	return nil
}

func (d *WebDAVDriver) Search(ctx context.Context, query string, category string) ([]FileEntry, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	catFilter := strings.ToLower(strings.TrimSpace(category))
	var out []FileEntry
	queue := []string{"/"}
	visited := 0
	for len(queue) > 0 && visited < 40 && len(out) < 500 {
		dir := queue[0]
		queue = queue[1:]
		visited++
		items, err := d.List(ctx, dir)
		if err != nil {
			return out, err
		}
		for _, it := range items {
			if it.IsDir {
				queue = append(queue, it.Path)
			}
			if catFilter != "" && catFilter != "all" && it.Category != catFilter {
				continue
			}
			if q != "" && !strings.Contains(strings.ToLower(it.Name), q) {
				continue
			}
			out = append(out, it)
		}
	}
	return out, nil
}

func (d *WebDAVDriver) ListTrash(ctx context.Context) ([]TrashItem, error) { return []TrashItem{}, nil }
func (d *WebDAVDriver) RestoreTrash(ctx context.Context, trashID string) error {
	return ErrUnsupported
}
func (d *WebDAVDriver) DeleteTrash(ctx context.Context, trashID string) error { return ErrUnsupported }
func (d *WebDAVDriver) EmptyTrash(ctx context.Context) error                  { return ErrUnsupported }

func (d *WebDAVDriver) Hash(ctx context.Context, filePath string) (HashResult, error) {
	rc, _, _, err := d.Open(ctx, filePath, 0, 0)
	if err != nil {
		return HashResult{}, err
	}
	defer rc.Close()
	return ComputeHashes(rc)
}

var _ = bytes.NewReader
