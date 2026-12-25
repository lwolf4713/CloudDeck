package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"clouddeck/drivers"
)

const autoFileLimit = 1500
const autoDirLimit = 500
const autoJobLimit = 120

type AutoRule struct {
	ID              string    `json:"id"`
	Revision        int       `json:"revision"`
	Name            string    `json:"name"`
	Kind            string    `json:"kind"` // sync, archive, backup, duplicates
	SourceDrive     string    `json:"sourceDrive"`
	SourceDir       string    `json:"sourceDir"`
	TargetDrive     string    `json:"targetDrive"`
	TargetDir       string    `json:"targetDir"`
	Direction       string    `json:"direction"`
	Conflict        string    `json:"conflict"`
	Category        string    `json:"category"`
	MinBytes        int64     `json:"minBytes"`
	MaxBytes        int64     `json:"maxBytes"`
	Schedule        string    `json:"schedule"` // manual, daily, weekly, monthly, interval
	IntervalMinutes int       `json:"intervalMinutes"`
	Enabled         bool      `json:"enabled"`
	NextRun         time.Time `json:"nextRun"`
}
type AutoFile struct {
	Drive    string    `json:"drive"`
	Path     string    `json:"path"`
	Relative string    `json:"relative"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
	SHA256   string    `json:"sha256"`
}
type AutoAction struct {
	Source      AutoFile `json:"source"`
	TargetDrive string   `json:"targetDrive"`
	TargetPath  string   `json:"targetPath"`
	Kind        string   `json:"kind"`
	Result      string   `json:"result,omitempty"`
}
type AutoDuplicate struct {
	SHA256 string     `json:"sha256"`
	Size   int64      `json:"size"`
	Files  []AutoFile `json:"files"`
}
type AutoPlan struct {
	RuleID     string          `json:"ruleId"`
	Revision   int             `json:"revision"`
	Token      string          `json:"token,omitempty"`
	Expires    time.Time       `json:"expires"`
	Actions    []AutoAction    `json:"actions"`
	Duplicates []AutoDuplicate `json:"duplicates"`
}
type BackupRef struct {
	OriginalDrive string `json:"originalDrive"`
	OriginalPath  string `json:"originalPath"`
	TargetDrive   string `json:"targetDrive"`
	ObjectPath    string `json:"objectPath"`
	SHA256        string `json:"sha256"`
	Size          int64  `json:"size"`
}
type BackupSnapshot struct {
	ID        string      `json:"id"`
	RuleID    string      `json:"ruleId"`
	Created   time.Time   `json:"created"`
	Files     []BackupRef `json:"files"`
	Healthy   string      `json:"healthy"`
	CheckedAt time.Time   `json:"checkedAt"`
}
type AutoJob struct {
	ID         string          `json:"id"`
	RuleID     string          `json:"ruleId"`
	RuleName   string          `json:"ruleName"`
	Revision   int             `json:"revision"`
	Kind       string          `json:"kind"`
	Status     string          `json:"status"`
	Started    time.Time       `json:"started"`
	Ended      time.Time       `json:"ended"`
	Copied     int             `json:"copied"`
	Skipped    int             `json:"skipped"`
	Failed     int             `json:"failed"`
	Conflicts  int             `json:"conflicts"`
	Error      string          `json:"error,omitempty"`
	Actions    []AutoAction    `json:"actions"`
	Duplicates []AutoDuplicate `json:"duplicates"`
	SnapshotID string          `json:"snapshotId,omitempty"`
}
type AutoState struct {
	Rules     []AutoRule       `json:"rules"`
	Jobs      []AutoJob        `json:"jobs"`
	Snapshots []BackupSnapshot `json:"snapshots"`
}
type AutoEngine struct {
	mu         sync.Mutex
	cleanupMu  sync.Mutex
	file       string
	store      *Store
	getDriver  func(string) (drivers.Driver, error)
	state      AutoState
	previews   map[string]AutoPlan
	running    map[string]context.CancelFunc
	ctx        context.Context
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	closed     bool
	stateError bool
	onComplete func(AutoJob)
}

func NewAutoEngine(store *Store, getDriver func(string) (drivers.Driver, error)) *AutoEngine {
	ctx, cancel := context.WithCancel(context.Background())
	a := &AutoEngine{file: filepath.Join(store.DataDir(), "automation-v18.json"), store: store, getDriver: getDriver, previews: map[string]AutoPlan{}, running: map[string]context.CancelFunc{}, ctx: ctx, cancel: cancel}
	a.state = AutoState{Rules: []AutoRule{}, Jobs: []AutoJob{}, Snapshots: []BackupSnapshot{}}
	if b, e := os.ReadFile(a.file); e == nil {
		if json.Unmarshal(b, &a.state) != nil {
			a.stateError = true
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		a.stateError = true
	}
	if !a.stateError {
		changed := false
		for i := range a.state.Jobs {
			if a.state.Jobs[i].Status == "running" {
				a.state.Jobs[i].Status = "interrupted"
				a.state.Jobs[i].Ended = time.Now().UTC()
				a.state.Jobs[i].Error = "程序退出或中断；任务未自动重放"
				changed = true
			}
		}
		if changed && a.saveLocked() != nil {
			a.stateError = true
		}
	}
	a.wg.Add(1)
	go a.scheduler()
	return a
}
func (a *AutoEngine) saveLocked() error {
	if a.stateError {
		return errors.New("自动化数据库异常，未覆盖原记录")
	}
	return atomicWriteJSON(a.file, a.state, 0600)
}
func (a *AutoEngine) Close() {
	a.mu.Lock()
	if !a.closed {
		a.closed = true
		a.cancel()
	}
	a.mu.Unlock()
	a.wg.Wait()
}
func (a *AutoEngine) State() (AutoState, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, _ := json.Marshal(a.state)
	var out AutoState
	_ = json.Unmarshal(b, &out)
	return out, a.stateError
}
func (a *AutoEngine) findLocked(id string) (AutoRule, bool) {
	for _, r := range a.state.Rules {
		if r.ID == id {
			return r, true
		}
	}
	return AutoRule{}, false
}
func (a *AutoEngine) Rule(id string) (AutoRule, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.findLocked(id)
}
func nextAuto(r AutoRule, now time.Time) time.Time {
	switch r.Schedule {
	case "daily":
		return now.AddDate(0, 0, 1)
	case "weekly":
		return now.AddDate(0, 0, 7)
	case "monthly":
		return now.AddDate(0, 1, 0)
	case "interval":
		return now.Add(time.Duration(r.IntervalMinutes) * time.Minute)
	}
	return time.Time{}
}
func reservedAuto(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == ".clouddeck-backup" || seg == ".clouddeck-conflicts" || seg == ".clouddeck_trash" || strings.HasPrefix(seg, ".clouddeck_tmp_") || strings.HasPrefix(seg, ".clouddeck-download-") {
			return true
		}
	}
	return false
}
func pathWithin(base, p string) bool {
	return base == "/" || p == base || strings.HasPrefix(p, strings.TrimSuffix(base, "/")+"/")
}
func localActual(root, p string) string {
	full := filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(p, "/")))
	full, _ = filepath.Abs(full)
	// Resolve existing ancestor (incl symlinks) and reattach missing suffix.
	cur := full
	var parts []string
	for {
		if resolved, e := filepath.EvalSymlinks(cur); e == nil {
			for i := len(parts) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, parts[i])
			}
			return strings.ToLower(filepath.Clean(resolved))
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return strings.ToLower(full)
		}
		parts = append(parts, filepath.Base(cur))
		cur = parent
	}
}
func localOverlap(x, y string) bool {
	within := func(a, b string) bool {
		r, e := filepath.Rel(a, b)
		return e == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
	}
	return within(x, y) || within(y, x)
}
func (a *AutoEngine) disjoint(sd, sp, td, tp string) bool {

	x, ok := a.store.GetDrive(sd)
	y, ok2 := a.store.GetDrive(td)
	if !ok || !ok2 {
		return false
	}
	if x.Type == "local" && y.Type == "local" {
		return !localOverlap(localActual(x.RootPath, sp), localActual(y.RootPath, tp))
	}
	// Aliases for the same provider are conservatively treated as overlapping.
	if sd == td {
		return !pathWithin(sp, tp) && !pathWithin(tp, sp)
	}
	if x.Type == y.Type && x.Type != "local" && strings.EqualFold(strings.TrimRight(x.Endpoint, "/"), strings.TrimRight(y.Endpoint, "/")) && x.Bucket == y.Bucket {
		return !pathWithin(sp, tp) && !pathWithin(tp, sp)
	}
	return true
}
func (a *AutoEngine) validate(r *AutoRule) error {
	r.Name = strings.TrimSpace(r.Name)
	if r.Name == "" || len(r.Name) > 120 {
		return errors.New("请输入规则名称（120 字节以内）")
	}
	switch r.Kind {
	case "sync", "archive", "backup", "duplicates":
	default:
		return errors.New("不支持的规则类型")
	}
	if r.SourceDrive == "" || r.TargetDrive == "" {
		return errors.New("请选择源和目标网盘")
	}
	var e error
	r.SourceDir, e = drivers.CleanRemotePath(r.SourceDir)
	if e != nil {
		return e
	}
	r.TargetDir, e = drivers.CleanRemotePath(r.TargetDir)
	if e != nil {
		return e
	}
	if reservedAuto(r.SourceDir) || reservedAuto(r.TargetDir) || !a.disjoint(r.SourceDrive, r.SourceDir, r.TargetDrive, r.TargetDir) {
		return errors.New("源与目标范围重叠、无效或使用保留路径")
	}
	if r.Direction == "" {
		r.Direction = "oneway"
	}
	if r.Direction != "oneway" && r.Direction != "twoway" {
		return errors.New("无效同步方向")
	}
	if r.Kind != "sync" {
		r.Direction = "oneway"
	}
	if r.Conflict == "" {
		r.Conflict = "skip"
	}
	if r.Conflict != "skip" && r.Conflict != "keep_both" {
		return errors.New("仅支持跳过或保留冲突副本")
	}
	switch r.Category {
	case "", "all", "image", "video", "audio", "doc", "archive", "other":
	default:
		return errors.New("无效分类")
	}
	if r.MinBytes < 0 || r.MaxBytes < 0 || (r.MaxBytes > 0 && r.MinBytes > r.MaxBytes) {
		return errors.New("无效文件大小筛选")
	}
	switch r.Schedule {
	case "manual", "daily", "weekly", "monthly":
	case "interval":
		if r.IntervalMinutes < 5 || r.IntervalMinutes > 43200 {
			return errors.New("定时间隔须为 5–43200 分钟")
		}
	default:
		return errors.New("无效调度设置")
	}
	if r.Schedule == "manual" {
		r.Enabled = false
	}
	src, e := a.getDriver(r.SourceDrive)
	if e != nil {
		return errors.New("源网盘不可用")
	}
	dst, e := a.getDriver(r.TargetDrive)
	if e != nil {
		return errors.New("目标网盘不可用")
	}
	if r.Kind != "duplicates" {
		if _, ok := dst.(drivers.NewFileWriter); !ok {
			return errors.New("目标网盘不支持安全新建写入")
		}
		if r.Direction == "twoway" {
			if _, ok := src.(drivers.NewFileWriter); !ok {
				return errors.New("源网盘不支持双向安全写入")
			}
		}
	}
	return nil
}
func (a *AutoEngine) SaveRule(r AutoRule) (AutoRule, error) {
	if e := a.validate(&r); e != nil {
		return r, e
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.stateError {
		return r, errors.New("自动化引擎不可用")
	}
	old := append([]AutoRule(nil), a.state.Rules...)
	if r.ID == "" {
		if len(old) >= 100 {
			return r, errors.New("规则数量已达上限")
		}
		id, e := randomHexStrict(12)
		if e != nil {
			return r, e
		}
		r.ID = id
		r.Revision = 1
		r.NextRun = time.Time{}
		if r.Enabled {
			r.NextRun = nextAuto(r, time.Now().UTC())
		}
		a.state.Rules = append(a.state.Rules, r)
	} else {
		prev, ok := a.findLocked(r.ID)
		if !ok {
			return r, errors.New("规则不存在")
		}
		if _, busy := a.running[r.ID]; busy {
			return r, errors.New("运行中不能编辑规则")
		}
		if r.Revision != prev.Revision {
			return r, errors.New("规则已更新，请刷新")
		}
		r.Revision++
		r.NextRun = time.Time{}
		if r.Enabled {
			r.NextRun = nextAuto(r, time.Now().UTC())
		}
		for i := range a.state.Rules {
			if a.state.Rules[i].ID == r.ID {
				a.state.Rules[i] = r
				break
			}
		}
	}
	if e := a.saveLocked(); e != nil {
		a.state.Rules = old
		return r, e
	}
	return r, nil
}
func (a *AutoEngine) DeleteRule(id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, busy := a.running[id]; busy {
		return errors.New("运行中不能删除")
	}
	old := append([]AutoRule(nil), a.state.Rules...)
	for i, r := range a.state.Rules {
		if r.ID == id {
			a.state.Rules = append(a.state.Rules[:i], a.state.Rules[i+1:]...)
			if e := a.saveLocked(); e != nil {
				a.state.Rules = old
				return e
			}
			return nil
		}
	}
	return drivers.ErrNotFound
}
func (a *AutoEngine) Cancel(id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if c, ok := a.running[id]; ok {
		c()
		return nil
	}
	return errors.New("规则没有运行中的任务")
}
func (a *AutoEngine) scheduler() {
	defer a.wg.Done()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-a.ctx.Done():
			return
		case now := <-tick.C:
			st, bad := a.State()
			if bad {
				continue
			}
			for _, r := range st.Rules {
				if r.Enabled && !r.NextRun.IsZero() && !now.Before(r.NextRun) {
					_ = a.start(r.ID, "", true)
				}
			}
		}
	}
}

// Strict bounded traversal. Missing source directories or incomplete listings
// fail closed instead of pretending that an empty scan is successful.
func scanAuto(ctx context.Context, drv drivers.Driver, base string, limit int) ([]drivers.FileEntry, error) {
	if drv.Type() != "s3" {
		st, e := drv.Stat(ctx, base)
		if e != nil || !st.IsDir {
			return nil, errors.New("目录不存在或不可访问")
		}
	}
	var result []drivers.FileEntry
	stack := []string{base}
	seen := map[string]bool{}
	for len(stack) > 0 {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		p := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[p] || len(seen) >= autoDirLimit {
			return nil, errors.New("目录重复或扫描超过 500 个目录")
		}
		seen[p] = true
		entries, e := drv.List(ctx, p)
		if e != nil {
			return nil, errors.New("扫描目录失败")
		}
		for _, it := range entries {
			clean, e := drivers.CleanRemotePath(it.Path)
			if e != nil || path.Dir(clean) != p || clean == p {
				return nil, errors.New("驱动返回不安全的路径")
			}
			if reservedAuto(clean) {
				continue
			}
			if it.IsDir {
				if strings.Count(clean, "/")-strings.Count(base, "/") > 32 {
					return nil, errors.New("目录深度超过限制")
				}
				stack = append(stack, clean)
			} else {
				if it.Size < 0 {
					return nil, errors.New("文件大小未知")
				}
				if len(result) >= limit {
					return nil, fmt.Errorf("扫描超过 %d 文件，请缩小规则范围", limit)
				}
				it.Path = clean
				result = append(result, it)
			}
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Path < result[j].Path })
	return result, nil
}
func (a *AutoEngine) listed(ctx context.Context, drive, base string, r AutoRule) ([]AutoFile, error) {
	drv, e := a.getDriver(drive)
	if e != nil {
		return nil, errors.New("网盘不可用")
	}
	list, e := scanAuto(ctx, drv, base, autoFileLimit)
	if e != nil {
		return nil, e
	}
	out := make([]AutoFile, 0, len(list))
	for _, it := range list {
		if r.Category != "" && r.Category != "all" && it.Category != r.Category {
			continue
		}
		if it.Size < r.MinBytes || (r.MaxBytes > 0 && it.Size > r.MaxBytes) {
			continue
		}
		h, e := hashFull(ctx, drv, it.Path)
		if e != nil || h.Size != it.Size || len(h.SHA256) != 64 {
			return nil, errors.New("源文件哈希验证失败或文件已变化")
		}
		out = append(out, AutoFile{Drive: drive, Path: it.Path, Relative: strings.TrimPrefix(strings.TrimPrefix(it.Path, base), "/"), Size: it.Size, Modified: it.ModTime, SHA256: h.SHA256})
	}
	return out, nil
}
func ensureAutoDir(ctx context.Context, drv drivers.Driver, p string) error {
	if p == "/" {
		return nil
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	if drv.Type() == "s3" {
		return nil
	}
	st, e := drv.Stat(ctx, p)
	if e == nil {
		if !st.IsDir {
			return errors.New("目标父路径已存在且不是文件夹")
		}
		return nil
	}
	if !errors.Is(e, drivers.ErrNotFound) {
		return errors.New("目标目录检查失败")
	}
	if e = ensureAutoDir(ctx, drv, path.Dir(p)); e != nil {
		return e
	}
	if e = drv.Mkdir(ctx, p); e != nil {
		st, e2 := drv.Stat(ctx, p)
		if e2 != nil || !st.IsDir {
			return errors.New("创建目标目录失败")
		}
	}
	return nil
}
func (a *AutoEngine) action(ctx context.Context, f AutoFile, dst, dir string, r AutoRule) (AutoAction, error) {
	x := AutoAction{Source: f, TargetDrive: dst, Kind: "copy"}
	switch r.Kind {
	case "archive":
		cat, _, _ := drivers.ClassifyFile(path.Base(f.Path), false)
		x.TargetPath = path.Join(dir, cat, f.Relative)
	case "backup":
		x.Kind = "backup"
		x.TargetPath = path.Join(dir, ".clouddeck-backup", r.ID, f.SHA256[:2], f.SHA256)
	default:
		x.TargetPath = path.Join(dir, f.Relative)
	}
	drv, e := a.getDriver(dst)
	if e != nil {
		return x, errors.New("目标网盘不可用")
	}
	st, e := drv.Stat(ctx, x.TargetPath)
	if errors.Is(e, drivers.ErrNotFound) {
		return x, nil
	}
	if e != nil {
		return x, errors.New("目标检查失败")
	}
	if !st.IsDir && st.Size == f.Size {
		h, e := hashFull(ctx, drv, x.TargetPath)
		if e != nil {
			return x, errors.New("目标哈希校验失败")
		}
		if h.SHA256 == f.SHA256 && h.Size == f.Size {
			x.Kind = "same"
			return x, nil
		}
	}
	if r.Kind == "backup" {
		return x, errors.New("备份对象已存在但哈希不一致；需要人工处理")
	}
	if r.Conflict == "skip" {
		x.Kind = "conflict"
		return x, nil
	}
	x.TargetPath = path.Join(dir, ".clouddeck-conflicts", r.ID, path.Dir(f.Relative), path.Base(f.Relative)+"."+f.SHA256[:12])
	x.Kind = "conflict-copy"
	st, e = drv.Stat(ctx, x.TargetPath)
	if errors.Is(e, drivers.ErrNotFound) {
		return x, nil
	}
	if e != nil {
		return x, errors.New("冲突文件检查失败")
	}
	if !st.IsDir && st.Size == f.Size {
		h, e := hashFull(ctx, drv, x.TargetPath)
		if e == nil && h.Size == f.Size && h.SHA256 == f.SHA256 {
			x.Kind = "same"
			return x, nil
		}
	}
	x.Kind = "conflict"
	return x, nil
}
func (a *AutoEngine) buildPlan(ctx context.Context, r AutoRule) (AutoPlan, error) {
	p := AutoPlan{RuleID: r.ID, Revision: r.Revision, Actions: []AutoAction{}, Duplicates: []AutoDuplicate{}}
	if !a.disjoint(r.SourceDrive, r.SourceDir, r.TargetDrive, r.TargetDir) {
		return p, errors.New("源目标范围已变化或重叠")
	}
	files, e := a.listed(ctx, r.SourceDrive, r.SourceDir, r)
	if e != nil {
		return p, e
	}
	if r.Kind == "duplicates" || r.Direction == "twoway" {
		other, e := a.listed(ctx, r.TargetDrive, r.TargetDir, r)
		if e != nil {
			return p, e
		}
		if r.Kind == "duplicates" {
			groups := map[string][]AutoFile{}
			for _, f := range append(files, other...) {
				groups[f.SHA256] = append(groups[f.SHA256], f)
			}
			for h, fs := range groups {
				if len(fs) > 1 {
					p.Duplicates = append(p.Duplicates, AutoDuplicate{SHA256: h, Size: fs[0].Size, Files: fs})
				}
			}
			sort.Slice(p.Duplicates, func(i, j int) bool { return p.Duplicates[i].SHA256 < p.Duplicates[j].SHA256 })
			return p, nil
		}
		for _, f := range other {
			x, e := a.action(ctx, f, r.SourceDrive, r.SourceDir, r)
			if e != nil {
				return p, e
			}
			p.Actions = append(p.Actions, x)
		}
	}
	for _, f := range files {
		x, e := a.action(ctx, f, r.TargetDrive, r.TargetDir, r)
		if e != nil {
			return p, e
		}
		p.Actions = append(p.Actions, x)
	}
	return p, nil
}
func (a *AutoEngine) Preview(ctx context.Context, id string) (AutoPlan, error) {
	r, ok := a.Rule(id)
	if !ok {
		return AutoPlan{}, drivers.ErrNotFound
	}
	ctx, c := context.WithTimeout(ctx, 2*time.Minute)
	defer c()
	p, e := a.buildPlan(ctx, r)
	if e != nil {
		return p, e
	}
	p.Token, e = randomHexStrict(20)
	if e != nil {
		return p, e
	}
	p.Expires = time.Now().Add(10 * time.Minute)
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, v := range a.previews {
		if time.Now().After(v.Expires) {
			delete(a.previews, k)
		}
	}
	if len(a.previews) >= 20 {
		return p, errors.New("预览队列已满，请稍后再试")
	}
	current, ok := a.findLocked(id)
	if !ok || current.Revision != r.Revision {
		return p, errors.New("预览期间规则已变化")
	}
	a.previews[p.Token] = p
	return p, nil
}
func (a *AutoEngine) Start(id, token string) error { return a.start(id, token, false) }
func (a *AutoEngine) start(id, token string, scheduled bool) error {
	return a.startWithScope(id, token, scheduled, nil)
}
func (a *AutoEngine) startScoped(id, token string, allowed func(AutoRule) bool) error {
	return a.startWithScope(id, token, false, allowed)
}
func (a *AutoEngine) startWithScope(id, token string, scheduled bool, allowed func(AutoRule) bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.stateError {
		return errors.New("自动化引擎不可用")
	}
	r, ok := a.findLocked(id)
	if !ok {
		return drivers.ErrNotFound
	}
	if allowed != nil && !allowed(r) {
		return errors.New("permission denied")
	}
	if len(a.running) >= 2 {
		return errors.New("自动化并发已满")
	}
	if _, busy := a.running[id]; busy {
		return errors.New("规则正在运行")
	}
	var plan AutoPlan
	if scheduled {
		if !r.Enabled || r.NextRun.IsZero() || time.Now().Before(r.NextRun) {
			return errors.New("规则未到执行时间")
		}
	} else {
		plan, ok = a.previews[token]
		if !ok || plan.RuleID != id || plan.Revision != r.Revision || time.Now().After(plan.Expires) {
			return errors.New("请先生成有效预演")
		}
	}
	jid, e := randomHexStrict(12)
	if e != nil {
		return e
	}
	if r.Kind == "backup" && len(a.state.Snapshots) >= 100 {
		return errors.New("备份快照已达 100 个上限，请先导出或管理快照")
	}
	j := AutoJob{ID: jid, RuleID: r.ID, RuleName: r.Name, Revision: r.Revision, Kind: r.Kind, Status: "running", Started: time.Now().UTC(), Actions: []AutoAction{}, Duplicates: []AutoDuplicate{}}
	old := append([]AutoJob(nil), a.state.Jobs...)
	oldRules := append([]AutoRule(nil), a.state.Rules...)
	a.state.Jobs = append([]AutoJob{j}, a.state.Jobs...)
	if len(a.state.Jobs) > autoJobLimit {
		a.state.Jobs = a.state.Jobs[:autoJobLimit]
	}
	if scheduled {
		for i := range a.state.Rules {
			if a.state.Rules[i].ID == id {
				a.state.Rules[i].NextRun = nextAuto(r, time.Now().UTC())
			}
		}
	}
	if e = a.saveLocked(); e != nil {
		a.state.Jobs = old
		a.state.Rules = oldRules
		return e
	}
	delete(a.previews, token)
	ctx, c := context.WithTimeout(a.ctx, 30*time.Minute)
	a.running[id] = c
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		defer c()
		if scheduled {
			var e error
			plan, e = a.buildPlan(ctx, r)
			if e != nil {
				j.Status = "failed"
				j.Error = "扫描或计划生成失败"
				a.finish(j, nil)
				return
			}
		}
		snap := a.execute(ctx, r, plan, &j)
		a.finish(j, snap)
	}()
	return nil
}
func (a *AutoEngine) finish(j AutoJob, snap *BackupSnapshot) {
	a.mu.Lock()
	delete(a.running, j.RuleID)
	j.Ended = time.Now().UTC()
	for i := range a.state.Jobs {
		if a.state.Jobs[i].ID == j.ID {
			a.state.Jobs[i] = j
			break
		}
	}
	if snap != nil {
		a.state.Snapshots = append([]BackupSnapshot{*snap}, a.state.Snapshots...)
	}
	if e := a.saveLocked(); e != nil {
		a.stateError = true
	}
	hook := a.onComplete
	a.mu.Unlock()
	if hook != nil {
		hook(j)
	}
}
func (a *AutoEngine) execute(ctx context.Context, r AutoRule, p AutoPlan, j *AutoJob) *BackupSnapshot {
	if !a.disjoint(r.SourceDrive, r.SourceDir, r.TargetDrive, r.TargetDir) {
		j.Status = "failed"
		j.Error = "源目标范围变化"
		return nil
	}
	if r.Kind == "duplicates" {
		j.Duplicates = p.Duplicates
		j.Status = "completed"
		return nil
	}
	var refs []BackupRef
	for _, x := range p.Actions {
		if ctx.Err() != nil {
			j.Status = "canceled"
			return nil
		}
		if x.Kind == "conflict" {
			j.Conflicts++
			x.Result = "保留原文件，跳过冲突"
		}
		if x.Kind != "conflict" {
			e := a.verifiedCopy(ctx, x)
			if e != nil {
				j.Failed++
				x.Result = "文件验证或写入失败；源文件保留"
			} else {
				if x.Kind == "same" {
					j.Skipped++
				} else {
					j.Copied++
				}
				x.Result = "已验证"
				if r.Kind == "backup" {
					refs = append(refs, BackupRef{OriginalDrive: x.Source.Drive, OriginalPath: x.Source.Path, TargetDrive: x.TargetDrive, ObjectPath: x.TargetPath, SHA256: x.Source.SHA256, Size: x.Source.Size})
				}
			}
		}
		j.Actions = append(j.Actions, x)
	}
	if ctx.Err() != nil {
		j.Status = "canceled"
		return nil
	}
	if j.Failed > 0 {
		j.Status = "failed"
		j.Error = "部分文件未成功验证"
		return nil
	}
	j.Status = "completed"
	if j.Conflicts > 0 {
		j.Status = "conflicts"
	}
	if r.Kind == "backup" {
		snap := BackupSnapshot{ID: j.ID, RuleID: r.ID, Created: time.Now().UTC(), Files: refs, Healthy: "verified", CheckedAt: time.Now().UTC()}
		j.SnapshotID = snap.ID
		return &snap
	}
	return nil
}
func (a *AutoEngine) verifiedCopy(ctx context.Context, x AutoAction) error {
	src, e := a.getDriver(x.Source.Drive)
	if e != nil {
		return e
	}
	dst, e := a.getDriver(x.TargetDrive)
	if e != nil {
		return e
	}
	h, e := hashFull(ctx, src, x.Source.Path)
	if e != nil || h.Size != x.Source.Size || h.SHA256 != x.Source.SHA256 {
		return errors.New("源文件已变化")
	}
	st, e := dst.Stat(ctx, x.TargetPath)
	if e == nil {
		if st.IsDir || st.Size != x.Source.Size {
			return errors.New("同名目标冲突")
		}
		h, e = hashFull(ctx, dst, x.TargetPath)
		if e != nil || h.SHA256 != x.Source.SHA256 || h.Size != x.Source.Size {
			return errors.New("目标内容冲突")
		}
		return nil
	}
	if !errors.Is(e, drivers.ErrNotFound) || x.Kind == "same" {
		return errors.New("目标状态变化")
	}
	writer, ok := dst.(drivers.NewFileWriter)
	if !ok {
		return errors.New("目标不支持安全写入")
	}
	if e = ensureAutoDir(ctx, dst, path.Dir(x.TargetPath)); e != nil {
		return e
	}
	rc, _, _, e := src.Open(ctx, x.Source.Path, 0, 0)
	if e != nil {
		return e
	}
	defer rc.Close()
	sum := sha256.New()
	reader := io.TeeReader(io.LimitReader(&contextReader{ctx: ctx, r: rc}, x.Source.Size+1), sum)
	if e = writer.UploadNew(ctx, x.TargetPath, reader, x.Source.Size); e != nil {
		return e
	}
	if hex.EncodeToString(sum.Sum(nil)) != x.Source.SHA256 {
		return errors.New("传输中源文件发生变化")
	}
	h, e = hashFull(ctx, dst, x.TargetPath)
	if e != nil || h.Size != x.Source.Size || h.SHA256 != x.Source.SHA256 {
		return errors.New("目标校验失败")
	}
	return nil
}
