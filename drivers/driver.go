package drivers

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/url"
	"path"
	"strings"
	"time"
)

var (
	ErrNotFound      = errors.New("not found")
	ErrAlreadyExists = errors.New("already exists")
	ErrInvalidPath   = errors.New("invalid path")
	ErrUnsupported   = errors.New("operation unsupported by driver")
	ErrUnauthorized  = errors.New("unauthorized")
)

type DriveConfig struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type"` // "local", "webdav", "s3", "open115"
	RootPath string `json:"rootPath,omitempty"`

	// WebDAV
	Endpoint     string `json:"endpoint,omitempty"`
	Username     string `json:"username,omitempty"`
	Password     string `json:"password,omitempty"`
	AllowPrivate bool   `json:"allowPrivate,omitempty"`

	// S3
	Region    string `json:"region,omitempty"`
	Bucket    string `json:"bucket,omitempty"`
	AccessKey string `json:"accessKey,omitempty"`
	SecretKey string `json:"secretKey,omitempty"`
	PathStyle bool   `json:"pathStyle,omitempty"`

	// 115 Official Open Platform (open.115.com)
	AppID        string `json:"appId,omitempty"`
	AccessToken  string `json:"accessToken,omitempty"`
	RefreshToken string `json:"refreshToken,omitempty"`
	TokenExpiry  int64  `json:"tokenExpiry,omitempty"`
}

type FileEntry struct {
	ID       string    `json:"id,omitempty"`
	Name     string    `json:"name"`
	Path     string    `json:"path"`
	IsDir    bool      `json:"isDir"`
	Size     int64     `json:"size"`
	ModTime  time.Time `json:"modTime"`
	MimeType string    `json:"mimeType,omitempty"`
	Category string    `json:"category"` // folder, image, video, audio, doc, archive, other
	Ext      string    `json:"ext,omitempty"`
	SHA1     string    `json:"sha1,omitempty"`
}

type QuotaInfo struct {
	Total int64 `json:"total"`
	Used  int64 `json:"used"`
	Free  int64 `json:"free"`
}

type TrashItem struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	OriginalPath string    `json:"originalPath"`
	IsDir        bool      `json:"isDir"`
	Size         int64     `json:"size"`
	DeletedAt    time.Time `json:"deletedAt"`
}

type HashResult struct {
	SHA1   string `json:"sha1"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type Driver interface {
	Type() string
	Test(ctx context.Context) error
	Quota(ctx context.Context) (QuotaInfo, error)
	List(ctx context.Context, dirPath string) ([]FileEntry, error)
	Stat(ctx context.Context, filePath string) (FileEntry, error)
	Mkdir(ctx context.Context, dirPath string) error
	Open(ctx context.Context, filePath string, offset, length int64) (io.ReadCloser, int64, string, error)
	Upload(ctx context.Context, filePath string, r io.Reader, size int64) error
	Rename(ctx context.Context, oldPath, newPath string) error
	Move(ctx context.Context, srcPath, dstPath string) error
	Copy(ctx context.Context, srcPath, dstPath string) error
	Delete(ctx context.Context, filePath string, permanent bool) error
	Search(ctx context.Context, query string, category string) ([]FileEntry, error)
	ListTrash(ctx context.Context) ([]TrashItem, error)
	RestoreTrash(ctx context.Context, trashID string) error
	DeleteTrash(ctx context.Context, trashID string) error
	EmptyTrash(ctx context.Context) error
	Hash(ctx context.Context, filePath string) (HashResult, error)
}

func CleanRemotePath(p string) (string, error) {
	p = strings.ReplaceAll(p, "\\", "/")
	if strings.ContainsRune(p, 0) {
		return "", ErrInvalidPath
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", ErrInvalidPath
		}
	}
	cleaned := path.Clean("/" + p)
	if !strings.HasPrefix(cleaned, "/") {
		cleaned = "/" + cleaned
	}
	return cleaned, nil
}

func ClassifyFile(name string, isDir bool) (category string, ext string, mimeType string) {
	if isDir {
		return "folder", "", "inode/directory"
	}
	ext = strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
	switch ext {
	case "jpg", "jpeg", "png", "gif", "webp", "bmp", "svg", "ico", "heic", "avif", "tiff":
		return "image", ext, mimeByExt(ext)
	case "mp4", "mkv", "webm", "mov", "avi", "flv", "wmv", "m4v", "m2ts", "3gp":
		return "video", ext, mimeByExt(ext)
	case "mp3", "wav", "flac", "aac", "ogg", "m4a", "wma", "opus":
		return "audio", ext, mimeByExt(ext)
	case "pdf", "doc", "docx", "xls", "xlsx", "ppt", "pptx", "txt", "md", "markdown", "csv", "json", "xml", "yaml", "yml", "toml", "ini", "log", "go", "js", "ts", "py", "java", "c", "cpp", "h", "rs", "html", "css", "sh", "sql", "rtf", "epub", "vtt", "srt", "ass", "ssa", "nfo":
		return "doc", ext, mimeByExt(ext)
	case "zip", "rar", "7z", "tar", "gz", "tgz", "bz2", "xz", "iso", "dmg", "apk", "exe", "msi":
		return "archive", ext, mimeByExt(ext)
	default:
		return "other", ext, "application/octet-stream"
	}
}

func mimeByExt(ext string) string {
	switch ext {
	case "jpg", "jpeg":
		return "image/jpeg"
	case "png":
		return "image/png"
	case "gif":
		return "image/gif"
	case "webp":
		return "image/webp"
	case "bmp":
		return "image/bmp"
	case "svg":
		return "image/svg+xml"
	case "mp4", "m4v":
		return "video/mp4"
	case "webm":
		return "video/webm"
	case "mov":
		return "video/quicktime"
	case "mkv":
		return "video/x-matroska"
	case "mp3":
		return "audio/mpeg"
	case "wav":
		return "audio/wav"
	case "flac":
		return "audio/flac"
	case "ogg", "opus":
		return "audio/ogg"
	case "m4a", "aac":
		return "audio/mp4"
	case "pdf":
		return "application/pdf"
	case "json":
		return "application/json"
	case "md", "markdown":
		return "text/markdown; charset=utf-8"
	case "vtt":
		return "text/vtt; charset=utf-8"
	case "txt", "log", "csv", "yaml", "yml", "toml", "ini", "go", "js", "ts", "py", "sh", "sql", "css", "html", "xml", "srt", "ass", "ssa", "nfo":
		return "text/plain; charset=utf-8"
	case "zip":
		return "application/zip"
	default:
		return "application/octet-stream"
	}
}

func ComputeHashes(r io.Reader) (HashResult, error) {
	h1 := sha1.New()
	h256 := sha256.New()
	n, err := io.Copy(io.MultiWriter(h1, h256), r)
	if err != nil {
		return HashResult{}, err
	}
	return HashResult{
		SHA1:   hex.EncodeToString(h1.Sum(nil)),
		SHA256: hex.EncodeToString(h256.Sum(nil)),
		Size:   n,
	}, nil
}

func ValidateEndpoint(rawURL string, allowPrivate bool) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("invalid endpoint URL: must start with http:// or https://")
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
			return errors.New("blocked link-local/metadata endpoint")
		}
		if !allowPrivate && (ip.IsLoopback() || ip.IsPrivate()) {
			return errors.New("private/local network endpoint requires Allow LAN / Local Network enabled")
		}
	} else {
		lower := strings.ToLower(host)
		if lower == "metadata.google.internal" || strings.HasSuffix(lower, ".internal") {
			return errors.New("blocked internal metadata host")
		}
		if !allowPrivate && (lower == "localhost" || strings.HasSuffix(lower, ".local")) {
			return errors.New("local network host requires Allow LAN / Local Network enabled")
		}
	}
	return nil
}

func NewDriver(cfg DriveConfig) (Driver, error) {
	switch cfg.Type {
	case "local":
		return NewLocalDriver(cfg)
	case "webdav":
		return NewWebDAVDriver(cfg)
	case "s3":
		return NewS3Driver(cfg)
	case "open115":
		return NewOpen115Driver(cfg)
	default:
		return nil, errors.New("unknown driver type: " + cfg.Type)
	}
}
