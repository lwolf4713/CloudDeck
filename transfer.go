package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"clouddeck/drivers"
)

type TransferRecord struct {
	ID          string    `json:"id"`
	Direction   string    `json:"direction"` // "upload" or "download"
	DriveID     string    `json:"driveId"`
	FileName    string    `json:"fileName"`
	RemotePath  string    `json:"remotePath"`
	LocalPath   string    `json:"localPath"`
	TotalBytes  int64     `json:"totalBytes"`
	DoneBytes   int64     `json:"doneBytes"`
	SpeedBps    int64     `json:"speedBps"`
	ETASeconds  int64     `json:"etaSeconds"`
	Status      string    `json:"status"` // queued, running, paused, completed, failed, canceled
	Error       string    `json:"error,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	CompletedAt time.Time `json:"completedAt,omitempty"`
}

type activeTransfer struct {
	rec        TransferRecord
	cancel     context.CancelFunc
	paused     atomic.Bool
	resumeC    chan struct{}
	mu         sync.Mutex
	generation uint64
	running    bool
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
			task.rec.Status = "canceled"
			task.generation++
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
	select {
	case tm.queue <- item:
		tm.tasks[record.ID] = t
		return record, nil
	default:
		return TransferRecord{}, errors.New("transfer queue is full")
	}
}

func (tm *TransferManager) EnqueueDownload(driveID, remotePath, localDir string) (TransferRecord, error) {
	drv, err := tm.getDriver(driveID)
	if err != nil {
		return TransferRecord{}, err
	}
	stat, err := drv.Stat(context.Background(), remotePath)
	if err != nil {
		return TransferRecord{}, err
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
	localPath := filepath.Join(localDir, fileName)
	id, err := randomHexStrict(6)
	if err != nil {
		return TransferRecord{}, err
	}
	t := &activeTransfer{
		rec: TransferRecord{
			ID:         "dl-" + id,
			Direction:  "download",
			DriveID:    driveID,
			FileName:   stat.Name,
			RemotePath: stat.Path,
			LocalPath:  localPath,
			TotalBytes: stat.Size,
			Status:     "queued",
			CreatedAt:  time.Now().UTC(),
		},
		resumeC: make(chan struct{}, 1),
	}
	return tm.enqueue(t)
}

func (tm *TransferManager) EnqueueUpload(driveID, remotePath, tempLocalPath string, totalBytes int64) (TransferRecord, error) {
	id, err := randomHexStrict(6)
	if err != nil {
		return TransferRecord{}, err
	}
	t := &activeTransfer{
		rec: TransferRecord{
			ID:         "ul-" + id,
			Direction:  "upload",
			DriveID:    driveID,
			FileName:   path.Base(remotePath),
			RemotePath: remotePath,
			LocalPath:  tempLocalPath,
			TotalBytes: totalBytes,
			Status:     "queued",
			CreatedAt:  time.Now().UTC(),
		},
		resumeC: make(chan struct{}, 1),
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
	dir := t.rec.Direction
	driveID := t.rec.DriveID
	remotePath := t.rec.RemotePath
	localPath := t.rec.LocalPath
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
		if dir == "download" {
			err = tm.runDownload(ctx, t, drv, remotePath, localPath)
		} else {
			err = tm.runUpload(ctx, t, drv, remotePath, localPath)
		}
	}

	t.mu.Lock()
	if errors.Is(err, context.Canceled) || t.rec.Status == "canceled" {
		t.rec.Status = "canceled"
		t.rec.SpeedBps = 0
		t.rec.ETASeconds = 0
	} else if err != nil {
		t.rec.Status = "failed"
		t.rec.Error = err.Error()
		t.rec.SpeedBps = 0
		t.rec.ETASeconds = 0
	} else {
		t.rec.Status = "completed"
		t.rec.DoneBytes = t.rec.TotalBytes
		t.rec.SpeedBps = 0
		t.rec.ETASeconds = 0
		t.rec.CompletedAt = time.Now().UTC()
		record := t.rec
		t.mu.Unlock()
		tm.store.AddTransferHistory(record)
		tm.mu.Lock()
		delete(tm.tasks, record.ID)
		tm.mu.Unlock()
		return
	}
	t.mu.Unlock()
}

type progressReader struct {
	ctx     context.Context
	r       io.Reader
	task    *activeTransfer
	limiter *tokenBucket
	started time.Time
	done    int64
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
		pr.task.rec.DoneBytes = pr.done
		pr.task.rec.SpeedBps = speed
		if speed > 0 && pr.task.rec.TotalBytes > pr.done {
			pr.task.rec.ETASeconds = (pr.task.rec.TotalBytes - pr.done) / speed
		} else {
			pr.task.rec.ETASeconds = 0
		}
		pr.task.mu.Unlock()
	}
	return n, err
}

func (tm *TransferManager) runDownload(ctx context.Context, t *activeTransfer, drv drivers.Driver, remotePath, localPath string) error {
	rc, total, _, err := drv.Open(ctx, remotePath, 0, 0)
	if err != nil {
		return err
	}
	defer rc.Close()
	if total > 0 {
		t.mu.Lock()
		t.rec.TotalBytes = total
		t.mu.Unlock()
	}
	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(localPath), ".clouddeck-download-*.part")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	pr := &progressReader{ctx: ctx, r: rc, task: t, limiter: tm.limiter, started: time.Now()}
	_, copyErr := io.Copy(f, pr)
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if _, err := os.Lstat(localPath); err == nil {
		return fmt.Errorf("download target already exists: %s", localPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(tmp, localPath); err != nil {
		return err
	}
	cleanup = false
	return nil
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
	t.mu.Lock()
	t.rec.TotalBytes = info.Size()
	t.mu.Unlock()
	pr := &progressReader{ctx: ctx, r: f, task: t, limiter: tm.limiter, started: time.Now()}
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
	t.rec.Status = "canceled"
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
	prevStatus := t.rec.Status
	if t.running {
		return errors.New("task is still stopping; retry after cancellation completes")
	}
	if prevStatus != "failed" && prevStatus != "canceled" {
		return fmt.Errorf("task cannot be retried in status: %s", prevStatus)
	}
	t.rec.Status = "queued"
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
		t.rec.Status = prevStatus
		t.generation++ // invalidate the item if a future queue implementation ever observes it
		return errors.New("transfer queue is full")
	}
}

func (tm *TransferManager) List() ([]TransferRecord, []TransferRecord) {
	tm.mu.Lock()
	active := make([]TransferRecord, 0, len(tm.tasks))
	for _, t := range tm.tasks {
		t.mu.Lock()
		active = append(active, t.rec)
		t.mu.Unlock()
	}
	tm.mu.Unlock()
	sort.Slice(active, func(i, j int) bool { return active[i].CreatedAt.After(active[j].CreatedAt) })
	history := tm.store.ListTransferHistory()
	return active, history
}
