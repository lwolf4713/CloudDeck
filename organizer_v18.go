package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"clouddeck/drivers"
)

type SmartOrganizeRequest struct {
	DriveID      string `json:"driveId"`
	SourceDir    string `json:"sourceDir"`
	TargetDir    string `json:"targetDir"`
	Strategy     string `json:"strategy"` // "type", "date", "type_and_date", "size"
	MinSizeMB    int64  `json:"minSizeMB,omitempty"`
	Extensions   string `json:"extensions,omitempty"` // comma-separated optional filter
	DryRun       bool   `json:"dryRun"`
}

type OrganizeMovePlan struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Category string `json:"category"`
	Size     int64  `json:"size"`
	Status   string `json:"status,omitempty"` // planned, moved, skipped, failed, undone
	Error    string `json:"error,omitempty"`
}

type OrganizeBatchRun struct {
	ID         string             `json:"id"`
	DriveID    string             `json:"driveId"`
	SourceDir  string             `json:"sourceDir"`
	TargetDir  string             `json:"targetDir"`
	Strategy   string             `json:"strategy"`
	DryRun     bool               `json:"dryRun"`
	MovedCount int                `json:"movedCount"`
	FailedCount int               `json:"failedCount"`
	Undone     bool               `json:"undone"`
	CreatedAt  time.Time          `json:"createdAt"`
	UndoneAt   time.Time          `json:"undoneAt,omitempty"`
	Moves      []OrganizeMovePlan `json:"moves"`
}

type SmartOrganizer struct {
	mu        sync.RWMutex
	path      string
	getDriver func(string) (drivers.Driver, error)
	versions  *VersionManager
	alerts    *AlertCenter
	runs      []OrganizeBatchRun
}

func NewSmartOrganizer(dataDir string, getDriver func(string) (drivers.Driver, error), versions *VersionManager, alerts *AlertCenter) *SmartOrganizer {
	so := &SmartOrganizer{
		path:      filepath.Join(dataDir, "organizer_runs.json"),
		getDriver: getDriver,
		versions:  versions,
		alerts:    alerts,
	}
	so.load()
	return so
}

func (so *SmartOrganizer) load() {
	raw, err := os.ReadFile(so.path)
	if err != nil {
		return
	}
	var runs []OrganizeBatchRun
	if err := json.Unmarshal(raw, &runs); err == nil {
		so.runs = runs
	}
}

func (so *SmartOrganizer) saveLocked() {
	raw, err := json.MarshalIndent(so.runs, "", "  ")
	if err != nil {
		return
	}
	_ = atomicWriteFile(so.path, raw, 0o600)
}

func classifyArchiveFolder(name string) (folder string, cat string) {
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
	switch ext {
	case "pdf":
		return "PDF文档", "pdf"
	case "xls", "xlsx", "csv", "ods", "numbers":
		return "Excel表格", "excel"
	case "doc", "docx", "ppt", "pptx", "txt", "md", "rtf", "epub":
		return "办公文档", "doc"
	case "jpg", "jpeg", "png", "gif", "webp", "bmp", "heic", "avif", "svg", "raw":
		return "图片", "image"
	case "mp4", "mkv", "avi", "mov", "wmv", "flv", "webm", "m4v", "ts":
		return "视频", "video"
	case "mp3", "flac", "wav", "aac", "ogg", "m4a", "wma", "opus":
		return "音频", "audio"
	case "zip", "rar", "7z", "tar", "gz", "bz2", "xz", "iso":
		return "压缩包", "archive"
	default:
		c, _ := classifyCategoryV17(name, false)
		if c == "code" {
			return "代码与配置", "code"
		}
		return "其他文件", "other"
	}
}

func (so *SmartOrganizer) Run(ctx context.Context, req SmartOrganizeRequest) (OrganizeBatchRun, error) {
	drv, err := so.getDriver(req.DriveID)
	if err != nil {
		return OrganizeBatchRun{}, err
	}
	srcDir := cleanVPath(req.SourceDir)
	dstDir := cleanVPath(req.TargetDir)
	if dstDir == "" {
		dstDir = srcDir
	}
	if req.Strategy == "" {
		req.Strategy = "type"
	}

	extFilter := map[string]bool{}
	if strings.TrimSpace(req.Extensions) != "" {
		for _, p := range strings.Split(req.Extensions, ",") {
			e := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(p), "."))
			if e != "" {
				extFilter[e] = true
			}
		}
	}

	entries, err := drv.List(ctx, srcDir)
	if err != nil {
		return OrganizeBatchRun{}, err
	}

	idHex, _ := randomHexStrict(5)
	batch := OrganizeBatchRun{
		ID:        "org-" + idHex,
		DriveID:   req.DriveID,
		SourceDir: srcDir,
		TargetDir: dstDir,
		Strategy:  req.Strategy,
		DryRun:    req.DryRun,
		CreatedAt: time.Now().UTC(),
		Moves:     []OrganizeMovePlan{},
	}

	minBytes := req.MinSizeMB * 1024 * 1024
	for _, e := range entries {
		if e.IsDir {
			continue
		}
		if minBytes > 0 && e.Size < minBytes {
			continue
		}
		ext := strings.ToLower(strings.TrimPrefix(path.Ext(e.Name), "."))
		if len(extFilter) > 0 && !extFilter[ext] {
			continue
		}
		folder, cat := classifyArchiveFolder(e.Name)
		dateSub := e.ModTime.Format("2006/01")
		if e.ModTime.IsZero() {
			dateSub = time.Now().Format("2006/01")
		}
		var sub string
		switch req.Strategy {
		case "date":
			sub = dateSub
		case "type_and_date":
			sub = path.Join(folder, dateSub)
		case "size":
			if e.Size >= 100<<20 {
				sub = "大文件(>=100MB)"
			} else if e.Size >= 10<<20 {
				sub = "中等文件(10-100MB)"
			} else {
				sub = "常规文件(<10MB)"
			}
		default:
			sub = folder
		}
		destFolder := path.Join(dstDir, sub)
		destPath := path.Join(destFolder, e.Name)
		if destPath == e.Path {
			continue
		}
		plan := OrganizeMovePlan{
			From:     e.Path,
			To:       destPath,
			Category: cat,
			Size:     e.Size,
			Status:   "planned",
		}
		if !req.DryRun {
			_ = drv.Mkdir(ctx, destFolder)
			finalDst, skipped, _, rerr := resolveConflictPath(ctx, drv, destPath, "rename")
			if rerr != nil {
				plan.Status = "failed"
				plan.Error = RedactSecrets(rerr.Error())
				batch.FailedCount++
			} else if skipped {
				plan.Status = "skipped"
			} else {
				plan.To = finalDst
				if merr := drv.Move(ctx, e.Path, finalDst); merr != nil {
					plan.Status = "failed"
					plan.Error = RedactSecrets(merr.Error())
					batch.FailedCount++
				} else {
					plan.Status = "moved"
					batch.MovedCount++
				}
			}
		}
		batch.Moves = append(batch.Moves, plan)
	}

	if !req.DryRun && len(batch.Moves) > 0 {
		so.mu.Lock()
		so.runs = append([]OrganizeBatchRun{batch}, so.runs...)
		if len(so.runs) > 50 {
			so.runs = so.runs[:50]
		}
		so.saveLocked()
		so.mu.Unlock()
		if so.alerts != nil {
			so.alerts.RecordAudit("smart_organize", req.DriveID+":"+srcDir, fmt.Sprintf("智能归档 %d 个文件（失败 %d）", batch.MovedCount, batch.FailedCount), map[string]any{
				"runId": batch.ID, "strategy": req.Strategy,
			})
		}
	}
	return batch, nil
}

// Undo reverses a previously executed smart organize batch by moving files back to their original paths.
func (so *SmartOrganizer) Undo(ctx context.Context, runID string) (OrganizeBatchRun, error) {
	so.mu.RLock()
	idx := -1
	var target OrganizeBatchRun
	for i, r := range so.runs {
		if r.ID == runID {
			idx = i
			target = r
			break
		}
	}
	so.mu.RUnlock()
	if idx < 0 {
		return OrganizeBatchRun{}, os.ErrNotExist
	}
	if target.Undone {
		return target, errors.New("this organize run has already been undone")
	}
	drv, err := so.getDriver(target.DriveID)
	if err != nil {
		return OrganizeBatchRun{}, err
	}
	restored := 0
	for i := len(target.Moves) - 1; i >= 0; i-- {
		m := &target.Moves[i]
		if m.Status != "moved" {
			continue
		}
		parent := path.Dir(m.From)
		if parent != "/" && parent != "." {
			_ = drv.Mkdir(ctx, parent)
		}
		if err := drv.Move(ctx, m.To, m.From); err != nil {
			m.Error = "撤销失败: " + RedactSecrets(err.Error())
		} else {
			m.Status = "undone"
			restored++
		}
	}
	target.Undone = true
	target.UndoneAt = time.Now().UTC()

	so.mu.Lock()
	for i := range so.runs {
		if so.runs[i].ID == runID {
			so.runs[i] = target
			break
		}
	}
	so.saveLocked()
	so.mu.Unlock()

	if so.alerts != nil {
		so.alerts.RecordAudit("smart_organize_undo", target.DriveID+":"+target.SourceDir, fmt.Sprintf("已撤销智能归档，恢复 %d 个文件", restored), map[string]any{"runId": runID})
	}
	return target, nil
}

func (so *SmartOrganizer) ListRuns() []OrganizeBatchRun {
	so.mu.RLock()
	defer so.mu.RUnlock()
	out := make([]OrganizeBatchRun, len(so.runs))
	copy(out, so.runs)
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}
