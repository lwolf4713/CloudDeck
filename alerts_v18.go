package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type AlertItem struct {
	ID         string    `json:"id"`
	Severity   string    `json:"severity"` // info, warning, critical
	Category   string    `json:"category"` // drive, sync, backup, storage, automation, security
	Title      string    `json:"title"`
	Message    string    `json:"message"`
	DriveID    string    `json:"driveId,omitempty"`
	Resolved   bool      `json:"resolved"`
	CreatedAt  time.Time `json:"createdAt"`
	ResolvedAt time.Time `json:"resolvedAt,omitempty"`
}

type AuditLogEntry struct {
	ID        string    `json:"id"`
	Action    string    `json:"action"`
	Target    string    `json:"target"`
	Summary   string    `json:"summary"`
	Status    string    `json:"status"` // ok, warn, error
	Details   string    `json:"details,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

type AlertSummary struct {
	Total      int `json:"total"`
	Unresolved int `json:"unresolved"`
	Critical   int `json:"critical"`
	Warning    int `json:"warning"`
	Info       int `json:"info"`
}

type alertsDiskFile struct {
	Alerts []AlertItem     `json:"alerts"`
	Audits []AuditLogEntry `json:"audits"`
}

type AlertCenter struct {
	mu     sync.RWMutex
	path   string
	alerts []AlertItem
	audits []AuditLogEntry
}

func NewAlertCenter(dataDir string) *AlertCenter {
	ac := &AlertCenter{
		path: filepath.Join(dataDir, "alerts_audit.json"),
	}
	ac.load()
	return ac
}

func (ac *AlertCenter) load() {
	raw, err := os.ReadFile(ac.path)
	if err != nil {
		return
	}
	var df alertsDiskFile
	if err := json.Unmarshal(raw, &df); err == nil {
		ac.alerts = df.Alerts
		ac.audits = df.Audits
	}
}

func (ac *AlertCenter) saveLocked() {
	raw, err := json.MarshalIndent(alertsDiskFile{
		Alerts: ac.alerts,
		Audits: ac.audits,
	}, "", "  ")
	if err != nil {
		return
	}
	_ = atomicWriteFile(ac.path, raw, 0o600)
}

func (ac *AlertCenter) Emit(severity, category, title, message, driveID string) AlertItem {
	if severity != "critical" && severity != "warning" {
		severity = "info"
	}
	if category == "" {
		category = "system"
	}
	id, err := randomHexStrict(5)
	if err != nil {
		id = time.Now().Format("150405.000")
	}
	item := AlertItem{
		ID:        "alt-" + id,
		Severity:  severity,
		Category:  category,
		Title:     RedactSecrets(title),
		Message:   RedactSecrets(message),
		DriveID:   driveID,
		CreatedAt: time.Now().UTC(),
	}
	ac.mu.Lock()
	ac.alerts = append([]AlertItem{item}, ac.alerts...)
	if len(ac.alerts) > 200 {
		ac.alerts = ac.alerts[:200]
	}
	ac.saveLocked()
	ac.mu.Unlock()
	return item
}

func (ac *AlertCenter) RecordAudit(action, target, summary string, details map[string]any) AuditLogEntry {
	return ac.RecordAuditStatus(action, target, summary, "ok", details)
}

func (ac *AlertCenter) RecordAuditStatus(action, target, summary, status string, details map[string]any) AuditLogEntry {
	if status != "warn" && status != "error" {
		status = "ok"
	}
	id, err := randomHexStrict(5)
	if err != nil {
		id = time.Now().Format("150405.000")
	}
	detailStr := ""
	if len(details) > 0 {
		if raw, err := json.Marshal(details); err == nil {
			detailStr = RedactSecrets(string(raw))
		}
	}
	entry := AuditLogEntry{
		ID:        "aud-" + id,
		Action:    action,
		Target:    RedactSecrets(target),
		Summary:   RedactSecrets(summary),
		Status:    status,
		Details:   detailStr,
		CreatedAt: time.Now().UTC(),
	}
	ac.mu.Lock()
	ac.audits = append([]AuditLogEntry{entry}, ac.audits...)
	if len(ac.audits) > 500 {
		ac.audits = ac.audits[:500]
	}
	ac.saveLocked()
	ac.mu.Unlock()
	return entry
}

func (ac *AlertCenter) ListAlerts(severity, category string, unresolvedOnly bool) []AlertItem {
	ac.mu.RLock()
	defer ac.mu.RUnlock()
	out := make([]AlertItem, 0, len(ac.alerts))
	for _, a := range ac.alerts {
		if unresolvedOnly && a.Resolved {
			continue
		}
		if severity != "" && severity != "all" && a.Severity != severity {
			continue
		}
		if category != "" && category != "all" && a.Category != category {
			continue
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

func (ac *AlertCenter) ResolveAlert(id string) error {
	ac.mu.Lock()
	defer ac.mu.Unlock()
	for i := range ac.alerts {
		if ac.alerts[i].ID == id {
			ac.alerts[i].Resolved = true
			ac.alerts[i].ResolvedAt = time.Now().UTC()
			ac.saveLocked()
			return nil
		}
	}
	return os.ErrNotExist
}

func (ac *AlertCenter) ResolveAll() int {
	ac.mu.Lock()
	defer ac.mu.Unlock()
	now := time.Now().UTC()
	n := 0
	for i := range ac.alerts {
		if !ac.alerts[i].Resolved {
			ac.alerts[i].Resolved = true
			ac.alerts[i].ResolvedAt = now
			n++
		}
	}
	if n > 0 {
		ac.saveLocked()
	}
	return n
}

func (ac *AlertCenter) ListAudit(query, action string, limit int) []AuditLogEntry {
	ac.mu.RLock()
	defer ac.mu.RUnlock()
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	q := strings.ToLower(strings.TrimSpace(query))
	out := make([]AuditLogEntry, 0, len(ac.audits))
	for _, e := range ac.audits {
		if action != "" && action != "all" && e.Action != action {
			continue
		}
		if q != "" {
			hay := strings.ToLower(e.Action + " " + e.Target + " " + e.Summary + " " + e.Details)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, e)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func (ac *AlertCenter) Summary() AlertSummary {
	ac.mu.RLock()
	defer ac.mu.RUnlock()
	var s AlertSummary
	s.Total = len(ac.alerts)
	for _, a := range ac.alerts {
		if !a.Resolved {
			s.Unresolved++
			switch a.Severity {
			case "critical":
				s.Critical++
			case "warning":
				s.Warning++
			default:
				s.Info++
			}
		}
	}
	return s
}
