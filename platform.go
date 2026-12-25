package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type PlatformUser struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	Role     string            `json:"role"`
	Grants   map[string]string `json:"grants"`
	Expires  time.Time         `json:"expires"`
	Disabled bool              `json:"disabled"`
	Digest   string            `json:"digest,omitempty"`
}
type PlatformDevice struct {
	ID      string    `json:"id"`
	UserID  string    `json:"userId"`
	Name    string    `json:"name"`
	Version string    `json:"version"`
	Seen    time.Time `json:"seen"`
}
type PlatformEvent struct {
	Time    time.Time `json:"time"`
	Kind    string    `json:"kind"`
	Subject string    `json:"subject"`
	Status  string    `json:"status"`
}
type PlatformPlugin struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
}
type platformState struct {
	Users   []PlatformUser   `json:"users"`
	Devices []PlatformDevice `json:"devices"`
	Events  []PlatformEvent  `json:"events"`
	Plugins map[string]bool  `json:"plugins"`
}
type remotePreview struct {
	User, Rule string
	Revision   int
	Expires    time.Time
}
type Platform struct {
	mu       sync.Mutex
	path     string
	s        *Server
	state    platformState
	failed   bool
	previews map[string]remotePreview
}

func newPlatform(s *Server) *Platform {
	p := &Platform{s: s, path: filepath.Join(s.store.DataDir(), "platform-v20.json"), previews: map[string]remotePreview{}, state: platformState{Users: []PlatformUser{}, Devices: []PlatformDevice{}, Events: []PlatformEvent{}, Plugins: map[string]bool{"job-notify": true, "device-monitor": true}}}
	if b, e := os.ReadFile(p.path); e == nil {
		if json.Unmarshal(b, &p.state) != nil || p.state.Plugins == nil {
			p.failed = true
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		p.failed = true
	}
	s.automation.mu.Lock()
	s.automation.onComplete = p.jobComplete
	s.automation.mu.Unlock()
	return p
}
func (p *Platform) mutate(f func(*platformState) error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failed {
		return errors.New("平台配置不可用")
	}
	b, _ := json.Marshal(p.state)
	var next platformState
	if e := json.Unmarshal(b, &next); e != nil {
		return e
	}
	if e := f(&next); e != nil {
		return e
	}
	if e := atomicWriteJSON(p.path, next, 0600); e != nil {
		return e
	}
	p.state = next
	return nil
}
func digestToken(token string) string {
	v := sha256.Sum256([]byte(token))
	return hex.EncodeToString(v[:])
}
func publicUser(u PlatformUser) map[string]any {
	ids := []string{}
	for x := range u.Grants {
		ids = append(ids, x)
	}
	return map[string]any{"id": u.ID, "name": u.Name, "role": u.Role, "driveIds": ids, "expires": u.Expires, "disabled": u.Disabled}
}
func (p *Platform) auth(token string) (PlatformUser, bool) {
	if len(token) != 64 {
		return PlatformUser{}, false
	}
	d := digestToken(token)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failed {
		return PlatformUser{}, false
	}
	for _, u := range p.state.Users {
		if !u.Disabled && time.Now().Before(u.Expires) && subtle.ConstantTimeCompare([]byte(u.Digest), []byte(d)) == 1 {
			return u, true
		}
	}
	return PlatformUser{}, false
}
func (p *Platform) allow(u PlatformUser) []string {
	ids := []string{}
	for id, fp := range u.Grants {
		if d, ok := p.s.store.GetDrive(id); ok && mountFingerprint(p.s.store, d) == fp {
			ids = append(ids, id)
		}
	}
	return ids
}
func eventAppend(s *platformState, e PlatformEvent) {
	s.Events = append([]PlatformEvent{e}, s.Events...)
	if len(s.Events) > 250 {
		s.Events = s.Events[:250]
	}
}
func (p *Platform) jobComplete(j AutoJob) {
	_ = p.mutate(func(s *platformState) error {
		if s.Plugins["job-notify"] {
			eventAppend(s, PlatformEvent{time.Now().UTC(), "automation", j.ID, j.Status})
		}
		return nil
	})
}
func (p *Platform) overview() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	users := []map[string]any{}
	for _, u := range p.state.Users {
		users = append(users, publicUser(u))
	}
	return map[string]any{"users": users, "devices": p.state.Devices, "events": p.state.Events, "failed": p.failed, "plugins": []PlatformPlugin{
		{"job-notify", "任务通知", "记录自动化任务完成和异常事件", p.state.Plugins["job-notify"]},
		{"device-monitor", "设备监控", "接受已授权客户端的心跳登记", p.state.Plugins["device-monitor"]},
	}}
}
func (p *Platform) admin(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, p.overview()) }
func (p *Platform) users(w http.ResponseWriter, r *http.Request) {
	var q struct {
		ID, Name, Role, Action string
		DriveIDs               []string
		Days                   int
	}
	if decodeJSON(r, &q) != nil {
		writeJSON(w, 400, map[string]string{"error": "无效请求"})
		return
	}
	var token string
	var out PlatformUser
	e := p.mutate(func(s *platformState) error {
		switch q.Action {
		case "create":
			q.Name = strings.TrimSpace(q.Name)
			if len(q.Name) == 0 || len(q.Name) > 120 || q.Role != "viewer" && q.Role != "operator" || q.Days < 1 || q.Days > 365 || len(q.DriveIDs) > 100 || len(s.Users) >= 100 {
				return errors.New("用户参数或数量无效")
			}
			grants := map[string]string{}
			for _, id := range q.DriveIDs {
				d, ok := p.s.store.GetDrive(id)
				if !ok {
					return errors.New("未知网盘")
				}
				grants[id] = mountFingerprint(p.s.store, d)
			}
			id, err := randomHexStrict(12)
			if err != nil {
				return err
			}
			token, err = randomHexStrict(32)
			if err != nil {
				return err
			}
			out = PlatformUser{ID: id, Name: q.Name, Role: q.Role, Grants: grants, Expires: time.Now().UTC().Add(time.Duration(q.Days) * 24 * time.Hour), Digest: digestToken(token)}
			s.Users = append(s.Users, out)
		case "rotate", "disable", "delete":
			found := false
			for i, u := range s.Users {
				if u.ID != q.ID {
					continue
				}
				found = true
				out = u
				switch q.Action {
				case "rotate":
					if q.Days < 1 || q.Days > 365 {
						return errors.New("有效期须为 1–365 天")
					}
					var err error
					token, err = randomHexStrict(32)
					if err != nil {
						return err
					}
					u.Digest = digestToken(token)
					u.Expires = time.Now().UTC().Add(time.Duration(q.Days) * 24 * time.Hour)
					u.Disabled = false
					s.Users[i] = u
					out = u
				case "disable":
					u.Disabled = true
					s.Users[i] = u
					out = u
				case "delete":
					s.Users = append(s.Users[:i], s.Users[i+1:]...)
					nodes := []PlatformDevice{}
					for _, d := range s.Devices {
						if d.UserID != u.ID {
							nodes = append(nodes, d)
						}
					}
					s.Devices = nodes
				}
				break
			}
			if !found {
				return errors.New("账户不存在")
			}
		default:
			return errors.New("未知操作")
		}
		eventAppend(s, PlatformEvent{time.Now().UTC(), "account", out.ID, q.Action})
		return nil
	})
	if e != nil {
		writeJSON(w, 400, map[string]string{"error": redactError(e)})
		return
	}
	writeJSON(w, 200, map[string]any{"user": publicUser(out), "token": token})
}
func (p *Platform) plugins(w http.ResponseWriter, r *http.Request) {
	var q struct {
		ID      string
		Enabled bool
	}
	if decodeJSON(r, &q) != nil || q.ID != "job-notify" && q.ID != "device-monitor" {
		writeJSON(w, 400, map[string]string{"error": "未知插件"})
		return
	}
	e := p.mutate(func(s *platformState) error {
		s.Plugins[q.ID] = q.Enabled
		eventAppend(s, PlatformEvent{time.Now().UTC(), "plugin", q.ID, "updated"})
		return nil
	})
	if e != nil {
		writeJSON(w, 500, map[string]string{"error": "插件配置保存失败"})
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
func containsID(ids []string, id string) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}
func ruleAllowed(r AutoRule, ids []string) bool {
	return containsID(ids, r.SourceDrive) && (r.TargetDrive == "" || containsID(ids, r.TargetDrive))
}
func (p *Platform) Handler(host string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setSecurityHeaders(w)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		h := r.Host
		if hh, _, e := net.SplitHostPort(h); e == nil {
			h = hh
		}
		h = strings.Trim(h, "[]")
		if !strings.EqualFold(h, host) {
			http.Error(w, "forbidden host", 403)
			return
		}
		if r.TLS != nil {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		if r.Method == "GET" && (r.URL.Path == "/" || r.URL.Path == "/platform.js" || r.URL.Path == "/en-platform.js" || r.URL.Path == "/i18n.js" || r.URL.Path == "/platform.css") {
			name, typ := "platform.html", "text/html; charset=utf-8"
			if r.URL.Path == "/" {
				language := r.URL.Query().Get("lang")
				if language == "en" || (language == "" && p.s.store.GetSettings().Language == "en") {
					name = "en-platform.html"
				}
			}
			if r.URL.Path == "/en-platform.js" {
				name, typ = "en-platform.js", "text/javascript; charset=utf-8"
			}
			if r.URL.Path == "/i18n.js" {
				name, typ = "i18n.js", "text/javascript; charset=utf-8"
			}
			if r.URL.Path == "/platform.js" {
				name, typ = "platform.js", "text/javascript; charset=utf-8"
			}
			if r.URL.Path == "/platform.css" {
				name, typ = "platform.css", "text/css; charset=utf-8"
			}
			b, e := fs.ReadFile(webFS, "web/"+name)
			if e != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", typ)
			_, _ = w.Write(b)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/v2/") {
			http.NotFound(w, r)
			return
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
			http.Error(w, "forbidden origin", 403)
			return
		}
		hdr := r.Header.Get("Authorization")
		u, ok := p.auth(strings.TrimPrefix(hdr, "Bearer "))
		if !strings.HasPrefix(hdr, "Bearer ") || !ok {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeJSON(w, 401, map[string]string{"error": "无效或已撤销的访问令牌"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16384)
		ids := p.allow(u)
		deny := func() { writeJSON(w, 403, map[string]string{"error": "权限不足"}) }
		fail := func() {
			writeJSON(w, 400, map[string]string{"error": "请求失败；请检查规则、索引及权限"})
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/me":
			writeJSON(w, 200, map[string]any{"id": u.ID, "name": u.Name, "role": u.Role, "expires": u.Expires, "version": AppVersion})
		case "GET /api/v2/drives":
			out := []map[string]string{}
			for _, d := range p.s.store.ListDrives(true) {
				if containsID(ids, d.ID) {
					out = append(out, map[string]string{"id": d.ID, "name": d.Name, "type": d.Type})
				}
			}
			writeJSON(w, 200, out)
		case "GET /api/v2/search":
			ctx, c := context.WithTimeout(r.Context(), 15*time.Second)
			defer c()
			q := indexQueryFrom(r)
			res, e := p.s.index.Search(ctx, q, ids)
			if e != nil {
				fail()
				return
			}
			for i := range res.Items {
				res.Items[i].Excerpt = ""
			}
			writeJSON(w, 200, res)
		case "GET /api/v2/rules", "GET /api/v2/jobs":
			st, _ := p.s.automation.State()
			rules := map[string]AutoRule{}
			out := []map[string]any{}
			for _, x := range st.Rules {
				if ruleAllowed(x, ids) {
					rules[x.ID] = x
					if r.URL.Path == "/api/v2/rules" {
						out = append(out, map[string]any{"id": x.ID, "name": x.Name, "kind": x.Kind, "revision": x.Revision, "enabled": x.Enabled})
					}
				}
			}
			if r.URL.Path == "/api/v2/jobs" {
				for _, j := range st.Jobs {
					if x, ok := rules[j.RuleID]; ok && x.Revision == j.Revision {
						out = append(out, map[string]any{"id": j.ID, "ruleName": j.RuleName, "kind": j.Kind, "status": j.Status, "started": j.Started, "ended": j.Ended, "copied": j.Copied, "failed": j.Failed, "conflicts": j.Conflicts})
					}
				}
			}
			writeJSON(w, 200, out)
		case "POST /api/v2/preview":
			if u.Role != "operator" {
				deny()
				return
			}
			var q struct{ ID string }
			if decodeJSON(r, &q) != nil {
				fail()
				return
			}
			rule, ok := p.s.automation.Rule(q.ID)
			if !ok || !ruleAllowed(rule, ids) {
				deny()
				return
			}
			plan, e := p.s.automation.Preview(r.Context(), q.ID)
			if e != nil || plan.Revision != rule.Revision {
				fail()
				return
			}
			// Do not return file paths or source/target contents in the remote plan.
			p.mu.Lock()
			for k, v := range p.previews {
				if time.Now().After(v.Expires) {
					delete(p.previews, k)
				}
			}
			p.previews[plan.Token] = remotePreview{u.ID, q.ID, plan.Revision, plan.Expires}
			p.mu.Unlock()
			writeJSON(w, 200, map[string]any{"token": plan.Token, "expires": plan.Expires, "actions": len(plan.Actions), "duplicateGroups": len(plan.Duplicates), "revision": plan.Revision})
		case "POST /api/v2/run":
			if u.Role != "operator" {
				deny()
				return
			}
			var q struct {
				ID, Token string
				Confirm   bool
			}
			if decodeJSON(r, &q) != nil || !q.Confirm {
				fail()
				return
			}
			p.mu.Lock()
			v, ok := p.previews[q.Token]
			if ok && v.User == u.ID && v.Rule == q.ID {
				delete(p.previews, q.Token)
			}
			p.mu.Unlock()
			if !ok || v.User != u.ID || v.Rule != q.ID || time.Now().After(v.Expires) {
				deny()
				return
			}
			if e := p.s.automation.startScoped(q.ID, q.Token, func(x AutoRule) bool { return x.Revision == v.Revision && ruleAllowed(x, p.allow(u)) }); e != nil {
				fail()
				return
			}
			writeJSON(w, 202, map[string]bool{"ok": true})
		case "GET /api/v2/devices":
			p.mu.Lock()
			out := []PlatformDevice{}
			for _, d := range p.state.Devices {
				if d.UserID == u.ID {
					out = append(out, d)
				}
			}
			p.mu.Unlock()
			writeJSON(w, 200, out)
		case "POST /api/v2/devices/checkin":
			if u.Role != "operator" {
				deny()
				return
			}
			var q struct{ ID, Name, Version string }
			if decodeJSON(r, &q) != nil || len(q.ID) < 1 || len(q.ID) > 100 || len(q.Name) < 1 || len(q.Name) > 100 || len(q.Version) > 50 {
				fail()
				return
			}
			e := p.mutate(func(s *platformState) error {
				if !s.Plugins["device-monitor"] {
					return errors.New("disabled")
				}
				d := PlatformDevice{q.ID, u.ID, q.Name, q.Version, time.Now().UTC()}
				for i, x := range s.Devices {
					if x.ID == d.ID && x.UserID == u.ID {
						s.Devices[i] = d
						return nil
					}
				}
				if len(s.Devices) >= 300 {
					return errors.New("limit")
				}
				s.Devices = append(s.Devices, d)
				eventAppend(s, PlatformEvent{time.Now().UTC(), "device", u.ID, "registered"})
				return nil
			})
			if e != nil {
				fail()
				return
			}
			writeJSON(w, 200, map[string]bool{"ok": true})
		default:
			http.NotFound(w, r)
		}
	})
}
