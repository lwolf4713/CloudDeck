package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"clouddeck/drivers"
)

func TestRedactSecretsScrubsCredentials(t *testing.T) {
	cases := []struct {
		in     string
		leaked []string
	}{
		{"Authorization: Bearer supersecret123456", []string{"supersecret123456"}},
		{"Authorization: Basic dXNlcjpwYXNz", []string{"dXNlcjpwYXNz"}},
		{"password=MySecretPass99 token=abc999xyz", []string{"MySecretPass99", "abc999xyz"}},
		{`{"secretKey":"S3_PRIVATE_KEY_999","refresh_token":"rt-abcdef"}`, []string{"S3_PRIVATE_KEY_999", "rt-abcdef"}},
		{"Get \"https://admin:TopSecret@dav.example.com/files\": refused", []string{"TopSecret"}},
		{"Cookie: session=abc123; theme=dark", []string{"abc123"}},
		{"Set-Cookie: sid=zzz999; HttpOnly", []string{"zzz999"}},
		{"GET https://b.s3.amazonaws.com/k?X-Amz-Credential=AKIA123&X-Amz-Signature=deadbeefsig failed", []string{"AKIA123", "deadbeefsig"}},
	}
	for _, c := range cases {
		got := RedactSecrets(c.in)
		for _, leak := range c.leaked {
			if strings.Contains(got, leak) {
				t.Errorf("secret %q leaked: %q -> %q", leak, c.in, got)
			}
		}
		if !strings.Contains(got, "[REDACTED]") {
			t.Errorf("expected redaction marker for %q, got %q", c.in, got)
		}
	}
	plain := "open /data/movie.mkv: no such file or directory"
	if RedactSecrets(plain) != plain {
		t.Errorf("plain message changed: %q", RedactSecrets(plain))
	}
	if RedactSecrets("") != "" {
		t.Error("empty string changed")
	}
}

func safetyTestServer(t *testing.T) (*Server, string, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	local := t.TempDir()
	if _, err := store.UpsertDrive(drivers.DriveConfig{ID: "loc1", Name: "Local", Type: "local", RootPath: local}); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(store, "test-token")
	t.Cleanup(srv.Close)
	return srv, dir, local
}

func safetyReq(srv *Server, method, target string, body any) *httptest.ResponseRecorder {
	raw := ""
	if body != nil {
		b, _ := json.Marshal(body)
		raw = string(b)
	}
	req := httptest.NewRequest(method, target, strings.NewReader(raw))
	req.Host = "127.0.0.1:18515"
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestSafetyRoutesRequireAuth(t *testing.T) {
	srv, _, _ := safetyTestServer(t)
	for _, p := range []string{"/api/alerts", "/api/audit/logs", "/api/recycle/policy", "/api/versions"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.Host = "127.0.0.1:18515"
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without auth: got %d, want 401", p, rec.Code)
		}
	}
}

func TestAlertsAndAuditRoutes(t *testing.T) {
	srv, dir, _ := safetyTestServer(t)
	srv.alerts.Emit("critical", "sync", "同步失败", "password=hunter2secret", "loc1")
	srv.alerts.Emit("warning", "transfer", "传输失败", "ok", "")

	rec := safetyReq(srv, http.MethodGet, "/api/alerts?unresolved=1", nil)
	if rec.Code != 200 {
		t.Fatalf("alerts: %d %s", rec.Code, rec.Body.String())
	}
	var ar struct {
		Summary AlertSummary `json:"summary"`
		Alerts  []AlertItem  `json:"alerts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ar); err != nil {
		t.Fatal(err)
	}
	if ar.Summary.Unresolved != 2 || ar.Summary.Critical != 1 || len(ar.Alerts) != 2 {
		t.Fatalf("unexpected alerts: %+v", ar)
	}
	if strings.Contains(rec.Body.String(), "hunter2secret") {
		t.Fatal("secret leaked in alert response")
	}
	if rec = safetyReq(srv, http.MethodPost, "/api/alerts/resolve", map[string]any{"id": ar.Alerts[0].ID}); rec.Code != 200 {
		t.Fatalf("resolve: %d %s", rec.Code, rec.Body.String())
	}
	if rec = safetyReq(srv, http.MethodPost, "/api/alerts/resolve", map[string]any{"id": "alt-missing"}); rec.Code != 404 {
		t.Fatalf("resolve missing: %d", rec.Code)
	}
	if rec = safetyReq(srv, http.MethodPost, "/api/alerts/resolve", map[string]any{"all": true}); rec.Code != 200 || srv.alerts.Summary().Unresolved != 0 {
		t.Fatalf("resolve all failed: %d %+v", rec.Code, srv.alerts.Summary())
	}

	// A failing mutating call is audited and raises an alert.
	safetyReq(srv, http.MethodPost, "/api/files/mkdir", map[string]any{"driveId": "missing-drive", "path": "/x?token=querysecret2"})
	rec = safetyReq(srv, http.MethodGet, "/api/audit/logs?q=api_post", nil)
	if rec.Code != 200 {
		t.Fatalf("audit: %d", rec.Code)
	}
	var lr struct {
		Logs  []AuditLogEntry `json:"logs"`
		Total int             `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &lr); err != nil {
		t.Fatal(err)
	}
	if lr.Total == 0 {
		t.Fatal("expected automatic audit entries for mutating API calls")
	}
	for _, e := range srv.alerts.ListAudit("", "", 500) {
		if strings.HasPrefix(e.Action, "api_get") {
			t.Fatalf("GET requests must not be audited: %+v", e)
		}
	}
	if srv.alerts.Summary().Total == 0 {
		// resolving all cleared previous alerts; the failed mkdir should have emitted a new one
		t.Fatal("expected alert for failed mutating request")
	}

	srv.alerts.RecordAudit("export_test", "/x?token=querysecret1", "=cmd", nil)
	rec = safetyReq(srv, http.MethodGet, "/api/audit/logs?q=export_test&format=csv", nil)
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("csv export: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	if strings.Contains(rec.Body.String(), "querysecret1") {
		t.Fatal("secret leaked into audit CSV")
	}
	if !strings.Contains(rec.Body.String(), "'=cmd") {
		t.Fatalf("CSV formula not neutralized: %s", rec.Body.String())
	}
	rec = safetyReq(srv, http.MethodGet, "/api/audit/logs?format=json", nil)
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Disposition"), "clouddeck-audit.json") {
		t.Fatalf("json export: %d", rec.Code)
	}

	reloaded := NewAlertCenter(dir)
	if len(reloaded.ListAudit("export_test", "", 10)) != 1 {
		t.Fatal("audit log not persisted")
	}
}

func TestRecyclePolicyAndSettingsPreservation(t *testing.T) {
	srv, _, _ := safetyTestServer(t)
	rec := safetyReq(srv, http.MethodGet, "/api/recycle/policy", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"recycleRetentionDays":30`) {
		t.Fatalf("default policy: %d %s", rec.Code, rec.Body.String())
	}
	if rec = safetyReq(srv, http.MethodPost, "/api/recycle/policy", map[string]any{"recycleRetentionDays": 7, "maxVersionsPerFile": 3}); rec.Code != 200 {
		t.Fatalf("set policy: %d %s", rec.Code, rec.Body.String())
	}
	if rec = safetyReq(srv, http.MethodPost, "/api/recycle/policy", map[string]any{"recycleRetentionDays": 99999}); rec.Code != 400 {
		t.Fatalf("out-of-range policy should be 400, got %d", rec.Code)
	}
	st := srv.store.GetSettings()
	st.RecycleRetentionDays, st.MaxVersionsPerFile = 0, 0
	if err := srv.store.SaveSettings(st); err != nil {
		t.Fatal(err)
	}
	got := srv.store.GetSettings()
	if got.RecycleRetentionDays != 7 || got.MaxVersionsPerFile != 3 {
		t.Fatalf("policy reset by settings save: %d %d", got.RecycleRetentionDays, got.MaxVersionsPerFile)
	}
}

func TestVersionSnapshotRestoreAndRetentionPrune(t *testing.T) {
	srv, _, local := safetyTestServer(t)
	if err := os.WriteFile(filepath.Join(local, "doc.txt"), []byte("v1-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	drv, err := srv.getDriver("loc1")
	if err != nil {
		t.Fatal(err)
	}
	ver, err := srv.versions.SnapshotFromDriver(context.Background(), drv, "loc1", "/doc.txt", "before edit")
	if err != nil || ver == nil {
		t.Fatalf("snapshot: %v %v", ver, err)
	}
	if err := os.WriteFile(filepath.Join(local, "doc.txt"), []byte("v2-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := safetyReq(srv, http.MethodGet, "/api/versions?driveId=loc1&path=/doc.txt", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), ver.ID) {
		t.Fatalf("list versions: %d %s", rec.Code, rec.Body.String())
	}
	if rec = safetyReq(srv, http.MethodPost, "/api/versions/restore", map[string]any{"id": ver.ID}); rec.Code != 200 {
		t.Fatalf("restore: %d %s", rec.Code, rec.Body.String())
	}
	raw, _ := os.ReadFile(filepath.Join(local, "doc.txt"))
	if string(raw) != "v1-content" {
		t.Fatalf("restore content = %q", raw)
	}
	if list := srv.versions.List("loc1", "/doc.txt"); len(list) < 2 {
		t.Fatalf("expected pre-restore snapshot, got %d", len(list))
	}
	if rec := safetyReq(srv, http.MethodGet, "/api/data/versions", nil); rec.Code != 200 {
		t.Fatalf("/api/data/versions broke: %d", rec.Code)
	}
	srv.versions.mu.Lock()
	srv.versions.versions[0].CreatedAt = time.Now().UTC().AddDate(0, 0, -60)
	srv.versions.mu.Unlock()
	before := len(srv.versions.List("", ""))
	if rec = safetyReq(srv, http.MethodPost, "/api/recycle/policy", map[string]any{"pruneNow": true}); rec.Code != 200 {
		t.Fatalf("prune: %d %s", rec.Code, rec.Body.String())
	}
	if after := len(srv.versions.List("", "")); after != before-1 {
		t.Fatalf("prune removed %d versions, want 1", before-after)
	}
	id := srv.versions.List("", "")[0].ID
	if rec := safetyReq(srv, http.MethodDelete, "/api/versions/"+id, nil); rec.Code != 200 {
		t.Fatalf("delete version: %d", rec.Code)
	}
	if rec := safetyReq(srv, http.MethodDelete, "/api/versions/"+id, nil); rec.Code != 404 {
		t.Fatalf("delete missing version: %d", rec.Code)
	}
}

func TestSyncOverwriteCreatesVersionSnapshot(t *testing.T) {
	srv, _, local := safetyTestServer(t)
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("local-new-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(local, "a.txt"), []byte("remote-old"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(filepath.Join(local, "a.txt"), old, old)
	task := SyncTask{ID: "sync1", Name: "t", LocalDir: src, DriveID: "loc1", RemoteDir: "/", Mode: "incremental", ConflictRule: "overwrite"}
	res, err := srv.syncEng.Execute(context.Background(), task, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Uploaded != 1 {
		t.Fatalf("expected overwrite upload, got %+v", res)
	}
	list := srv.versions.List("loc1", "/a.txt")
	if len(list) != 1 {
		t.Fatalf("expected 1 pre-overwrite snapshot, got %d", len(list))
	}
	if _, err := srv.versions.Restore(context.Background(), srv.getDriver, list[0].ID); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(local, "a.txt"))
	if string(raw) != "remote-old" {
		t.Fatalf("snapshot content = %q", raw)
	}
	if len(srv.alerts.ListAudit("", "sync_run", 10)) == 0 {
		t.Fatal("sync run not audited")
	}
}
