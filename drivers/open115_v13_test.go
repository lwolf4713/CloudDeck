package drivers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestOpen115RenameMigratesPathCaches(t *testing.T) {
	var failRename atomic.Bool
	var gotName atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/open/ufile/update" {
			http.NotFound(w, r)
			return
		}
		_ = r.ParseForm()
		gotName.Store(r.FormValue("file_name"))
		if failRename.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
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

	seed := func() {
		drv.mu.Lock()
		defer drv.mu.Unlock()
		drv.pathToID = map[string]string{
			"/":                 "0",
			"/Movies":           "dir-1",
			"/Movies/a.mkv":     "file-a",
			"/Movies/Sub/b.mkv": "file-b",
			"/Movies2":          "dir-sib",
			"/Movies Extra":     "dir-space",
		}
		drv.pathToPick = map[string]string{
			"/Movies":           "pc-dir",
			"/Movies/a.mkv":     "pc-a",
			"/Movies/Sub/b.mkv": "pc-b",
			"/Movies2":          "pc-sib",
		}
		drv.pathToSHA1 = map[string]string{
			"/Movies/a.mkv":     "sha-a",
			"/Movies/Sub/b.mkv": "sha-b",
			"/Movies2":          "sha-sib",
		}
	}
	seed()

	ctx := context.Background()
	if err := drv.Rename(ctx, "/Movies", "/Films"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if got, _ := gotName.Load().(string); got != "Films" {
		t.Fatalf("remote file_name = %q, want Films", got)
	}

	wantID := map[string]string{
		"/Films":           "dir-1",
		"/Films/a.mkv":     "file-a",
		"/Films/Sub/b.mkv": "file-b",
		"/Movies2":         "dir-sib",
		"/Movies Extra":    "dir-space",
		"/":                "0",
	}
	for k, v := range wantID {
		if drv.pathToID[k] != v {
			t.Fatalf("pathToID[%q] = %q, want %q (map=%v)", k, drv.pathToID[k], v, drv.pathToID)
		}
	}
	for _, stale := range []string{"/Movies", "/Movies/a.mkv", "/Movies/Sub/b.mkv"} {
		if _, ok := drv.pathToID[stale]; ok {
			t.Fatalf("stale pathToID key %q still present", stale)
		}
		if _, ok := drv.pathToPick[stale]; ok {
			t.Fatalf("stale pathToPick key %q still present", stale)
		}
		if _, ok := drv.pathToSHA1[stale]; ok {
			t.Fatalf("stale pathToSHA1 key %q still present", stale)
		}
	}
	if drv.pathToPick["/Films"] != "pc-dir" || drv.pathToPick["/Films/a.mkv"] != "pc-a" || drv.pathToPick["/Films/Sub/b.mkv"] != "pc-b" || drv.pathToPick["/Movies2"] != "pc-sib" {
		t.Fatalf("pathToPick not migrated: %v", drv.pathToPick)
	}
	if drv.pathToSHA1["/Films/a.mkv"] != "sha-a" || drv.pathToSHA1["/Films/Sub/b.mkv"] != "sha-b" || drv.pathToSHA1["/Movies2"] != "sha-sib" {
		t.Fatalf("pathToSHA1 not migrated: %v", drv.pathToSHA1)
	}

	// Failed rename must leave caches untouched.
	seed()
	failRename.Store(true)
	if err := drv.Rename(ctx, "Movies", "Films"); err == nil {
		t.Fatal("expected rename failure")
	}
	if drv.pathToID["/Movies"] != "dir-1" || drv.pathToID["/Movies/a.mkv"] != "file-a" {
		t.Fatalf("failed rename mutated pathToID: %v", drv.pathToID)
	}
	if _, ok := drv.pathToID["/Films"]; ok {
		t.Fatal("failed rename created destination cache key")
	}

	// Invalid paths are rejected before the remote call and do not migrate.
	failRename.Store(false)
	if err := drv.Rename(ctx, "/Movies/../x", "/Films"); err == nil {
		t.Fatal("expected invalid old path to be rejected")
	}
	if drv.pathToID["/Movies"] != "dir-1" {
		t.Fatalf("invalid rename mutated cache: %v", drv.pathToID)
	}
}
