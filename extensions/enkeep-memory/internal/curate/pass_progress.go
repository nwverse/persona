package curate

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

const (
	// DefaultDailyHeartbeatInterval is the periodic progress heartbeat cadence
	// emitted while a daily pass is active.
	DefaultDailyHeartbeatInterval = 60 * time.Second

	// DefaultStage1ReadTimeout bounds each Stage-1 platform/KB RPC so a slow hub
	// cannot stall a daily pass indefinitely.
	DefaultStage1ReadTimeout = 120 * time.Second

	// stage1MaxConsecutiveTimeouts aborts Stage 1 immediately when consecutive
	// per-unit reads time out rather than waiting the full per-call budget on
	// every remaining item.
	stage1MaxConsecutiveTimeouts = 3

	// dailyYieldStride controls how often long local loops in daily curation
	// check cancellation, pause_background, and host-pressure yieldStep.
	dailyYieldStride = 256
)

// ErrDailyStage1ReadTimeout reports that Stage-1 platform reads exceeded their
// per-call timeout budget (list timeout, 3 consecutive unit timeouts, or a unit
// still timing out on end-of-Stage-1 retry). The day fails cleanly for backoff
// retry and is never marked Done.
var ErrDailyStage1ReadTimeout = errors.New("daily stage-1 hub read timed out")

type passProgressKey struct{}

// passProgress tracks live stage, monotonic progress counters, and periodic
// content-free heartbeats for a single daily pass. It never logs titles,
// bodies, or names, and never advances checkpoint updated_at unless counters
// genuinely moved forward.
type passProgress struct {
	day      string
	cp       *dailyCheckpoint
	interval time.Duration
	now      func() time.Time
	logf     func(string, ...any)

	mu             sync.Mutex
	stage          string
	stageStarted   time.Time
	unitsDone      int
	unitsTotal     int
	replayed       int64
	recorded       int64
	replayMisses   int64
	items          int64
	lastProgressAt time.Time
	started        bool
	stopped        bool

	stopCh chan struct{}
	doneCh chan struct{}
}

func newPassProgress(day string, cp *dailyCheckpoint, interval time.Duration, now func() time.Time, logf func(string, ...any)) *passProgress {
	if interval <= 0 {
		interval = DefaultDailyHeartbeatInterval
	}
	if now == nil {
		now = time.Now
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	ts := now()
	return &passProgress{
		day:            day,
		cp:             cp,
		interval:       interval,
		now:            now,
		logf:           logf,
		stage:          DailyStageS1,
		stageStarted:   ts,
		lastProgressAt: ts,
		stopCh:         make(chan struct{}),
		doneCh:         make(chan struct{}),
	}
}

func (p *passProgress) Start() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.started || p.stopped {
		p.mu.Unlock()
		return
	}
	p.started = true
	interval := p.interval
	p.mu.Unlock()

	go func() {
		defer close(p.doneCh)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-p.stopCh:
				return
			case <-t.C:
				p.HeartbeatOnce()
			}
		}
	}()
}

func (p *passProgress) Stop() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return
	}
	p.stopped = true
	wasStarted := p.started
	close(p.stopCh)
	p.mu.Unlock()
	if wasStarted {
		<-p.doneCh
	}
}

func (p *passProgress) EnterStage(stage string) {
	if p == nil || stage == "" {
		return
	}
	now := p.now()
	p.mu.Lock()
	if p.stage != stage {
		p.stage = stage
		p.stageStarted = now
		p.lastProgressAt = now
	}
	p.mu.Unlock()
}

func (p *passProgress) NoteUnits(done, total int) {
	if p == nil {
		return
	}
	p.mu.Lock()
	advanced := false
	if done > p.unitsDone {
		p.unitsDone = done
		advanced = true
	}
	if total > p.unitsTotal {
		p.unitsTotal = total
		advanced = true
	}
	if advanced {
		p.lastProgressAt = p.now()
	}
	p.mu.Unlock()
}

func (p *passProgress) NoteReplayed(delta int64) {
	if p == nil || delta <= 0 {
		return
	}
	p.mu.Lock()
	p.replayed += delta
	p.lastProgressAt = p.now()
	p.mu.Unlock()
}

func (p *passProgress) NoteRecorded(delta int64) {
	if p == nil || delta <= 0 {
		return
	}
	p.mu.Lock()
	p.recorded += delta
	p.lastProgressAt = p.now()
	p.mu.Unlock()
}

func (p *passProgress) NoteReplayMiss() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.replayMisses++
	p.lastProgressAt = p.now()
	p.mu.Unlock()
}

func (p *passProgress) NoteItems(delta int64) {
	if p == nil || delta <= 0 {
		return
	}
	p.mu.Lock()
	p.items += delta
	p.lastProgressAt = p.now()
	p.mu.Unlock()
}

// HeartbeatOnce emits one content-free heartbeat line and flushes checkpoint
// meta.json ONLY when checkpoint-persisted counters actually moved forward
// since the previous meta write. When nothing advanced, updated_at stays
// untouched so a stall is never masked.
func (p *passProgress) HeartbeatOnce() {
	if p == nil {
		return
	}
	now := p.now()
	p.mu.Lock()
	stage := p.stage
	unitsDone, unitsTotal := p.unitsDone, p.unitsTotal
	replayed, recorded := p.replayed, p.recorded
	replayMisses, items := p.replayMisses, p.items
	sinceProgress := now.Sub(p.lastProgressAt)
	if sinceProgress < 0 {
		sinceProgress = 0
	}
	p.mu.Unlock()

	if p.cp != nil {
		p.cp.flushMetaIfDirty()
	}
	p.logf("daily %s heartbeat: stage=%s units=%d/%d replayed=%d recorded=%d replay_miss=%d items=%d since_progress=%.0fs",
		p.day, stage, unitsDone, unitsTotal, replayed, recorded, replayMisses, items, sinceProgress.Seconds())
}

func withPassProgress(ctx context.Context, p *passProgress) context.Context {
	if p == nil {
		return ctx
	}
	return context.WithValue(ctx, passProgressKey{}, p)
}

func passProgressOf(ctx context.Context) *passProgress {
	if ctx == nil {
		return nil
	}
	p, _ := ctx.Value(passProgressKey{}).(*passProgress)
	return p
}

// dailyLoopCheckNow immediately checks pause_background and ctx cancellation.
func (c *Curator) dailyLoopCheckNow(ctx context.Context, checkPause bool) error {
	if checkPause && c != nil && c.BackgroundPaused() {
		return ErrBackgroundPaused
	}
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

// dailyLoopStep advances a long local loop counter and every dailyYieldStride
// items records progress, checks pause_background/cancellation, and yields to
// host pressure.
func (c *Curator) dailyLoopStep(ctx context.Context, checkPause bool, count *int) error {
	*count++
	if *count%dailyYieldStride != 0 {
		return nil
	}
	if p := passProgressOf(ctx); p != nil {
		p.NoteItems(dailyYieldStride)
	}
	if checkPause && c != nil && c.BackgroundPaused() {
		return ErrBackgroundPaused
	}
	if ctx == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return yieldStep(ctx)
}

// ---- Stage-1 platform read timeout budget -------------------------------------------------------------------------

type stage1ReadBudgetKey struct{}

type stage1ReadBudget struct {
	day     string
	timeout time.Duration
}

func withStage1ReadBudget(ctx context.Context, day string, timeout time.Duration) context.Context {
	if timeout <= 0 {
		timeout = DefaultStage1ReadTimeout
	}
	return context.WithValue(ctx, stage1ReadBudgetKey{}, stage1ReadBudget{day: day, timeout: timeout})
}

func stage1ReadBudgetOf(ctx context.Context) (stage1ReadBudget, bool) {
	if ctx == nil {
		return stage1ReadBudget{}, false
	}
	b, ok := ctx.Value(stage1ReadBudgetKey{}).(stage1ReadBudget)
	return b, ok && b.timeout > 0
}

func (c *Curator) stage1ReadTimeout() time.Duration {
	if c != nil && c.Stage1ReadTimeout > 0 {
		return c.Stage1ReadTimeout
	}
	return DefaultStage1ReadTimeout
}

func (c *Curator) dailyHeartbeatInterval() time.Duration {
	if c != nil && c.DailyHeartbeatInterval > 0 {
		return c.DailyHeartbeatInterval
	}
	return DefaultDailyHeartbeatInterval
}

// runStage1HubCall runs one Stage-1 hub RPC under the context's per-call
// timeout budget when active. The timeout genuinely cancels callCtx without
// leaving background goroutines behind. Parent cancellation is never classified
// as a timeout.
func (c *Curator) runStage1HubCall(ctx context.Context, kind string, fn func(callCtx context.Context) error) (timedOut bool, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	budget, ok := stage1ReadBudgetOf(ctx)
	if !ok {
		return false, fn(ctx)
	}
	callCtx, cancel := context.WithTimeout(ctx, budget.timeout)
	defer cancel()

	start := time.Now()
	err = fn(callCtx)
	elapsed := time.Since(start)

	// Parent cancellation (shutdown, user pause, host-pressure suspension) always
	// takes precedence and is never reported as a platform read timeout.
	if perr := ctx.Err(); perr != nil {
		return false, perr
	}
	if err != nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(callCtx.Err(), context.DeadlineExceeded)) {
		c.logf("daily %s slow hub call: kind=%s elapsed=%.1fs timeout=true", budget.day, kind, elapsed.Seconds())
		return true, fmt.Errorf("%w (%w): %s after %.1fs", ErrDailyStage1ReadTimeout, context.DeadlineExceeded, kind, elapsed.Seconds())
	}
	slowThreshold := min(30*time.Second, budget.timeout/2)
	if err == nil && budget.timeout >= 2*time.Second && elapsed >= slowThreshold {
		c.logf("daily %s slow hub call: kind=%s elapsed=%.1fs timeout=false", budget.day, kind, elapsed.Seconds())
	}
	return false, err
}
