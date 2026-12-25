package drivers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestOpen115PaginationSearchMappingAndHashReuse(t *testing.T) {
	var downurlCalls atomic.Int32
	var renamedFileID string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/ufile/files":
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			total := 205
			type item struct {
				FID  string `json:"fid"`
				PID  string `json:"pid"`
				FN   string `json:"fn"`
				FC   string `json:"fc"`
				FS   int64  `json:"fs"`
				PC   string `json:"pc"`
				SHA1 string `json:"sha1"`
				Upt  int64  `json:"upt"`
			}
			var data []item
			for i := offset; i < offset+limit && i < total; i++ {
				data = append(data, item{
					FID:  fmt.Sprintf("fid-%d", i),
					PID:  "0",
					FN:   fmt.Sprintf("file-%03d.mkv", i),
					FC:   "1",
					FS:   1024,
					PC:   fmt.Sprintf("pc-%d", i),
					SHA1: fmt.Sprintf("aabbccddeeff001122334455667788990011%04d", i),
					Upt:  1700000000,
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": total, "data": data})
		case "/open/ufile/search":
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			total := 105
			type sitem struct {
				FileID   string `json:"file_id"`
				ParentID string `json:"parent_id"`
				FileName string `json:"file_name"`
				FileSize int64  `json:"file_size"`
				Category string `json:"file_category"`
				PickCode string `json:"pick_code"`
				SHA1     string `json:"sha1"`
				Upt      string `json:"user_utime"`
			}
			var data []sitem
			for i := offset; i < offset+limit && i < total; i++ {
				data = append(data, sitem{
					FileID:   fmt.Sprintf("sfid-%d", i),
					ParentID: "99",
					FileName: fmt.Sprintf("found-%03d.mp4", i),
					FileSize: 2048,
					Category: "1",
					PickCode: fmt.Sprintf("spc-%d", i),
					SHA1:     fmt.Sprintf("11223344556677889900aabbccddeeff0011%04d", i),
					Upt:      "1700000000",
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"count": total, "data": data})
		case "/open/rb/list":
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			total := 103
			type titem struct {
				ID       string `json:"id"`
				FileName string `json:"file_name"`
				FileSize int64  `json:"file_size"`
				Dtime    string `json:"dtime"`
			}
			var data []titem
			for i := offset; i < offset+limit && i < total; i++ {
				data = append(data, titem{
					ID:       fmt.Sprintf("tid-%d", i),
					FileName: fmt.Sprintf("trash-%03d.txt", i),
					FileSize: 100,
					Dtime:    "1700000000",
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"count": total, "data": data})
		case "/open/ufile/update":
			_ = r.ParseForm()
			renamedFileID = r.FormValue("file_id")
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		case "/open/ufile/downurl":
			downurlCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	drv, err := NewOpen115Driver(DriveConfig{
		Type:         "open115",
		Endpoint:     srv.URL,
		AllowPrivate: true,
		AccessToken:  "test-tok",
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	items, err := drv.List(ctx, "/")
	if err != nil || len(items) != 205 {
		t.Fatalf("expected 205 paginated items, got %d err=%v", len(items), err)
	}
	h, err := drv.Hash(ctx, "/file-000.mkv")
	if err != nil || h.SHA1 != "aabbccddeeff0011223344556677889900110000" {
		t.Fatalf("unexpected Hash result: %+v err=%v", h, err)
	}
	if downurlCalls.Load() != 0 {
		t.Fatalf("Hash() should not have downloaded file when 115 sha1 was present")
	}
	found, err := drv.Search(ctx, "found", "all")
	if err != nil || len(found) != 105 {
		t.Fatalf("expected 105 paginated search results, got %d err=%v", len(found), err)
	}
	if err := drv.Rename(ctx, found[104].Path, "/renamed-104.mp4"); err != nil {
		t.Fatalf("Rename on Search result failed: %v", err)
	}
	if renamedFileID != "sfid-104" {
		t.Fatalf("expected file_id sfid-104, got %q", renamedFileID)
	}
	trash, err := drv.ListTrash(ctx)
	if err != nil || len(trash) != 103 {
		t.Fatalf("expected 103 paginated trash items, got %d err=%v", len(trash), err)
	}
	if err := drv.Delete(ctx, "/file-000.mkv", true); err == nil {
		t.Fatal("expected error when permanent=true on open115 Delete")
	}
	if err := drv.Upload(ctx, "/a.txt", strings.NewReader("hi"), 2); err == nil || !strings.Contains(err.Error(), "upload_token") {
		t.Fatalf("expected clear upload_token error, got %v", err)
	}
}
