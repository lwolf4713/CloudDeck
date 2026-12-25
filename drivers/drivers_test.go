package drivers

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalDriverFullLifecycleAndSecurity(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	outside := t.TempDir()
	secretFile := filepath.Join(outside, "secret.txt")
	_ = os.WriteFile(secretFile, []byte("top-secret"), 0o600)

	drv, err := NewLocalDriver(DriveConfig{Type: "local", RootPath: root})
	if err != nil {
		t.Fatalf("NewLocalDriver: %v", err)
	}
	if err := drv.Test(ctx); err != nil {
		t.Fatalf("Test: %v", err)
	}
	q, err := drv.Quota(ctx)
	if err != nil || q.Total <= 0 {
		t.Fatalf("Quota invalid: %+v err=%v", q, err)
	}

	// Path traversal & symlink escape security checks
	if _, err := drv.List(ctx, "/../etc"); err == nil {
		t.Fatal("expected traversal error for /../etc")
	}
	if _, err := drv.Stat(ctx, "/.clouddeck_trash/meta.json"); err == nil {
		t.Fatal("expected error accessing internal trash dir")
	}
	linkPath := filepath.Join(root, "escape_link")
	if err := os.Symlink(outside, linkPath); err == nil {
		if _, err := drv.Stat(ctx, "/escape_link/secret.txt"); err == nil {
			t.Fatal("expected symlink escape to be blocked")
		}
		_ = os.Remove(linkPath)
	}

	// Mkdir, Upload, Stat, Range Open, Hash
	if err := drv.Mkdir(ctx, "/docs"); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	payload := []byte("hello-clouddeck-world-0123456789")
	if err := drv.Upload(ctx, "/docs/note.txt", bytes.NewReader(payload), int64(len(payload))); err != nil {
		t.Fatalf("Upload: %v", err)
	}
	st, err := drv.Stat(ctx, "/docs/note.txt")
	if err != nil || st.Size != int64(len(payload)) || st.Category != "doc" {
		t.Fatalf("Stat unexpected: %+v err=%v", st, err)
	}
	rc, total, _, err := drv.Open(ctx, "/docs/note.txt", 6, 9)
	if err != nil || total != int64(len(payload)) {
		t.Fatalf("Open range: err=%v total=%d", err, total)
	}
	part, _ := io.ReadAll(rc)
	rc.Close()
	if string(part) != "clouddeck" {
		t.Fatalf("range read got %q want clouddeck", string(part))
	}
	h, err := drv.Hash(ctx, "/docs/note.txt")
	if err != nil || len(h.SHA1) != 40 || len(h.SHA256) != 64 {
		t.Fatalf("Hash invalid: %+v err=%v", h, err)
	}

	// Copy, Rename, Search
	if err := drv.Copy(ctx, "/docs/note.txt", "/docs/note_copy.txt"); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if err := drv.Rename(ctx, "/docs/note_copy.txt", "/docs/renamed.txt"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	found, err := drv.Search(ctx, "renamed", "doc")
	if err != nil || len(found) != 1 || found[0].Name != "renamed.txt" {
		t.Fatalf("Search unexpected: %+v err=%v", found, err)
	}

	// Soft delete -> Trash -> Restore
	if err := drv.Delete(ctx, "/docs/renamed.txt", false); err != nil {
		t.Fatalf("Delete soft: %v", err)
	}
	trash, err := drv.ListTrash(ctx)
	if err != nil || len(trash) != 1 || trash[0].Name != "renamed.txt" {
		t.Fatalf("ListTrash unexpected: %+v err=%v", trash, err)
	}
	if err := drv.RestoreTrash(ctx, trash[0].ID); err != nil {
		t.Fatalf("RestoreTrash: %v", err)
	}
	if _, err := drv.Stat(ctx, "/docs/renamed.txt"); err != nil {
		t.Fatalf("restored file missing: %v", err)
	}
}

func TestWebDAVDriverWithMockServerAndSSRF(t *testing.T) {
	// SSRF metadata check
	if _, err := NewWebDAVDriver(DriveConfig{Type: "webdav", Endpoint: "http://169.254.169.254/latest", AllowPrivate: true}); err == nil {
		t.Fatal("expected metadata IP to be blocked even when allowPrivate=true")
	}

	files := map[string][]byte{"/hello.txt": []byte("webdav-content")}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != "alice" || p != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method {
		case "PROPFIND":
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:">
  <D:response><D:href>/dav/</D:href><D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>
  <D:response><D:href>/dav/hello.txt</D:href><D:propstat><D:prop><D:displayname>hello.txt</D:displayname><D:getcontentlength>14</D:getcontentlength><D:getlastmodified>Thu, 24 Dec 2026 10:00:00 GMT</D:getlastmodified></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>
</D:multistatus>`))
		case http.MethodGet:
			rel := strings.TrimPrefix(r.URL.Path, "/dav")
			if b, ok := files[rel]; ok {
				_, _ = w.Write(b)
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case http.MethodPut:
			rel := strings.TrimPrefix(r.URL.Path, "/dav")
			b, _ := io.ReadAll(r.Body)
			files[rel] = b
			w.WriteHeader(http.StatusCreated)
		case "MKCOL":
			w.WriteHeader(http.StatusCreated)
		case http.MethodDelete:
			rel := strings.TrimPrefix(r.URL.Path, "/dav")
			delete(files, rel)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	drv, err := NewWebDAVDriver(DriveConfig{
		Type:         "webdav",
		Endpoint:     srv.URL + "/dav",
		Username:     "alice",
		Password:     "secret",
		AllowPrivate: true,
	})
	if err != nil {
		t.Fatalf("NewWebDAVDriver: %v", err)
	}
	ctx := context.Background()
	items, err := drv.List(ctx, "/")
	if err != nil || len(items) != 1 || items[0].Name != "hello.txt" {
		t.Fatalf("WebDAV List: %+v err=%v", items, err)
	}
	if err := drv.Upload(ctx, "/new.txt", strings.NewReader("abc"), 3); err != nil {
		t.Fatalf("WebDAV Upload: %v", err)
	}
	rc, _, _, err := drv.Open(ctx, "/new.txt", 0, 0)
	if err != nil {
		t.Fatalf("WebDAV Open: %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "abc" {
		t.Fatalf("WebDAV got %q want abc", string(got))
	}
}

func TestS3DriverSigV4(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2" {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<ListBucketResult><Contents><Key>demo.txt</Key><Size>5</Size><LastModified>2026-12-24T10:00:00Z</LastModified></Contents></ListBucketResult>`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	drv, err := NewS3Driver(DriveConfig{
		Type:         "s3",
		Endpoint:     srv.URL,
		Bucket:       "mybucket",
		Region:       "us-east-1",
		AccessKey:    "AKIAEXAMPLE",
		SecretKey:    "SECRETKEY",
		PathStyle:    true,
		AllowPrivate: true,
	})
	if err != nil {
		t.Fatalf("NewS3Driver: %v", err)
	}
	items, err := drv.List(context.Background(), "/")
	if err != nil || len(items) != 1 || items[0].Name != "demo.txt" {
		t.Fatalf("S3 List: %+v err=%v", items, err)
	}
	if !strings.HasPrefix(gotAuth, "AWS4-HMAC-SHA256 Credential=AKIAEXAMPLE/") {
		t.Fatalf("missing SigV4 header: %q", gotAuth)
	}
}

func TestOpen115OfficialEndpoints(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/authDeviceCode":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": 1,
				"data":  map[string]any{"uid": "u123", "qrcode": "https://115.com/qr/u123"},
			})
		case "/open/user/info":
			if r.Header.Get("Authorization") != "Bearer tok-115" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"rt_space_info": map[string]any{
						"all_total":  map[string]any{"size": 1000000},
						"all_use":    map[string]any{"size": 250000},
						"all_remain": map[string]any{"size": 750000},
					},
				},
			})
		case "/open/ufile/files":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": []map[string]any{
					{"fid": "101", "pid": "0", "fn": "movie.mp4", "fc": "1", "fs": 4096, "pc": "pick1", "upt": 1766500000},
				},
			})
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	da, err := RequestOpen115DeviceCode(context.Background(), srv.URL, "app-999")
	if err != nil || da.UID != "u123" || da.CodeVerifier == "" {
		t.Fatalf("RequestOpen115DeviceCode: %+v err=%v", da, err)
	}
	drv, err := NewOpen115Driver(DriveConfig{
		Type:         "open115",
		Endpoint:     srv.URL,
		AppID:        "app-999",
		AccessToken:  "tok-115",
		AllowPrivate: true,
	})
	if err != nil {
		t.Fatalf("NewOpen115Driver: %v", err)
	}
	q, err := drv.Quota(context.Background())
	if err != nil || q.Total != 1000000 || q.Used != 250000 {
		t.Fatalf("Open115 Quota: %+v err=%v", q, err)
	}
	items, err := drv.List(context.Background(), "/")
	if err != nil || len(items) != 1 || items[0].Name != "movie.mp4" || items[0].Category != "video" {
		t.Fatalf("Open115 List: %+v err=%v", items, err)
	}
}
