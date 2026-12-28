package main

import (
	"errors"
	"log"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona/sdk/go/ext"
)

type servedBuild struct {
	version uint64
	day     string
	done    chan struct{}
	err     error
	waiters int
}

type servedPublisher struct {
	want, floor         uint64
	notifiedVersion     uint64
	notifiedDay, reason string
	published           *servedInputs
	retryAt             time.Time
	retryDelay          time.Duration
	firstFailure        time.Time
	wake                chan struct{}
	running             bool
	done                chan struct{}
	build               *servedBuild
	builds              map[*servedBuild]struct{}
}

var errServedStale = errors.New("served build superseded by invalidation")

func compareServed(version uint64, day string, oldVersion uint64, oldDay string) int {
	if version != oldVersion {
		if version > oldVersion {
			return 1
		}
		return -1
	}
	if day > oldDay {
		return 1
	}
	if day < oldDay {
		return -1
	}
	return 0
}

func (p *servedPublisher) wakeLocked() {
	if p.wake == nil {
		p.wake = make(chan struct{}, 1)
	}
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (a *app) noteServedChange(invalidate bool, reason string) uint64 {
	a.pubMu.Lock()
	p := &a.servedPub
	p.want++
	version := p.want
	p.reason = reason
	if invalidate {
		p.floor = version
		p.published = nil
		p.retryAt = time.Time{}
		p.retryDelay = 0
		p.firstFailure = time.Time{}
	}
	p.wakeLocked()
	a.pubMu.Unlock()
	return version
}

func (a *app) noteServedNotification(version uint64, day string) {
	a.pubMu.Lock()
	p := &a.servedPub
	if compareServed(version, day, p.notifiedVersion, p.notifiedDay) > 0 {
		p.notifiedVersion, p.notifiedDay = version, day
	}
	a.pubMu.Unlock()
}

func (a *app) servedFloor() uint64 {
	a.pubMu.Lock()
	floor := a.servedPub.floor
	a.pubMu.Unlock()
	return floor
}

func (a *app) publishedServed(requestedDay string) *servedInputs {
	a.pubMu.Lock()
	p := &a.servedPub
	s := p.published
	if s != nil && s.version < p.floor {
		s = nil
	}
	if s != nil && requestedDay != "" && s.day != requestedDay {
		s = nil
	}
	staleDay := s != nil && requestedDay == "" && s.day != a.serviceAsOfDay()
	a.pubMu.Unlock()
	if staleDay {
		// The old day remains readable. Its stale date only makes a rebuild due.
		a.resumeServedWorker()
	}
	return s
}

func (a *app) resumeServedWorker() {
	if a == nil {
		return
	}
	a.pubMu.Lock()
	p := &a.servedPub
	p.wakeLocked()
	launch := !p.running && !a.pubClosed && !a.isDraining()
	var done chan struct{}
	if launch {
		p.running = true
		done = make(chan struct{})
		p.done = done
		a.drain.activeWarm.Add(1)
	}
	a.pubMu.Unlock()
	if launch {
		go a.runServedPublisher(done)
	}
}

func (a *app) runServedPublisher(done chan struct{}) {
	defer func() {
		a.pubMu.Lock()
		p := &a.servedPub
		if p.done == done {
			p.running = false
			p.done = nil
		}
		close(done)
		a.pubMu.Unlock()
		a.drain.activeWarm.Add(-1)
	}()
	for {
		a.pubMu.Lock()
		p := &a.servedPub
		if a.pubClosed || a.isDraining() {
			a.pubMu.Unlock()
			return
		}
		today := a.serviceAsOfDay()
		s := p.published
		if s != nil && s.version >= p.want && s.day == today {
			a.pubMu.Unlock()
			return
		}
		if p.retryAt.After(time.Now()) {
			a.pubMu.Unlock()
			return
		}
		a.pubMu.Unlock()
		b := a.ensureServedBuild(today)
		<-b.done
		if b.err != nil && !errors.Is(b.err, errServedStale) {
			return
		}
	}
}

func (a *app) ensureServedBuild(day string) *servedBuild {
	a.pubMu.Lock()
	p := &a.servedPub
	created := false
	if p.build == nil || p.build.day != day || p.build.version < p.floor {
		b := &servedBuild{version: p.want, day: day, done: make(chan struct{})}
		p.build = b
		if p.builds == nil {
			p.builds = make(map[*servedBuild]struct{})
		}
		p.builds[b] = struct{}{}
		created = true
	}
	b := p.build
	b.waiters++
	a.pubMu.Unlock()
	if created {
		go a.runServedBuild(b)
	}
	return b
}

func (a *app) runServedBuild(b *servedBuild) {
	if hook := a.onWarmMemoryPoolDone; hook != nil {
		defer hook()
	}
	memGen := a.memCacheGeneration()
	epoch := memsrc.PagePoolGeneration()
	if hook := a.onServedCheckpoint; hook != nil {
		hook("snapshot")
	}
	snap := a.c.Live.Snapshot()
	var err error
	var s *servedInputs
	if snap == nil || snap.State == nil {
		err = &ext.Error{Code: "not_ready", Message: "enkeep memory has not loaded its entries yet"}
	} else {
		s = a.buildServedInputs(memGen, epoch, snap, b.day)
		if s == nil {
			err = &ext.Error{Code: "not_ready", Message: "enkeep memory has not loaded its entries yet"}
		}
	}
	if err == nil && a.onWarmBuildError != nil {
		err = a.onWarmBuildError()
	}
	var counts memsrc.Counts
	var auditKey string
	if err == nil {
		counts, auditKey, err = a.warmServedViews(s)
		if err != nil {
			log.Printf("enkeep-memory: background memory build failed; keeping the published set: %v", err)
		}
	}
	if err == nil && (a.isClosed() || memsrc.PagePoolGeneration() != epoch) {
		err = errServedStale
	}
	notify, reason := false, ""
	warn := false
	a.pubMu.Lock()
	p := &a.servedPub
	if err == nil {
		s.version = b.version
		s.views = s.params.Views
		oldVersion, oldDay := p.publishedVersionDay()
		if b.version >= p.floor && compareServed(s.version, s.day, oldVersion, oldDay) > 0 {
			p.published = s
			if s.version == p.want && s.day == a.serviceAsOfDay() &&
				compareServed(s.version, s.day, p.notifiedVersion, p.notifiedDay) > 0 {
				p.notifiedVersion, p.notifiedDay = s.version, s.day
				notify, reason = true, p.reason
			}
		}
		p.retryAt, p.retryDelay, p.firstFailure = time.Time{}, 0, time.Time{}
	} else if !errors.Is(err, errServedStale) && b.version >= p.floor && !a.isClosed() {
		now := time.Now()
		if p.firstFailure.IsZero() {
			p.firstFailure = now
		}
		warn = now.Sub(p.firstFailure) > 10*time.Minute
		if p.retryDelay <= 0 {
			p.retryDelay = 30 * time.Second
		}
		delay := p.retryDelay
		p.retryDelay = min(delay*2, 5*time.Minute)
		p.retryAt = now.Add(delay)
		time.AfterFunc(delay, a.resumeServedWorker)
	}
	b.err = err
	if p.build == b {
		p.build = nil
	}
	delete(p.builds, b)
	close(b.done)
	a.pubMu.Unlock()
	if notify && reason != "" {
		a.notifyMemoryChanged(reason)
	}
	if s != nil && s.params.WireApplicability && counts.WireAudit != nil &&
		!(a.selfcardAtlasEnabled() && a.c.St != nil && a.c.St.Dir != "") {
		a.recordWireApplicabilityAudit(a.wireAuditEpoch.Load(), snap.Seq, auditKey, counts.WireAudit)
	}
	if warn {
		log.Printf("enkeep-memory: background memory build has not swapped for over 10 minutes")
	}
}

func (p *servedPublisher) publishedVersionDay() (uint64, string) {
	if p.published == nil {
		return 0, ""
	}
	return p.published.version, p.published.day
}

func (a *app) waitWarmPool() {
	for {
		a.pubMu.Lock()
		done := a.servedPub.done
		builds := make([]chan struct{}, 0, len(a.servedPub.builds))
		for b := range a.servedPub.builds {
			builds = append(builds, b.done)
		}
		a.pubMu.Unlock()
		if done == nil && len(builds) == 0 {
			return
		}
		if done != nil {
			<-done
		}
		for _, ch := range builds {
			<-ch
		}
	}
}
