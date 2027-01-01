package codexhistory

import (
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
)

// logHomeUnavailable records why a list marked a home unavailable. The cache's
// data mutex may be held by the very I/O being reported, so rows and refresh
// state are read without taking it.
func LogUnavailable(logf Logger, index *codexhome.HomeIndex, home string, failure codexhome.HomeFailure) {
	if logf == nil || failure.Reason() == "" {
		return
	}
	c := CacheFor(home)
	now := time.Now()
	allowed, suppressed := c.unavailableLog.Allow(now, time.Minute)
	if !allowed {
		return
	}

	failure, _, _ = index.UnavailableObservation(home, failure)
	// The cache's data mutex may be held by the very I/O we are reporting.
	var rows int
	if snapshot := c.published.Load(); snapshot != nil {
		rows = len(snapshot.Rollouts)
	}
	if !failure.HasRefresh() {
		if refresh := c.refresh.Load(); refresh != nil {
			previousRows := -1
			if refresh.Previous != nil {
				previousRows = len(refresh.Previous.Rollouts)
			}
			failure = failure.WithRefresh(refresh.Started, previousRows, refresh.IndexRun)
		}
	}
	refreshStarted := failure.RefreshStarted()
	if failure.HasRefresh() {
		rows = failure.RefreshRows()
		if rows < 0 {
			rows = 0
		}
	}
	if !failure.HasScan() && failure.RefreshRun() != nil {
		failure = failure.WithScanRun(failure.RefreshRun())
	}
	scanStarted, probeStarted := failure.ScanStarted(), failure.ProbeStarted()
	logf.Logf("%s", codexhome.UnavailableLogLine(codexhome.NewUnavailableLogInfo(
		home, failure.Reason(), failure.Holder(), failure.Held(), rows, suppressed, now,
		scanStarted, probeStarted, refreshStarted,
	)))
}

func (p *Pass) MarkHomeUnavailable(home string, failure codexhome.HomeFailure) {
	if p == nil || home == "" || p.HomeUnavailable(home) {
		return
	}
	p.UnavailableHomes[home] = failure.Reason()
	LogUnavailable(p.Logf, p.Index, home, failure)
}

func (p *Pass) HomeUnavailable(home string) bool {
	if p == nil || home == "" {
		return false
	}
	_, unavailable := p.UnavailableHomes[home]
	return unavailable
}

func (p *Pass) UseRolloutRefresh(home string, refresh *Refresh) codexhome.HomeFailure {
	if p == nil || refresh == nil {
		return codexhome.NewHomeFailure(codexhome.ReasonCacheBusy)
	}
	previousRows := -1
	if refresh.Previous != nil {
		previousRows = len(refresh.Previous.Rollouts)
	}
	if failure := p.Index.RolloutSnapshotFailure(home, refresh.Started, previousRows, refresh.IndexRun); failure.Reason() != "" {
		return failure
	}
	p.MarkRefreshingRollouts(home, refresh.Titles)
	return codexhome.HomeFailure{}
}

func (p *Pass) PinRolloutSnapshot(home string, snapshot *Snapshot, titles *TitleSnapshot) {
	p.RolloutSnapshots[home] = snapshot
	p.MarkRefreshingRollouts(home, titles)
}

func (p *Pass) MarkRefreshingRollouts(home string, titles *TitleSnapshot) {
	p.RefreshingHomes[home] = true
	if _, ok := p.Titles[home]; !ok {
		p.Titles[home] = titles
	}
}

func (p *Pass) RefreshingRollouts(home string) bool {
	return p != nil && p.RefreshingHomes[home]
}

// missLook is newMissLookIn with each home's look taken once per pass, and again once it is a second old or a listing of
// every directory began after it (keepMiss keeps nothing for such a look): a long pass, the first after the node
// starts, still keeps the misses it finds.
func (p *Pass) missLook(home string) *MissLook {
	if p == nil {
		return NewMissLookIn(home, nil, false)
	}
	if p.HomeUnavailable(home) {
		return nil
	}
	look := p.Looks[home]
	relisted := false
	if look != nil && time.Since(look.at) <= time.Second {
		var ok bool
		relisted, ok = relistedSinceIn(home, look.at, p)
		if !ok {
			return nil
		}
	}
	if look == nil || time.Since(look.at) > time.Second || relisted {
		look = NewMissLookIn(home, p, look != nil)
		p.Looks[home] = look
	}
	return look
}

type Logger interface{ Logf(string, ...any) }

// Pass pins one inventory rebuild to the snapshots it started reading.
type pass struct {
	statPath         func(string) (os.FileInfo, error)
	Index            *codexhome.HomeIndex
	Logf             Logger
	UnavailableHomes map[string]string
	RefreshingHomes  map[string]bool
	RolloutSnapshots map[string]*Snapshot
	Looks            map[string]*MissLook
	Titles           map[string]*TitleSnapshot
}

type Pass = pass

func NewPass(stat func(string) (os.FileInfo, error)) *Pass {
	return &Pass{statPath: stat, UnavailableHomes: map[string]string{}, RefreshingHomes: map[string]bool{}, RolloutSnapshots: map[string]*Snapshot{}, Looks: map[string]*MissLook{}, Titles: map[string]*TitleSnapshot{}}
}

func (p *Pass) stat() func(string) (os.FileInfo, error) {
	if p == nil {
		return os.Stat
	}
	return p.statPath
}
