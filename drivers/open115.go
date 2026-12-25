package drivers

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Official 115 Open Platform (open.115.com) documented endpoints.
// NEVER uses private cookies, undocumented endpoints, or VIP bypasses.
const (
	DefaultOpen115APIBase  = "https://proapi.115.com"
	DefaultOpen115AuthBase = "https://passportapi.115.com"
)

type Open115Driver struct {
	apiBase      string
	authBase     string
	appID        string
	accessToken  string
	refreshToken string
	tokenExpiry  int64
	client       *http.Client

	mu          sync.RWMutex
	pathToID    map[string]string
	pathToPick  map[string]string
	pathToSHA1  map[string]string
	onTokenSave func(accessToken, refreshToken string, expiry int64)
}

func NewOpen115Driver(cfg DriveConfig) (*Open115Driver, error) {
	apiBase := DefaultOpen115APIBase
	authBase := DefaultOpen115AuthBase
	if strings.TrimSpace(cfg.Endpoint) != "" {
		if err := ValidateEndpoint(cfg.Endpoint, cfg.AllowPrivate); err != nil {
			return nil, err
		}
		apiBase = strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/")
		authBase = apiBase
	}
	return &Open115Driver{
		apiBase:      apiBase,
		authBase:     authBase,
		appID:        strings.TrimSpace(cfg.AppID),
		accessToken:  strings.TrimSpace(cfg.AccessToken),
		refreshToken: strings.TrimSpace(cfg.RefreshToken),
		tokenExpiry:  cfg.TokenExpiry,
		client:       &http.Client{Timeout: 45 * time.Second},
		pathToID:     map[string]string{"/": "0"},
		pathToPick:   map[string]string{},
		pathToSHA1:   map[string]string{},
	}, nil
}

func (d *Open115Driver) Type() string { return "open115" }

// Open115DeviceAuth starts the official OAuth2 PKCE Device Code flow (passportapi.115.com/open/authDeviceCode).
type Open115DeviceAuth struct {
	UID          string `json:"uid"`
	Time         int64  `json:"time"`
	Sign         string `json:"sign"`
	QRCode       string `json:"qrcode"`
	CodeVerifier string `json:"codeVerifier"`
}

func GeneratePKCE() (verifier, challenge string) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		panic("csprng read failed: " + err.Error())
	}
	verifier = base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge
}

func RequestOpen115DeviceCode(ctx context.Context, authBase, appID string) (Open115DeviceAuth, error) {
	if strings.TrimSpace(appID) == "" {
		return Open115DeviceAuth{}, errors.New("115 Open Platform AppID is required (apply at https://open.115.com)")
	}
	if authBase == "" {
		authBase = DefaultOpen115AuthBase
	}
	verifier, challenge := GeneratePKCE()
	form := url.Values{
		"client_id":             {appID},
		"code_challenge":        {challenge},
		"code_challenge_method": {"sha256"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(authBase, "/")+"/open/authDeviceCode", strings.NewReader(form.Encode()))
	if err != nil {
		return Open115DeviceAuth{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return Open115DeviceAuth{}, err
	}
	defer resp.Body.Close()
	var parsed struct {
		State   int    `json:"state"`
		Message string `json:"message"`
		Data    struct {
			UID    string `json:"uid"`
			Time   int64  `json:"time"`
			Sign   string `json:"sign"`
			QRCode string `json:"qrcode"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return Open115DeviceAuth{}, err
	}
	if parsed.State != 1 && parsed.Data.UID == "" {
		return Open115DeviceAuth{}, fmt.Errorf("115 authDeviceCode error: %s", parsed.Message)
	}
	return Open115DeviceAuth{
		UID:          parsed.Data.UID,
		Time:         parsed.Data.Time,
		Sign:         parsed.Data.Sign,
		QRCode:       parsed.Data.QRCode,
		CodeVerifier: verifier,
	}, nil
}

func ExchangeOpen115DeviceToken(ctx context.Context, authBase, uid, codeVerifier string) (accessToken, refreshToken string, expiresIn int64, err error) {
	if authBase == "" {
		authBase = DefaultOpen115AuthBase
	}
	form := url.Values{
		"uid":           {uid},
		"code_verifier": {codeVerifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(authBase, "/")+"/open/deviceCodeToToken", strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return "", "", 0, err
	}
	defer resp.Body.Close()
	var parsed struct {
		State   int    `json:"state"`
		Message string `json:"message"`
		Data    struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			ExpiresIn    int64  `json:"expires_in"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", "", 0, err
	}
	if parsed.Data.AccessToken == "" {
		return "", "", 0, fmt.Errorf("115 token exchange pending or failed: %s", parsed.Message)
	}
	return parsed.Data.AccessToken, parsed.Data.RefreshToken, parsed.Data.ExpiresIn, nil
}

func (d *Open115Driver) ensureToken(ctx context.Context) error {
	d.mu.RLock()
	tok := d.accessToken
	ref := d.refreshToken
	exp := d.tokenExpiry
	d.mu.RUnlock()
	if tok == "" && ref == "" {
		return ErrUnauthorized
	}
	if tok != "" && (exp == 0 || time.Now().Unix() < exp-120) {
		return nil
	}
	if ref == "" {
		return nil
	}
	form := url.Values{"refresh_token": {ref}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.authBase+"/open/refreshToken", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := d.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var parsed struct {
		Data struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			ExpiresIn    int64  `json:"expires_in"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return err
	}
	if parsed.Data.AccessToken != "" {
		d.mu.Lock()
		d.accessToken = parsed.Data.AccessToken
		if parsed.Data.RefreshToken != "" {
			d.refreshToken = parsed.Data.RefreshToken
		}
		if parsed.Data.ExpiresIn > 0 {
			d.tokenExpiry = time.Now().Unix() + parsed.Data.ExpiresIn
		}
		cb := d.onTokenSave
		at, rt, ex := d.accessToken, d.refreshToken, d.tokenExpiry
		d.mu.Unlock()
		if cb != nil {
			cb(at, rt, ex)
		}
	}
	return nil
}

func (d *Open115Driver) apiDo(ctx context.Context, method, endpoint string, query url.Values, form url.Values) ([]byte, error) {
	if err := d.ensureToken(ctx); err != nil {
		return nil, err
	}
	u := d.apiBase + endpoint
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	d.mu.RLock()
	tok := d.accessToken
	d.mu.RUnlock()
	req.Header.Set("Authorization", "Bearer "+tok)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, ErrUnauthorized
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("115 open api %s failed: status %d", endpoint, resp.StatusCode)
	}
	return raw, nil
}

func (d *Open115Driver) Test(ctx context.Context) error {
	_, err := d.Quota(ctx)
	return err
}

func (d *Open115Driver) Quota(ctx context.Context) (QuotaInfo, error) {
	raw, err := d.apiDo(ctx, http.MethodGet, "/open/user/info", nil, nil)
	if err != nil {
		return QuotaInfo{}, err
	}
	var res struct {
		State   bool   `json:"state"`
		Message string `json:"message"`
		Data    struct {
			RtSpaceInfo struct {
				AllTotal struct {
					Size int64 `json:"size"`
				} `json:"all_total"`
				AllUsed struct {
					Size int64 `json:"size"`
				} `json:"all_use"`
				AllRemain struct {
					Size int64 `json:"size"`
				} `json:"all_remain"`
			} `json:"rt_space_info"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return QuotaInfo{}, err
	}
	sp := res.Data.RtSpaceInfo
	return QuotaInfo{
		Total: sp.AllTotal.Size,
		Used:  sp.AllUsed.Size,
		Free:  sp.AllRemain.Size,
	}, nil
}

func (d *Open115Driver) resolveID(ctx context.Context, vpath string) (string, error) {
	clean, err := CleanRemotePath(vpath)
	if err != nil {
		return "", err
	}
	d.mu.RLock()
	if id, ok := d.pathToID[clean]; ok {
		d.mu.RUnlock()
		return id, nil
	}
	d.mu.RUnlock()
	// Restore a synthetic search parent after application restart, so
	// queued downloads do not depend on the in-memory search cache.
	if strings.HasPrefix(clean, "/.clouddeck-search/") {
		tail := strings.TrimPrefix(clean, "/.clouddeck-search/")
		if !strings.Contains(tail, "/") {
			if raw, e := hex.DecodeString(tail); e == nil && len(raw) > 0 {
				return string(raw), nil
			}
		}
	}
	// Walk from root
	parts := strings.Split(strings.TrimPrefix(clean, "/"), "/")
	cur := "/"
	for _, seg := range parts {
		if seg == "" {
			continue
		}
		if _, err := d.List(ctx, cur); err != nil {
			return "", err
		}
		cur = path.Join(cur, seg)
	}
	d.mu.RLock()
	id, ok := d.pathToID[clean]
	d.mu.RUnlock()
	if !ok {
		return "", ErrNotFound
	}
	return id, nil
}

func (d *Open115Driver) List(ctx context.Context, dirPath string) ([]FileEntry, error) {
	clean, err := CleanRemotePath(dirPath)
	if err != nil {
		return nil, err
	}
	cid, err := d.resolveID(ctx, clean)
	if err != nil {
		return nil, err
	}

	const pageSize = 200
	const maxPages = 500
	var out []FileEntry
	offset := 0

	for page := 0; page < maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		raw, err := d.apiDo(ctx, http.MethodGet, "/open/ufile/files", url.Values{
			"cid":      {cid},
			"limit":    {strconv.Itoa(pageSize)},
			"offset":   {strconv.Itoa(offset)},
			"show_dir": {"1"},
		}, nil)
		if err != nil {
			return nil, err
		}
		var res struct {
			State   bool   `json:"state"`
			Message string `json:"message"`
			Count   int    `json:"count"`
			Data    []struct {
				FID  string `json:"fid"`
				PID  string `json:"pid"`
				FN   string `json:"fn"`
				FC   string `json:"fc"` // "0" folder, "1" file
				FS   int64  `json:"fs"`
				PC   string `json:"pc"` // pick_code
				SHA1 string `json:"sha1"`
				Upt  int64  `json:"upt"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, err
		}
		d.mu.Lock()
		for _, it := range res.Data {
			isDir := it.FC == "0"
			childPath := path.Join(clean, it.FN)
			d.pathToID[childPath] = it.FID
			if it.PC != "" {
				d.pathToPick[childPath] = it.PC
			}
			if it.SHA1 != "" {
				d.pathToSHA1[childPath] = strings.ToLower(strings.TrimSpace(it.SHA1))
			}
			cat, ext, mime := ClassifyFile(it.FN, isDir)
			mt := time.Time{}
			if it.Upt > 0 {
				mt = time.Unix(it.Upt, 0).UTC()
			}
			out = append(out, FileEntry{
				ID:       it.FID,
				Name:     it.FN,
				Path:     childPath,
				IsDir:    isDir,
				Size:     it.FS,
				ModTime:  mt,
				MimeType: mime,
				Category: cat,
				Ext:      ext,
				SHA1:     strings.ToLower(strings.TrimSpace(it.SHA1)),
			})
		}
		d.mu.Unlock()

		offset += len(res.Data)
		if len(res.Data) < pageSize || (res.Count > 0 && offset >= res.Count) {
			break
		}
	}
	return out, nil
}

func (d *Open115Driver) Stat(ctx context.Context, filePath string) (FileEntry, error) {
	clean, err := CleanRemotePath(filePath)
	if err != nil {
		return FileEntry{}, err
	}
	if clean == "/" {
		return FileEntry{ID: "0", Name: "/", Path: "/", IsDir: true, Category: "folder"}, nil
	}
	parent := path.Dir(clean)
	items, err := d.List(ctx, parent)
	if err != nil {
		return FileEntry{}, err
	}
	for _, it := range items {
		if it.Path == clean {
			return it, nil
		}
	}
	return FileEntry{}, ErrNotFound
}

func (d *Open115Driver) Mkdir(ctx context.Context, dirPath string) error {
	clean, err := CleanRemotePath(dirPath)
	if err != nil {
		return err
	}
	pid, err := d.resolveID(ctx, path.Dir(clean))
	if err != nil {
		return err
	}
	_, err = d.apiDo(ctx, http.MethodPost, "/open/folder/add", nil, url.Values{
		"pid":       {pid},
		"file_name": {path.Base(clean)},
	})
	return err
}

func (d *Open115Driver) Open(ctx context.Context, filePath string, offset, length int64) (io.ReadCloser, int64, string, error) {
	clean, err := CleanRemotePath(filePath)
	if err != nil {
		return nil, 0, "", err
	}
	d.mu.RLock()
	pc := d.pathToPick[clean]
	d.mu.RUnlock()
	if pc == "" {
		if _, err := d.Stat(ctx, clean); err != nil {
			return nil, 0, "", err
		}
		d.mu.RLock()
		pc = d.pathToPick[clean]
		d.mu.RUnlock()
	}
	if pc == "" {
		return nil, 0, "", ErrNotFound
	}
	raw, err := d.apiDo(ctx, http.MethodPost, "/open/ufile/downurl", nil, url.Values{"pick_code": {pc}})
	if err != nil {
		return nil, 0, "", err
	}
	var res struct {
		Data map[string]struct {
			FileSize int64 `json:"file_size"`
			URL      struct {
				URL string `json:"url"`
			} `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, 0, "", err
	}
	var dlURL string
	var fileSize int64
	for _, v := range res.Data {
		if v.URL.URL != "" {
			dlURL = v.URL.URL
			fileSize = v.FileSize
			break
		}
	}
	if dlURL == "" {
		return nil, 0, "", errors.New("115 open api did not return download url")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return nil, 0, "", err
	}
	if offset > 0 || length > 0 {
		if length > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, offset+length-1))
		} else {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		}
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, 0, "", err
	}
	if resp.StatusCode >= 400 {
		resp.Body.Close()
		return nil, 0, "", fmt.Errorf("115 download failed: status %d", resp.StatusCode)
	}
	if offset > 0 && (resp.StatusCode != http.StatusPartialContent || !strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", offset))) {
		resp.Body.Close()
		return nil, 0, "", fmt.Errorf("server does not support requested range")
	}
	if fileSize <= 0 {
		fileSize = resp.ContentLength
	}
	_, _, mime := ClassifyFile(path.Base(clean), false)
	return resp.Body, fileSize, mime, nil
}

func (d *Open115Driver) Upload(ctx context.Context, filePath string, r io.Reader, size int64) error {
	return errors.New("当前 115 开放平台直连驱动暂不支持上传或远程抓取到 115（需要官方开发者 upload_token 分片上传权限）；如需上传请改用 OpenList WebDAV 挂载或 115 官方客户端 / 115 Open Platform upload requires developer upload_token scope; mount via OpenList WebDAV or use the official 115 client")
}

func (d *Open115Driver) Rename(ctx context.Context, oldPath, newPath string) error {
	oldClean, err := CleanRemotePath(oldPath)
	if err != nil {
		return err
	}
	newClean, err := CleanRemotePath(newPath)
	if err != nil {
		return err
	}
	fid, err := d.resolveID(ctx, oldClean)
	if err != nil {
		return err
	}
	if _, err := d.apiDo(ctx, http.MethodPost, "/open/ufile/update", nil, url.Values{
		"file_id":   {fid},
		"file_name": {path.Base(newClean)},
	}); err != nil {
		return err
	}
	d.renameCachePrefix(oldClean, newClean)
	return nil
}

// renameCachePrefix 将旧路径及其子路径的缓存键迁移到新路径。
func (d *Open115Driver) renameCachePrefix(oldClean, newClean string) {
	migrate := func(m map[string]string) {
		if m == nil {
			return
		}
		prefix := oldClean + "/"
		updates := make(map[string]string)
		for k, v := range m {
			if k == oldClean {
				delete(m, k)
				updates[newClean] = v
			} else if strings.HasPrefix(k, prefix) {
				delete(m, k)
				updates[newClean+strings.TrimPrefix(k, oldClean)] = v
			}
		}
		for k, v := range updates {
			m[k] = v
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	migrate(d.pathToID)
	migrate(d.pathToPick)
	migrate(d.pathToSHA1)
}

func (d *Open115Driver) Move(ctx context.Context, srcPath, dstPath string) error {
	fid, err := d.resolveID(ctx, srcPath)
	if err != nil {
		return err
	}
	pid, err := d.resolveID(ctx, path.Dir(dstPath))
	if err != nil {
		return err
	}
	_, err = d.apiDo(ctx, http.MethodPost, "/open/ufile/move", nil, url.Values{
		"file_ids": {fid},
		"to_cid":   {pid},
	})
	return err
}

func (d *Open115Driver) Copy(ctx context.Context, srcPath, dstPath string) error {
	fid, err := d.resolveID(ctx, srcPath)
	if err != nil {
		return err
	}
	pid, err := d.resolveID(ctx, path.Dir(dstPath))
	if err != nil {
		return err
	}
	_, err = d.apiDo(ctx, http.MethodPost, "/open/ufile/copy", nil, url.Values{
		"file_id": {fid},
		"pid":     {pid},
	})
	return err
}

func (d *Open115Driver) Delete(ctx context.Context, filePath string, permanent bool) error {
	if permanent {
		return errors.New("115 开放平台删除接口仅支持移入回收站，如需永久删除请前往「回收站」页面操作 / 115 Open API delete moves items to trash; permanent deletion must be performed in Trash")
	}
	fid, err := d.resolveID(ctx, filePath)
	if err != nil {
		return err
	}
	_, err = d.apiDo(ctx, http.MethodPost, "/open/ufile/delete", nil, url.Values{
		"file_ids": {fid},
	})
	return err
}

func (d *Open115Driver) Search(ctx context.Context, query string, category string) ([]FileEntry, error) {
	const pageSize = 100
	const maxPages = 50
	var out []FileEntry
	offset := 0
	seenPaths := map[string]bool{}

	for page := 0; page < maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		raw, err := d.apiDo(ctx, http.MethodGet, "/open/ufile/search", url.Values{
			"search_value": {query},
			"limit":        {strconv.Itoa(pageSize)},
			"offset":       {strconv.Itoa(offset)},
		}, nil)
		if err != nil {
			return nil, err
		}
		var res struct {
			Count int `json:"count"`
			Data  []struct {
				FileID   string `json:"file_id"`
				ParentID string `json:"parent_id"`
				FileName string `json:"file_name"`
				FileSize int64  `json:"file_size"`
				Category string `json:"file_category"`
				PickCode string `json:"pick_code"`
				SHA1     string `json:"sha1"`
				Upt      string `json:"user_utime"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, err
		}
		d.mu.Lock()
		for _, it := range res.Data {
			isDir := it.Category == "0"
			cat, ext, mime := ClassifyFile(it.FileName, isDir)
			// Search results may be in unrelated folders with identical names.
			// Keep search aliases separate from real path cache entries.
			if it.FileID == "" || it.ParentID == "" || path.Base(it.FileName) != it.FileName || strings.Contains(it.FileName, "\\") || it.FileName == ".." || it.FileName == "." {
				continue
			}
			parent := "/.clouddeck-search/" + hex.EncodeToString([]byte(it.ParentID))
			vpath := path.Join(parent, it.FileName)
			if seenPaths[vpath] {
				continue
			}
			seenPaths[vpath] = true
			d.pathToID[parent] = it.ParentID
			if it.FileID != "" {
				d.pathToID[vpath] = it.FileID
			}
			if it.PickCode != "" {
				d.pathToPick[vpath] = it.PickCode
			}
			if it.SHA1 != "" {
				d.pathToSHA1[vpath] = strings.ToLower(strings.TrimSpace(it.SHA1))
			}
			if category != "" && category != "all" && cat != category {
				continue
			}
			ts, _ := strconv.ParseInt(it.Upt, 10, 64)
			out = append(out, FileEntry{
				ID:       it.FileID,
				Name:     it.FileName,
				Path:     vpath,
				IsDir:    isDir,
				Size:     it.FileSize,
				ModTime:  time.Unix(ts, 0).UTC(),
				MimeType: mime,
				Category: cat,
				Ext:      ext,
				SHA1:     strings.ToLower(strings.TrimSpace(it.SHA1)),
			})
		}
		d.mu.Unlock()

		offset += len(res.Data)
		if len(res.Data) < pageSize || (res.Count > 0 && offset >= res.Count) {
			break
		}
	}
	return out, nil
}

func (d *Open115Driver) ListTrash(ctx context.Context) ([]TrashItem, error) {
	const pageSize = 100
	const maxPages = 100
	var out []TrashItem
	offset := 0

	for page := 0; page < maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		raw, err := d.apiDo(ctx, http.MethodGet, "/open/rb/list", url.Values{
			"limit":  {strconv.Itoa(pageSize)},
			"offset": {strconv.Itoa(offset)},
		}, nil)
		if err != nil {
			return nil, err
		}
		var res struct {
			Count int `json:"count"`
			Data  []struct {
				ID       string `json:"id"`
				FileName string `json:"file_name"`
				FileSize int64  `json:"file_size"`
				Dtime    string `json:"dtime"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, err
		}
		for _, it := range res.Data {
			ts, _ := strconv.ParseInt(it.Dtime, 10, 64)
			out = append(out, TrashItem{
				ID:           it.ID,
				Name:         it.FileName,
				OriginalPath: "/" + it.FileName,
				Size:         it.FileSize,
				DeletedAt:    time.Unix(ts, 0).UTC(),
			})
		}
		offset += len(res.Data)
		if len(res.Data) < pageSize || (res.Count > 0 && offset >= res.Count) {
			break
		}
	}
	return out, nil
}

func (d *Open115Driver) RestoreTrash(ctx context.Context, trashID string) error {
	_, err := d.apiDo(ctx, http.MethodPost, "/open/rb/revert", nil, url.Values{"tid": {trashID}})
	return err
}

func (d *Open115Driver) DeleteTrash(ctx context.Context, trashID string) error {
	_, err := d.apiDo(ctx, http.MethodPost, "/open/rb/del", nil, url.Values{"tid": {trashID}})
	return err
}

func (d *Open115Driver) EmptyTrash(ctx context.Context) error {
	items, err := d.ListTrash(ctx)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return nil
	}
	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	_, err = d.apiDo(ctx, http.MethodPost, "/open/rb/del", nil, url.Values{"tid": {strings.Join(ids, ",")}})
	return err
}

// Hash reuses the SHA-1 metadata already returned by 115 listings/search whenever available,
// avoiding full-file downloads over the network.
func (d *Open115Driver) Hash(ctx context.Context, filePath string) (HashResult, error) {
	clean, err := CleanRemotePath(filePath)
	if err != nil {
		return HashResult{}, err
	}
	d.mu.RLock()
	sha1 := d.pathToSHA1[clean]
	d.mu.RUnlock()
	if sha1 == "" {
		if st, err := d.Stat(ctx, clean); err == nil && st.SHA1 != "" {
			sha1 = st.SHA1
		}
	}
	if sha1 != "" {
		return HashResult{SHA1: sha1}, nil
	}
	rc, _, _, err := d.Open(ctx, clean, 0, 0)
	if err != nil {
		return HashResult{}, err
	}
	defer rc.Close()
	return ComputeHashes(rc)
}
