package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"clouddeck/drivers"
)

type TransferRecord struct {
	IsFolder      bool        `json:"isFolder,omitempty"`
	Tree          []TreeEntry `json:"tree,omitempty"`
	SourceMount   string      `json:"sourceMount,omitempty"`
	TargetMount   string      `json:"targetMount,omitempty"`
	ID            string      `json:"id"`
	Direction     string      `json:"direction"` // "upload" or "download"
	DriveID       string      `json:"driveId"`
	TargetDriveID string      `json:"targetDriveId,omitempty"`
	TargetPath    string      `json:"targetPath,omitempty"`
	MoveSource    bool        `json:"moveSource,omitempty"`
	FileName      string      `json:"fileName"`
	RemotePath    string      `json:"remotePath"`
	LocalPath     string      `json:"localPath"`
	TotalBytes    int64       `json:"totalBytes"`
	SourceModTime time.Time   `json:"sourceModTime,omitempty"`
	SourceFileID  string      `json:"sourceFileId,omitempty"`
	DoneBytes     int64       `json:"doneBytes"`
	SpeedBps      int64       `json:"speedBps"`
	ETASeconds    int64       `json:"etaSeconds"`
	Status        string      `json:"status"` // queued, running, paused, completed, failed, canceled
	Error         string      `json:"error,omitempty"`
	Phase         string      `json:"phase,omitempty"`
	CreatedAt     time.Time   `json:"createdAt"`
	CompletedAt   time.Time   `json:"completedAt,omitempty"`
}

type activeTransfer struct {
	rec          TransferRecord
	cancel       context.CancelFunc
	paused       atomic.Bool
	resumeC      chan struct{}
	mu           sync.Mutex
	generation   uint64
	running      bool
	managedStage bool
}

type transferQueueItem struct {
	task       *activeTransfer
	generation uint64
}

// dynamicSem provides a race-free, dynamically resizable concurrency limiter.
type dynamicSem struct {
	mu    sync.Mutex
	cond  *sync.Cond
	inUse int
	limit int
}

func newDynamicSem(limit int) *dynamicSem {
	if limit < 1 {
		limit = 1
	}
	d := &dynamicSem{limit: limit}
	d.cond = sync.NewCond(&d.mu)
	return d
}

func (d *dynamicSem) SetLimit(limit int) {
	if limit < 1 {
		limit = 1
	}
	d.mu.Lock()
	d.limit = limit
	d.cond.Broadcast()
	d.mu.Unlock()
}

func (d *dynamicSem) Acquire(ctx context.Context) bool {
	stop := context.AfterFunc(ctx, func() {
		d.mu.Lock()
		d.cond.Broadcast()
		d.mu.Unlock()
	})
	defer stop()
	d.mu.Lock()
	defer d.mu.Unlock()
	for d.inUse >= d.limit {
		if ctx.Err() != nil {
			return false
		}
		d.cond.Wait()
	}
	if ctx.Err() != nil {
		return false
	}
	d.inUse++
	return true
}

func (d *dynamicSem) Release() {
	d.mu.Lock()
	if d.inUse > 0 {
		d.inUse--
	}
	d.cond.Signal()
	d.mu.Unlock()
}

// tokenBucket implements a thread-safe bandwidth rate limiter (bytes/sec).
type tokenBucket struct {
	mu       sync.Mutex
	rateBps  int64
	tokens   float64
	lastTime time.Time
}

func newTokenBucket(kbps int) *tokenBucket {
	return &tokenBucket{
		rateBps:  int64(kbps) * 1024,
		tokens:   float64(kbps) * 1024,
		lastTime: time.Now(),
	}
}

func (tb *tokenBucket) SetKBps(kbps int) {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	tb.rateBps = int64(kbps) * 1024
	if tb.rateBps > 0 && tb.tokens > float64(tb.rateBps) {
		tb.tokens = float64(tb.rateBps)
	}
	tb.lastTime = time.Now()
}

func (tb *tokenBucket) Wait(ctx context.Context, n int) error {
	if n <= 0 {
		return nil
	}
	for {
		tb.mu.Lock()
		rate := tb.rateBps
		if rate <= 0 {
			tb.mu.Unlock()
			return nil
		}
		now := time.Now()
		elapsed := now.Sub(tb.lastTime).Seconds()
		tb.lastTime = now
		tb.tokens += elapsed * float64(rate)
		maxBurst := float64(rate)
		if maxBurst < 32*1024 {
			maxBurst = 32 * 1024
		}
		if tb.tokens > maxBurst {
			tb.tokens = maxBurst
		}
		if tb.tokens >= float64(n) {
			tb.tokens -= float64(n)
			tb.mu.Unlock()
			return nil
		}
		deficit := float64(n) - tb.tokens
		waitDur := time.Duration(deficit/float64(rate)*float64(time.Second)) + 5*time.Millisecond
		tb.mu.Unlock()

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(waitDur):
		}
	}
}

type TransferManager struct {
	store     *Store
	getDriver func(driveID string) (drivers.Driver, error)
	mu        sync.Mutex
	tasks     map[string]*activeTransfer
	queue     chan transferQueueItem
	limiter   *tokenBucket
	sem       *dynamicSem
	ctx       context.Context
	cancel    context.CancelFunc
	closed    bool
	wg        sync.WaitGroup
	closeOnce sync.Once
	onFailure func(TransferRecord)
}

// SetFailureHook registers a callback invoked (with a redacted error) when a transfer fails.
func (tm *TransferManager) SetFailureHook(fn func(TransferRecord)) {
	tm.mu.Lock()
	tm.onFailure = fn
	tm.mu.Unlock()
}

func NewTransferManager(store *Store, getDriver func(string) (drivers.Driver, error)) *TransferManager {
	st := store.GetSettings()
	mc := st.MaxConcurrent
	if mc < 1 {
		mc = 3
	}
	ctx, cancel := context.WithCancel(context.Background())
	tm := &TransferManager{
		store:     store,
		getDriver: getDriver,
		tasks:     map[string]*activeTransfer{},
		queue:     make(chan transferQueueItem, 256),
		limiter:   newTokenBucket(st.SpeedLimitKBps),
		sem:       newDynamicSem(mc),
		ctx:       ctx,
		cancel:    cancel,
	}
	for _, rec := range store.PendingDownloads() {
		if rec.Direction != "download" || !validDownloadID(rec.ID) {
			continue
		}
		rec.Status = "failed"
		rec.Error = "上次下载未完成，点击重试继续"
		rec.SpeedBps = 0
		rec.ETASeconds = 0
		if info, err := os.Lstat(downloadPart(rec)); err == nil && info.Mode().IsRegular() {
			rec.DoneBytes = info.Size()
		}
		tm.tasks[rec.ID] = &activeTransfer{rec: rec, resumeC: make(chan struct{}, 1)}
	}
	for _, rec := range store.PendingUploads() {
		if rec.Direction != "upload" || !strings.HasPrefix(rec.ID, "ul-") || !tm.isManagedStage(rec.LocalPath) {
			continue
		}
		rec.Status = "failed"
		rec.Phase = ""
		rec.DoneBytes = 0
		rec.SpeedBps = 0
		rec.ETASeconds = 0
		rec.Error = "Interrupted upload; click Retry to continue or restart according to drive support"
		if info, e := os.Lstat(rec.LocalPath); e != nil || !info.Mode().IsRegular() || info.Size() != rec.TotalBytes {
			rec.Error = "上传暂存文件已缺失或变化，请移除任务并重新上传"
		}
		tm.tasks[rec.ID] = &activeTransfer{rec: rec, resumeC: make(chan struct{}, 1), managedStage: true}
	}
	for _, rec := range store.PendingCross() {
		if rec.Direction != "cross" {
			continue
		}
		rec.Status = "failed"
		rec.Phase = ""
		rec.SpeedBps = 0
		rec.ETASeconds = 0
		rec.Error = "Interrupted cross-drive task; retry to verify and continue"
		tm.tasks[rec.ID] = &activeTransfer{rec: rec, resumeC: make(chan struct{}, 1)}
	}
	tm.wg.Add(1)
	go tm.dispatchLoop()
	return tm
}

func (tm *TransferManager) UpdateLimits(maxConc, speedLimitKBps int) {
	if maxConc < 1 {
		maxConc = 1
	}
	if maxConc > 5 {
		maxConc = 5
	}
	tm.sem.SetLimit(maxConc)
	tm.limiter.SetKBps(speedLimitKBps)
}

func (tm *TransferManager) dispatchLoop() {
	defer tm.wg.Done()
	for {
		select {
		case <-tm.ctx.Done():
			return
		case item := <-tm.queue:
			if item.task == nil || !tm.sem.Acquire(tm.ctx) {
				return
			}
			tm.wg.Add(1)
			go func(q transferQueueItem) {
				defer tm.wg.Done()
				defer tm.sem.Release()
				tm.execute(q.task, q.generation)
			}(item)
		}
	}
}

// Close stops accepting work, cancels queued/running tasks and waits for workers.
func (tm *TransferManager) Close() {
	tm.closeOnce.Do(func() {
		tm.mu.Lock()
		tm.closed = true
		for _, task := range tm.tasks {
			task.paused.Store(false)
			task.mu.Lock()
			if task.cancel != nil {
				task.cancel()
			}
			if task.rec.Status != "completed" {
				task.rec.Status = "canceled"
				task.generation++
			}
			task.mu.Unlock()
		}
		tm.mu.Unlock()
		tm.cancel()
		tm.wg.Wait()
	})
}

func (tm *TransferManager) enqueue(t *activeTransfer) (TransferRecord, error) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if tm.closed {
		return TransferRecord{}, errors.New("transfer manager is closed")
	}
	t.mu.Lock()
	t.generation++
	item := transferQueueItem{task: t, generation: t.generation}
	record := t.rec
	t.mu.Unlock()
	if len(tm.queue) >= cap(tm.queue) {
		return TransferRecord{}, errors.New("transfer queue is full")
	}
	if record.Direction == "download" {
		for _, other := range tm.tasks {
			other.mu.Lock()
			r := other.rec
			other.mu.Unlock()
			if r.Direction == "download" && r.Status != "completed" && sameLocalTarget(r.LocalPath, record.LocalPath) {
				return TransferRecord{}, errors.New("此下载目标已有任务，请先处理原任务")
			}
		}
		if err := tm.store.SavePendingDownload(record); err != nil {
			return TransferRecord{}, err
		}
	} else if t.managedStage {
		if err := tm.store.SavePendingUpload(record); err != nil {
			return TransferRecord{}, err
		}
	}
	select {
	case tm.queue <- item:
		tm.tasks[record.ID] = t
		record.Tree = nil
		record.SourceMount = ""
		record.TargetMount = ""
		return record, nil
	default:
		return TransferRecord{}, errors.New("transfer queue is full")
	}
}

func sameLocalTarget(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}
func (tm *TransferManager) EnqueueDownload(driveID, remotePath, localDir string) (TransferRecord, error) {
	return tm.EnqueueDownloadContext(context.Background(), driveID, remotePath, localDir)
}
func (tm *TransferManager) EnqueueDownloadContext(ctx context.Context, driveID, remotePath, localDir string) (TransferRecord, error) {
	if driveID == "" {
		ds := tm.store.ListDrives(true)
		if len(ds) == 0 {
			return TransferRecord{}, errors.New("no drives configured")
		}
		driveID = ds[0].ID
	}
	drv, err := tm.getDriver(driveID)
	if err != nil {
		return TransferRecord{}, err
	}
	stat, err := transferStat(ctx, drv, remotePath)
	if err != nil {
		return TransferRecord{}, err
	}
	if stat.Size < 0 && !stat.IsDir {
		return TransferRecord{}, errors.New("File size unknown")
	}
	if stat.Path == "/" || reservedAuto(stat.Path) {
		return TransferRecord{}, errors.New("Root or reserved path is not transferable")
	}
	var tree []TreeEntry
	if stat.IsDir {
		var size int64
		tree, size, err = collectTree(ctx, drv, stat.Path)
		if err != nil {
			return TransferRecord{}, err
		}
		stat.Size = size
	}
	if localDir == "" {
		localDir = tm.store.GetSettings().DefaultDownloadDir
	}
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		return TransferRecord{}, fmt.Errorf("create download directory: %w", err)
	}
	fileName := filepath.Base(stat.Name)
	if fileName == "." || fileName == string(filepath.Separator) || fileName == "" {
		fileName = filepath.Base(remotePath)
	}
	if fileName == "." || fileName == ".." || fileName == "" || filepath.Base(fileName) != fileName {
		return TransferRecord{}, errors.New("invalid download filename")
	}
	localDir, err = filepath.Abs(localDir)
	if err != nil {
		return TransferRecord{}, err
	}
	localPath := filepath.Join(localDir, fileName)
	if cfg, ok := tm.store.GetDrive(driveID); ok && cfg.Type == "local" && localOverlap(localActual(cfg.RootPath, stat.Path), localActual(localPath, "/")) {
		return TransferRecord{}, errors.New("Source and destination overlap")
	}
	if _, err = os.Lstat(localPath); err == nil {
		return TransferRecord{}, errors.New("download target already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return TransferRecord{}, err
	}
	id, err := randomHexStrict(6)
	if err != nil {
		return TransferRecord{}, err
	}
	t := &activeTransfer{
		rec: TransferRecord{
			ID:       "dl-" + id,
			IsFolder: stat.IsDir, Tree: tree, SourceMount: tm.fingerprint(driveID),
			Direction:     "download",
			DriveID:       driveID,
			FileName:      stat.Name,
			RemotePath:    stat.Path,
			LocalPath:     localPath,
			TotalBytes:    stat.Size,
			SourceModTime: stat.ModTime,
			SourceFileID:  stat.ID,
			Status:        "queued",
			CreatedAt:     time.Now().UTC(),
		},
		resumeC: make(chan struct{}, 1),
	}
	return tm.enqueue(t)
}

func (tm *TransferManager) EnqueueUpload(driveID, remotePath, tempLocalPath string, totalBytes int64) (TransferRecord, error) {
	return tm.enqueueUpload(driveID, remotePath, tempLocalPath, totalBytes, false)
}
func (tm *TransferManager) EnqueueStagedUpload(driveID, remotePath, tempLocalPath string, totalBytes int64) (TransferRecord, error) {
	if !tm.isManagedStage(tempLocalPath) {
		return TransferRecord{}, errors.New("无效的上传暂存文件")
	}
	drv, err := tm.getDriver(driveID)
	if err != nil {
		return TransferRecord{}, err
	}
	if _, ok := drv.(drivers.NewFileWriter); !ok {
		return TransferRecord{}, errors.New("目标网盘不支持安全上传")
	}
	return tm.enqueueUpload(driveID, remotePath, tempLocalPath, totalBytes, true)
}
func (tm *TransferManager) enqueueUpload(driveID, remotePath, tempLocalPath string, totalBytes int64, managed bool) (TransferRecord, error) {
	if driveID == "" {
		drives := tm.store.ListDrives(true)
		if len(drives) == 0 {
			return TransferRecord{}, errors.New("未配置网盘")
		}
		driveID = drives[0].ID
	}
	remotePath, err := drivers.CleanRemotePath(remotePath)
	if err != nil || remotePath == "/" {
		return TransferRecord{}, errors.New("上传目标路径无效")
	}
	id, err := randomHexStrict(6)
	if err != nil {
		return TransferRecord{}, err
	}
	t := &activeTransfer{
		rec: TransferRecord{
			ID:          "ul-" + id,
			SourceMount: tm.fingerprint(driveID),
			Direction:   "upload",
			DriveID:     driveID,
			FileName:    path.Base(remotePath),
			RemotePath:  remotePath,
			LocalPath:   tempLocalPath,
			TotalBytes:  totalBytes,
			Status:      "queued",
			CreatedAt:   time.Now().UTC(),
		},
		resumeC: make(chan struct{}, 1), managedStage: managed,
	}
	return tm.enqueue(t)
}

func (tm *TransferManager) execute(t *activeTransfer, generation uint64) {
	ctx, cancel := context.WithCancel(tm.ctx)
	t.mu.Lock()
	if t.generation != generation || (t.rec.Status != "queued" && t.rec.Status != "paused") || t.running {
		t.mu.Unlock()
		cancel()
		return
	}
	t.running = true
	t.cancel = cancel
	if t.rec.Status != "paused" {
		t.rec.Status = "running"
	}
	t.rec.Error = ""
	t.rec.Phase = "transferring"
	dir := t.rec.Direction
	driveID := t.rec.DriveID
	remotePath := t.rec.RemotePath
	localPath := t.rec.LocalPath
	record := t.rec
	t.mu.Unlock()
	defer cancel()
	defer func() {
		t.mu.Lock()
		t.running = false
		t.cancel = nil
		t.mu.Unlock()
	}()

	drv, err := tm.getDriver(driveID)
	if err == nil {
		err = tm.checkMounts(record)
	}
	if err == nil {
		if dir == "download" {
			if record.IsFolder {
				err = tm.runDownloadTree(ctx, t, drv, record)
			} else {
				err = tm.runDownload(ctx, t, drv, remotePath, localPath)
			}
		} else if dir == "cross" {
			if record.IsFolder {
				err = tm.runCrossTree(ctx, t, drv, record)
			} else {
				err = tm.runCross(ctx, t, drv, record)
			}
		} else {
			err = tm.runUpload(ctx, t, drv, remotePath, localPath)
		}
	}

	t.mu.Lock()
	t.rec.Phase = ""
	if err != nil && (errors.Is(err, context.Canceled) || t.rec.Status == "canceled") {
		t.rec.Status = "canceled"
		t.rec.SpeedBps = 0
		t.rec.ETASeconds = 0
	} else if err != nil {
		t.rec.Status = "failed"
		t.rec.Error = RedactSecrets(err.Error())
		t.rec.SpeedBps = 0
		t.rec.ETASeconds = 0
	} else {
		t.rec.Status = "completed"
		t.rec.DoneBytes = t.rec.TotalBytes
		t.rec.SpeedBps = 0
		t.rec.ETASeconds = 0
		t.rec.CompletedAt = time.Now().UTC()
		record := t.rec
		record.Tree = nil
		record.SourceMount = ""
		record.TargetMount = ""
		managed := t.managedStage
		stage := record.LocalPath
		if managed {
			record.LocalPath = ""
		}
		t.mu.Unlock()
		tm.mu.Lock()
		if err := tm.store.AddTransferHistory(record); err != nil {
			t.mu.Lock()
			t.rec.Error = "文件已传输完成，但历史记录保存失败：" + RedactSecrets(err.Error())
			t.mu.Unlock()
		} else {
			if managed {
				if e := tm.removeManagedStage(stage); e != nil {
					startupLog("completed upload staging cleanup failed")
				}
			}
			delete(tm.tasks, record.ID)
		}
		tm.mu.Unlock()
		return
	}
	failed := t.rec.Status == "failed"
	failedRec := t.rec
	t.mu.Unlock()
	if failed {
		tm.mu.Lock()
		hook := tm.onFailure
		tm.mu.Unlock()
		if hook != nil {
			hook(failedRec)
		}
	}
}

type progressReader struct {
	ctx     context.Context
	r       io.Reader
	task    *activeTransfer
	limiter *tokenBucket
	started time.Time
	done    int64
	offset  int64
}

func (pr *progressReader) waitForRate(n int64) error {
	for {
		for pr.task.paused.Load() {
			select {
			case <-pr.ctx.Done():
				return pr.ctx.Err()
			case <-pr.task.resumeC:
			case <-time.After(100 * time.Millisecond):
			}
		}
		if err := pr.ctx.Err(); err != nil {
			return err
		}
		// Bound each wait so a pause request is observed promptly even under low bandwidth limits.
		waitCtx, cancel := context.WithTimeout(pr.ctx, 100*time.Millisecond)
		err := pr.limiter.Wait(waitCtx, int(n))
		cancel()
		if err == nil {
			return nil
		}
		if errors.Is(err, context.DeadlineExceeded) && pr.ctx.Err() == nil {
			continue
		}
		return err
	}
}

func (pr *progressReader) Read(p []byte) (int, error) {
	for pr.task.paused.Load() {
		select {
		case <-pr.ctx.Done():
			return 0, pr.ctx.Err()
		case <-pr.task.resumeC:
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err := pr.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) > 32*1024 {
		p = p[:32*1024]
	}
	n, err := pr.r.Read(p)
	if n > 0 {
		if werr := pr.waitForRate(int64(n)); werr != nil {
			return n, werr
		}
		pr.done += int64(n)
		elapsed := time.Since(pr.started).Seconds()
		if elapsed < 0.05 {
			elapsed = 0.05
		}
		speed := int64(float64(pr.done) / elapsed)
		pr.task.mu.Lock()
		pr.task.rec.DoneBytes = pr.done + pr.offset
		pr.task.rec.SpeedBps = speed
		if speed > 0 && pr.task.rec.TotalBytes > pr.done+pr.offset {
			pr.task.rec.ETASeconds = (pr.task.rec.TotalBytes - pr.done - pr.offset) / speed
		} else {
			pr.task.rec.ETASeconds = 0
		}
		pr.task.mu.Unlock()
	}
	return n, err
}

func (tm *TransferManager) runUpload(ctx context.Context, t *activeTransfer, drv drivers.Driver, remotePath, localPath string) error {
	f, err := os.Open(localPath)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if t.managedStage && (!info.Mode().IsRegular() || info.Size() != t.rec.TotalBytes) {
		return errors.New("上传暂存文件已变化，请移除任务并重新上传")
	}
	t.mu.Lock()
	t.rec.TotalBytes = info.Size()
	t.mu.Unlock()
	pr := &progressReader{ctx: ctx, r: f, task: t, limiter: tm.limiter, started: time.Now()}
	if t.managedStage {
		if resumable, ok := drv.(interface {
			UploadResumable(context.Context, string, string, io.ReadSeeker, int64, func(io.Reader, int64) io.Reader) error
		}); ok {
			return resumable.UploadResumable(ctx, remotePath, t.rec.ID, f, info.Size(), func(r io.Reader, offset int64) io.Reader {
				t.mu.Lock()
				t.rec.DoneBytes = offset
				t.mu.Unlock()
				return &progressReader{ctx: ctx, r: r, task: t, limiter: tm.limiter, started: time.Now(), offset: offset}
			})
		}
		writer, ok := drv.(drivers.NewFileWriter)
		if !ok {
			return errors.New("目标不支持无覆盖上传")
		}
		return writer.UploadNew(ctx, remotePath, pr, info.Size())
	}
	return drv.Upload(ctx, remotePath, pr, info.Size())
}

func (tm *TransferManager) Pause(id string) error {
	tm.mu.Lock()
	t, ok := tm.tasks[id]
	tm.mu.Unlock()
	if !ok {
		return os.ErrNotExist
	}
	t.mu.Lock()
	if t.rec.Phase == "verifying" {
		t.mu.Unlock()
		return errors.New("完整性校验中，请等待或取消")
	}
	if t.rec.Status != "running" && t.rec.Status != "queued" {
		status := t.rec.Status
		t.mu.Unlock()
		return fmt.Errorf("task cannot be paused in status: %s", status)
	}
	t.paused.Store(true)
	t.rec.Status = "paused"
	t.rec.SpeedBps = 0
	t.mu.Unlock()
	return nil
}

func (tm *TransferManager) Resume(id string) error {
	tm.mu.Lock()
	t, ok := tm.tasks[id]
	tm.mu.Unlock()
	if !ok {
		return os.ErrNotExist
	}
	t.mu.Lock()
	if t.rec.Status != "paused" {
		status := t.rec.Status
		t.mu.Unlock()
		return fmt.Errorf("task cannot be resumed in status: %s", status)
	}
	t.paused.Store(false)
	if t.running {
		t.rec.Status = "running"
	} else {
		t.rec.Status = "queued"
	}
	t.mu.Unlock()
	select {
	case t.resumeC <- struct{}{}:
	default:
	}
	return nil
}

func (tm *TransferManager) Cancel(id string) error {
	tm.mu.Lock()
	t, ok := tm.tasks[id]
	tm.mu.Unlock()
	if !ok {
		return os.ErrNotExist
	}
	t.mu.Lock()
	if t.rec.Status != "queued" && t.rec.Status != "paused" && t.rec.Status != "running" {
		t.mu.Unlock()
		return errors.New("当前任务已停止")
	}
	t.rec.Status = "canceled"
	t.rec.SpeedBps = 0
	t.rec.ETASeconds = 0
	t.generation++
	cancel := t.cancel
	t.mu.Unlock()
	t.paused.Store(false)
	if cancel != nil {
		cancel()
	}
	return nil
}

func (tm *TransferManager) Retry(id string) error {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if tm.closed {
		return errors.New("transfer manager is closed")
	}
	t, ok := tm.tasks[id]
	if !ok {
		return os.ErrNotExist
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	prev := t.rec
	prevStatus := t.rec.Status
	if t.running {
		return errors.New("task is still stopping; retry after cancellation completes")
	}
	if prevStatus != "failed" && prevStatus != "canceled" {
		return fmt.Errorf("task cannot be retried in status: %s", prevStatus)
	}
	t.rec.Status = "queued"
	t.rec.Phase = ""
	t.rec.DoneBytes = 0
	t.rec.SpeedBps = 0
	t.rec.ETASeconds = 0
	t.rec.Error = ""
	t.paused.Store(false)
	t.generation++
	item := transferQueueItem{task: t, generation: t.generation}
	select {
	case tm.queue <- item:
		return nil
	default:
		t.rec = prev
		t.generation++ // invalidate the item if a future queue implementation ever observes it
		return errors.New("transfer queue is full")
	}
}

func (tm *TransferManager) List() ([]TransferRecord, []TransferRecord) {
	tm.mu.Lock()
	active := make([]TransferRecord, 0, len(tm.tasks))
	for _, t := range tm.tasks {
		t.mu.Lock()
		if t.rec.Status != "completed" {
			r := t.rec
			r.Tree = nil
			r.SourceMount = ""
			r.TargetMount = ""
			active = append(active, r)
		}
		t.mu.Unlock()
	}
	history := tm.store.ListTransferHistory()
	for _, t := range tm.tasks {
		t.mu.Lock()
		r := t.rec
		r.Tree = nil
		r.SourceMount = ""
		r.TargetMount = ""
		t.mu.Unlock()
		if r.Status == "completed" {
			seen := false
			for _, h := range history {
				if h.ID == r.ID {
					seen = true
					break
				}
			}
			if !seen {
				history = append(history, r)
			}
		}
	}
	tm.mu.Unlock()
	sort.SliceStable(history, func(i, j int) bool { return history[i].CompletedAt.After(history[j].CompletedAt) })
	sort.Slice(active, func(i, j int) bool { return active[i].CreatedAt.After(active[j].CreatedAt) })
	return active, history
}

// Managed staging is explicitly opt-in. Never remove a user's original upload source.
func (tm *TransferManager) isManagedStage(p string) bool {
	base := filepath.Join(tm.store.DataDir(), "staging")
	abs, e := filepath.Abs(p)
	if e != nil {
		return false
	}
	dir, e := filepath.Abs(base)
	if e != nil {
		return false
	}
	if !sameLocalTarget(filepath.Dir(abs), dir) {
		return false
	}
	n := filepath.Base(abs)
	return strings.HasPrefix(n, "ul-") || strings.HasPrefix(n, "url-")
}
func (tm *TransferManager) removeManagedStage(p string) error {
	if !tm.isManagedStage(p) {
		return errors.New("不移除非托管暂存路径")
	}
	info, e := os.Lstat(p)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	if !info.Mode().IsRegular() {
		return errors.New("不移除非普通暂存文件")
	}
	return os.Remove(p)
}
func (tm *TransferManager) Forget(id string) error {
	tm.mu.Lock()
	t, ok := tm.tasks[id]
	if !ok {
		tm.mu.Unlock()
		return os.ErrNotExist
	}
	t.mu.Lock()
	if t.rec.Direction == "download" {
		t.mu.Unlock()
		tm.mu.Unlock()
		return tm.ForgetDownload(id)
	}
	defer tm.mu.Unlock()
	defer t.mu.Unlock()
	if t.running || (t.rec.Status != "failed" && t.rec.Status != "canceled") {
		return errors.New("只能移除已停止的异常任务")
	}
	if t.rec.Direction == "cross" {
		if e := tm.store.RemovePendingCross(id); e != nil {
			return e
		}
	}
	if t.managedStage {
		if tm.checkMounts(t.rec) == nil {
			if drv, e := tm.getDriver(t.rec.DriveID); e == nil {
				if f, ok := drv.(interface{ ForgetUploadCheckpoint(string, string) error }); ok {
					if e = f.ForgetUploadCheckpoint(t.rec.RemotePath, t.rec.ID); e != nil {
						return e
					}
				}
			}
		}
		if e := tm.removeManagedStage(t.rec.LocalPath); e != nil {
			return e
		}
		if e := tm.store.RemovePendingUpload(id); e != nil {
			return e
		}
	}
	delete(tm.tasks, id)
	return nil
}
func (tm *TransferManager) ClearHistory() error {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if err := tm.store.ClearTransferHistory(); err != nil {
		return err
	}
	for id, t := range tm.tasks {
		t.mu.Lock()
		done := t.rec.Status == "completed" && !t.running
		t.mu.Unlock()
		if done {
			delete(tm.tasks, id)
		}
	}
	return nil
}
