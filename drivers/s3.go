package drivers

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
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

type S3Driver struct {
	endpoint  string
	region    string
	bucket    string
	accessKey string
	secretKey string
	pathStyle bool
	client    *http.Client
}

func NewS3Driver(cfg DriveConfig) (*S3Driver, error) {
	if err := ValidateEndpoint(cfg.Endpoint, cfg.AllowPrivate); err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.Bucket) == "" {
		return nil, errors.New("S3 bucket is required")
	}
	region := strings.TrimSpace(cfg.Region)
	if region == "" {
		region = "us-east-1"
	}
	return &S3Driver{
		endpoint:  strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/"),
		region:    region,
		bucket:    strings.TrimSpace(cfg.Bucket),
		accessKey: cfg.AccessKey,
		secretKey: cfg.SecretKey,
		pathStyle: cfg.PathStyle,
		client:    &http.Client{Timeout: 60 * time.Second},
	}, nil
}

func (d *S3Driver) Type() string { return "s3" }

func (d *S3Driver) buildURL(key string, query url.Values) (*url.URL, error) {
	u, err := url.Parse(d.endpoint)
	if err != nil {
		return nil, err
	}
	key = strings.TrimPrefix(key, "/")
	if d.pathStyle {
		u.Path = "/" + d.bucket
		if key != "" {
			u.Path += "/" + key
		}
	} else {
		u.Host = d.bucket + "." + u.Host
		u.Path = "/" + key
	}
	if query != nil {
		u.RawQuery = query.Encode()
	}
	return u, nil
}

func (d *S3Driver) signAndDo(ctx context.Context, method, key string, query url.Values, body []byte, extraHeaders map[string]string) (*http.Response, error) {
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	sum := sha256.Sum256(body)
	return d.signAndDoReader(ctx, method, key, query, bodyReader, int64(len(body)), hex.EncodeToString(sum[:]), extraHeaders, d.client)
}
func (d *S3Driver) signAndDoReader(ctx context.Context, method, key string, query url.Values, bodyReader io.Reader, size int64, payloadHash string, extraHeaders map[string]string, client *http.Client) (*http.Response, error) {
	u, err := d.buildURL(key, query)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bodyReader)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	if bodyReader != nil {
		req.ContentLength = size
		if size == 0 {
			req.Body = http.NoBody
		}
	}

	req.Header.Set("Host", u.Host)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}

	if d.accessKey != "" && d.secretKey != "" {
		signedHeaders, canonicalHeaders := buildCanonicalHeaders(req)
		canonicalURI := encodeS3URI(u.Path)
		canonicalQuery := buildCanonicalQuery(query)
		canonicalReq := strings.Join([]string{
			method,
			canonicalURI,
			canonicalQuery,
			canonicalHeaders,
			signedHeaders,
			payloadHash,
		}, "\n")
		crHash := sha256.Sum256([]byte(canonicalReq))
		scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, d.region)
		stringToSign := strings.Join([]string{
			"AWS4-HMAC-SHA256",
			amzDate,
			scope,
			hex.EncodeToString(crHash[:]),
		}, "\n")
		sigKey := deriveSigningKey(d.secretKey, dateStamp, d.region, "s3")
		sig := hex.EncodeToString(hmacSHA256(sigKey, stringToSign))
		auth := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
			d.accessKey, scope, signedHeaders, sig)
		req.Header.Set("Authorization", auth)
	}
	return client.Do(req)
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

func deriveSigningKey(secret, dateStamp, region, service string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secret), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	return hmacSHA256(kService, "aws4_request")
}

func encodeS3URI(p string) string {
	if p == "" {
		return "/"
	}
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
	}
	return strings.Join(segs, "/")
}

func buildCanonicalQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		vals := append([]string(nil), q[k]...)
		sort.Strings(vals)
		for _, v := range vals {
			parts = append(parts, strings.ReplaceAll(url.QueryEscape(k), "+", "%20")+"="+strings.ReplaceAll(url.QueryEscape(v), "+", "%20"))
		}
	}
	return strings.Join(parts, "&")
}

func buildCanonicalHeaders(req *http.Request) (string, string) {
	keys := make([]string, 0, len(req.Header)+1)
	vals := map[string]string{}
	for k, v := range req.Header {
		lk := strings.ToLower(k)
		keys = append(keys, lk)
		vals[lk] = strings.TrimSpace(strings.Join(v, ","))
	}
	if _, ok := vals["host"]; !ok {
		keys = append(keys, "host")
		vals["host"] = req.Host
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte(':')
		b.WriteString(vals[k])
		b.WriteByte('\n')
	}
	return strings.Join(keys, ";"), b.String()
}

type s3ListResult struct {
	IsTruncated           bool             `xml:"IsTruncated"`
	NextContinuationToken string           `xml:"NextContinuationToken"`
	Contents              []s3Object       `xml:"Contents"`
	CommonPrefixes        []s3CommonPrefix `xml:"CommonPrefixes"`
}
type s3Object struct {
	Key          string `xml:"Key"`
	LastModified string `xml:"LastModified"`
	Size         int64  `xml:"Size"`
}
type s3CommonPrefix struct {
	Prefix string `xml:"Prefix"`
}

func (d *S3Driver) Test(ctx context.Context) error {
	_, err := d.List(ctx, "/")
	return err
}

func (d *S3Driver) Quota(ctx context.Context) (QuotaInfo, error) {
	return QuotaInfo{}, nil
}

func (d *S3Driver) List(ctx context.Context, dirPath string) ([]FileEntry, error) {
	clean, err := CleanRemotePath(dirPath)
	if err != nil {
		return nil, err
	}
	prefix := strings.TrimPrefix(clean, "/")
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	q := url.Values{
		"list-type": {"2"},
		"delimiter": {"/"},
	}
	if prefix != "" {
		q.Set("prefix", prefix)
	}
	out := make([]FileEntry, 0)
	for page := 0; page < 50; page++ {
		resp, err := d.signAndDo(ctx, http.MethodGet, "", q, nil, nil)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
			resp.Body.Close()
			return nil, ErrUnauthorized
		}
		if resp.StatusCode >= 300 {
			resp.Body.Close()
			return nil, fmt.Errorf("s3 list failed: status %d", resp.StatusCode)
		}
		var res s3ListResult
		err = xml.NewDecoder(resp.Body).Decode(&res)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}

		for _, cp := range res.CommonPrefixes {
			p := "/" + strings.TrimSuffix(cp.Prefix, "/")
			name := path.Base(p)
			out = append(out, FileEntry{
				ID:       p,
				Name:     name,
				Path:     p,
				IsDir:    true,
				Category: "folder",
				MimeType: "inode/directory",
				ModTime:  time.Now().UTC(),
			})
		}
		for _, obj := range res.Contents {
			if obj.Key == prefix || strings.HasSuffix(obj.Key, "/") {
				continue
			}
			p := "/" + strings.TrimPrefix(obj.Key, "/")
			name := path.Base(p)
			modTime, _ := time.Parse(time.RFC3339, obj.LastModified)
			cat, ext, mime := ClassifyFile(name, false)
			out = append(out, FileEntry{
				ID:       p,
				Name:     name,
				Path:     p,
				IsDir:    false,
				Size:     obj.Size,
				ModTime:  modTime.UTC(),
				MimeType: mime,
				Category: cat,
				Ext:      ext,
			})
		}
		if !res.IsTruncated {
			return out, nil
		}
		if res.NextContinuationToken == "" || res.NextContinuationToken == q.Get("continuation-token") {
			return nil, errors.New("S3 incomplete listing")
		}
		q.Set("continuation-token", res.NextContinuationToken)
	}
	return nil, errors.New("S3 listing limit exceeded")

}

func (d *S3Driver) Stat(ctx context.Context, filePath string) (FileEntry, error) {
	clean, err := CleanRemotePath(filePath)
	if err != nil {
		return FileEntry{}, err
	}
	key := strings.TrimPrefix(clean, "/")
	resp, err := d.signAndDo(ctx, http.MethodHead, key, nil, nil, nil)
	if err != nil {
		return FileEntry{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return FileEntry{}, ErrNotFound
	}
	if resp.StatusCode >= 300 {
		return FileEntry{}, fmt.Errorf("s3 head failed: status %d", resp.StatusCode)
	}
	name := path.Base(clean)
	cat, ext, mime := ClassifyFile(name, false)
	modTime, _ := http.ParseTime(resp.Header.Get("Last-Modified"))
	return FileEntry{
		ID:       clean,
		Name:     name,
		Path:     clean,
		IsDir:    false,
		Size:     resp.ContentLength,
		ModTime:  modTime.UTC(),
		MimeType: mime,
		Category: cat,
		Ext:      ext,
	}, nil
}

func (d *S3Driver) Mkdir(ctx context.Context, dirPath string) error {
	clean, err := CleanRemotePath(dirPath)
	if err != nil {
		return err
	}
	key := strings.TrimPrefix(clean, "/") + "/"
	resp, err := d.signAndDo(ctx, http.MethodPut, key, nil, []byte{}, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("s3 mkdir failed: status %d", resp.StatusCode)
	}
	return nil
}

func (d *S3Driver) Open(ctx context.Context, filePath string, offset, length int64) (io.ReadCloser, int64, string, error) {
	clean, err := CleanRemotePath(filePath)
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
	resp, err := d.signAndDo(ctx, http.MethodGet, strings.TrimPrefix(clean, "/"), nil, nil, headers)
	if err != nil {
		return nil, 0, "", err
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, 0, "", ErrNotFound
	}
	if resp.StatusCode >= 400 {
		resp.Body.Close()
		return nil, 0, "", fmt.Errorf("s3 get failed: status %d", resp.StatusCode)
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
	_, _, mime := ClassifyFile(path.Base(clean), false)
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		mime = ct
	}
	return resp.Body, total, mime, nil
}

func (d *S3Driver) Upload(ctx context.Context, filePath string, r io.Reader, size int64) error {
	clean, err := CleanRemotePath(filePath)
	if err != nil {
		return err
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	_, _, mime := ClassifyFile(path.Base(clean), false)
	resp, err := d.signAndDo(ctx, http.MethodPut, strings.TrimPrefix(clean, "/"), nil, data, map[string]string{
		"Content-Type": mime,
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("s3 put failed: status %d", resp.StatusCode)
	}
	return nil
}

func (d *S3Driver) Copy(ctx context.Context, srcPath, dstPath string) error {
	srcClean, err := CleanRemotePath(srcPath)
	if err != nil {
		return err
	}
	dstClean, err := CleanRemotePath(dstPath)
	if err != nil {
		return err
	}
	copySource := "/" + d.bucket + encodeS3URI(srcClean)
	resp, err := d.signAndDo(ctx, http.MethodPut, strings.TrimPrefix(dstClean, "/"), nil, []byte{}, map[string]string{
		"X-Amz-Copy-Source": copySource,
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("s3 copy failed: status %d", resp.StatusCode)
	}
	return nil
}

func (d *S3Driver) Move(ctx context.Context, srcPath, dstPath string) error {
	if err := d.Copy(ctx, srcPath, dstPath); err != nil {
		return err
	}
	return d.Delete(ctx, srcPath, true)
}

func (d *S3Driver) Rename(ctx context.Context, oldPath, newPath string) error {
	return d.Move(ctx, oldPath, newPath)
}

func (d *S3Driver) Delete(ctx context.Context, filePath string, permanent bool) error {
	clean, err := CleanRemotePath(filePath)
	if err != nil {
		return err
	}
	resp, err := d.signAndDo(ctx, http.MethodDelete, strings.TrimPrefix(clean, "/"), nil, nil, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("s3 delete failed: status %d", resp.StatusCode)
	}
	return nil
}

func (d *S3Driver) Search(ctx context.Context, query string, category string) ([]FileEntry, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	catFilter := strings.ToLower(strings.TrimSpace(category))
	params := url.Values{"list-type": {"2"}, "max-keys": {"1000"}}
	var out []FileEntry
	for page := 0; page < 20; page++ {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		resp, err := d.signAndDo(ctx, http.MethodGet, "", params, nil, nil)
		if err != nil {
			return out, err
		}
		if resp.StatusCode >= 300 {
			resp.Body.Close()
			return out, fmt.Errorf("s3 search failed: status %d", resp.StatusCode)
		}
		var res s3ListResult
		err = xml.NewDecoder(resp.Body).Decode(&res)
		resp.Body.Close()
		if err != nil {
			return out, err
		}
		for _, obj := range res.Contents {
			if strings.HasSuffix(obj.Key, "/") {
				continue
			}
			p := "/" + strings.TrimPrefix(obj.Key, "/")
			name := path.Base(p)
			cat, ext, mime := ClassifyFile(name, false)
			if catFilter != "" && catFilter != "all" && cat != catFilter {
				continue
			}
			if q != "" && !strings.Contains(strings.ToLower(name), q) {
				continue
			}
			modTime, _ := time.Parse(time.RFC3339, obj.LastModified)
			out = append(out, FileEntry{ID: p, Name: name, Path: p, Size: obj.Size, ModTime: modTime.UTC(), MimeType: mime, Category: cat, Ext: ext})
			if len(out) >= 2000 {
				return out, nil
			}
		}
		if !res.IsTruncated {
			return out, nil
		}
		if res.NextContinuationToken == "" || params.Get("continuation-token") == res.NextContinuationToken {
			return out, errors.New("S3 pagination token missing or repeated")
		}
		params.Set("continuation-token", res.NextContinuationToken)
	}
	return out, nil
}

func (d *S3Driver) ListTrash(ctx context.Context) ([]TrashItem, error)     { return []TrashItem{}, nil }
func (d *S3Driver) RestoreTrash(ctx context.Context, trashID string) error { return ErrUnsupported }
func (d *S3Driver) DeleteTrash(ctx context.Context, trashID string) error  { return ErrUnsupported }
func (d *S3Driver) EmptyTrash(ctx context.Context) error                   { return ErrUnsupported }
func (d *S3Driver) Hash(ctx context.Context, filePath string) (HashResult, error) {
	rc, _, _, err := d.Open(ctx, filePath, 0, 0)
	if err != nil {
		return HashResult{}, err
	}
	defer rc.Close()
	return ComputeHashes(rc)
}
