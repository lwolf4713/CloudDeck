package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestV20RemoteBoundary(t *testing.T) {
	st, a, b := seedV17(t)
	s := NewServer(st, "local-admin")
	defer s.Close()
	if e := os.WriteFile(filepath.Join(a.RootPath, "public.txt"), []byte("public-text"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(b.RootPath, "private.txt"), []byte("private-text"), 0600); e != nil {
		t.Fatal(e)
	}
	for _, id := range []string{a.ID, b.ID} {
		if e := s.index.Start(id, true); e != nil {
			t.Fatal(e)
		}
		waitIndex(t, s.index)
	}
	h := s.platform.Handler("portal.test")
	local := s.Handler()
	call := func(handler http.Handler, method, host, path, token string, body any, code int) []byte {
		t.Helper()
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(method, "http://"+host+path, bytes.NewReader(raw))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, w.Code, code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	admin := func(q any) []byte {
		return call(local, "POST", "127.0.0.1", "/api/platform/users", "local-admin", q, 200)
	}
	newUser := func(role string, ids []string) (string, string) {
		t.Helper()
		var v struct {
			Token string
			User  struct{ ID string }
		}
		if e := json.Unmarshal(admin(map[string]any{"action": "create", "name": role, "role": role, "driveIds": ids, "days": 30}), &v); e != nil || len(v.Token) != 64 {
			t.Fatal(v, e)
		}
		return v.User.ID, v.Token
	}
	viewerID, viewer := newUser("viewer", []string{a.ID})
	_, restricted := newUser("operator", []string{a.ID})
	_, operator := newUser("operator", []string{a.ID, b.ID})
	_, empty := newUser("viewer", []string{})
	call(h, "GET", "evil.test", "/api/v2/me", viewer, nil, 403)
	call(h, "GET", "portal.test", "/api/bootstrap", operator, nil, 404)
	call(h, "GET", "portal.test", "/api/v2/me?token="+viewer, "", nil, 401)
	call(h, "GET", "portal.test", "/api/v2/me", "local-admin", nil, 401)
	resp := call(h, "GET", "portal.test", "/api/v2/search?q=private", viewer, nil, 200)
	if strings.Contains(string(resp), "private.txt") {
		t.Fatal("unauthorized private result")
	}
	resp = call(h, "GET", "portal.test", "/api/v2/search?q=public", viewer, nil, 200)
	if !strings.Contains(string(resp), "public.txt") || strings.Contains(string(resp), "public-text") {
		t.Fatal("public result or excerpt", string(resp))
	}
	resp = call(h, "GET", "portal.test", "/api/v2/search", empty, nil, 200)
	if !strings.Contains(string(resp), "\"total\":0") {
		t.Fatal("empty grant leaked results")
	}
	r, e := s.automation.SaveRule(AutoRule{Name: "copy", Kind: "sync", SourceDrive: a.ID, SourceDir: "/", TargetDrive: b.ID, TargetDir: "/copy", Direction: "oneway", Conflict: "skip", Schedule: "manual"})
	if e != nil {
		t.Fatal(e)
	}
	q := map[string]any{"id": r.ID}
	call(h, "POST", "portal.test", "/api/v2/preview", viewer, q, 403)
	call(h, "POST", "portal.test", "/api/v2/preview", restricted, q, 403)
	resp = call(h, "POST", "portal.test", "/api/v2/preview", operator, q, 200)
	var pr struct{ Token string }
	if e = json.Unmarshal(resp, &pr); e != nil || pr.Token == "" {
		t.Fatal(e)
	}
	run := map[string]any{"id": r.ID, "token": pr.Token, "confirm": true}
	call(h, "POST", "portal.test", "/api/v2/run", restricted, run, 403)
	call(h, "POST", "portal.test", "/api/v2/run", operator, run, 202)
	if j := waitAuto(t, s.automation, r.ID); j.Status != "completed" {
		t.Fatal(j)
	}
	for i := 0; i < 100; i++ {
		if strings.Contains(string(call(local, "GET", "127.0.0.1", "/api/platform/admin", "local-admin", nil, 200)), "automation") {
			break
		}
		time.Sleep(10 * time.Millisecond)
		if i == 99 {
			t.Fatal("notification missing")
		}
	}
	call(h, "POST", "portal.test", "/api/v2/devices/checkin", operator, map[string]string{"id": "device", "name": "Test", "version": "2.0"}, 200)
	resp = call(h, "GET", "portal.test", "/api/v2/devices", viewer, nil, 200)
	if strings.Contains(string(resp), "Test") {
		t.Fatal("device isolation failed")
	}
	admin(map[string]any{"action": "disable", "id": viewerID})
	call(h, "GET", "portal.test", "/api/v2/me", viewer, nil, 401)
	raw, e := os.ReadFile(s.platform.path)
	if e != nil || bytes.Contains(raw, []byte(operator)) {
		t.Fatal("raw token persisted", e)
	}
	resp = call(local, "GET", "127.0.0.1", "/api/platform/admin", "local-admin", nil, 200)
	if bytes.Contains(resp, []byte("digest")) {
		t.Fatal("digest exposed")
	}
}
