package herdr

import (
	"context"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	herdrapi "github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
)

// LivePanes are the herdr panes of the last snapshot's agents, sorted.
func LivePanes(v panes.View) []string {
	panes := make([]string, 0, v.AgentCount())
	for _, a := range v.Agents() {
		if a.PaneID != "" && host.ParsePane(a.PaneID).Kind == host.Herdr && !slices.Contains(panes, a.PaneID) {
			panes = append(panes, a.PaneID)
		}
	}
	slices.Sort(panes)
	return panes
}

// PanesChanged resubscribes when a snapshot shows agents in panes the subscription
// does not cover.
func (e *Events) PanesChanged(book *panes.PaneBook) {
	if e == nil {
		return
	}
	e.RequestResubscribe(strings.Join(LivePanes(book.View()), " "))
}

// Due says whether the host needs a snapshot on this tick.
func Due(hosts *host.Registry, book *panes.PaneBook, sig *WatcherSignals, kind string, last time.Time, kicked bool) bool {
	if sig == nil {
		// TmuxHost supplies no inventory. Its empty tick would supersede a
		// switch probe every second. Native CLI discovery still runs each tick.
		_, passive := hosts.Get(kind).(*termhost.TmuxHost)
		return !passive || last.IsZero() || kicked
	}
	return HostDue(sig, last, kicked, hostHasTraex(book, kind))
}

// hostHasTraex reports whether the host's last snapshot holds a live compatible
// CLI agent whose spinner title emits no event.
func hostHasTraex(book *panes.PaneBook, kind string) bool {
	for _, a := range book.View().Agents() {
		if a.Agent == string(proto.DriverFamilyTraex) && host.ParsePane(a.PaneID).Kind == kind {
			return true
		}
	}
	return false
}

// RunHerdrWatch keeps one Herdr subscription open, reopening it when Herdr
// closes it or the pane set changes. It is a faithful move of Node.watchHerdr.
func RunHerdrWatch(ctx context.Context, e *Events, hosts *host.Registry, book *panes.PaneBook, logger *log.Logger) {
	w, _ := hosts.Get(host.Herdr).(host.Watcher)
	if w == nil {
		return
	}
	me := e.WatcherID()
	backoff := time.Second
	var logs herdrapi.LogBackoff // a stream that stays down is reported less and less often
	for ctx.Err() == nil {
		panes := LivePanes(book.View())
		sctx, cancel := context.WithCancel(ctx)
		e.SetSubscription(strings.Join(panes, " "), cancel)
		started := time.Now()
		refs := make([]host.PaneRef, len(panes))
		for i, p := range panes {
			refs[i] = host.ParsePane(p)
		}
		err := w.Watch(sctx, refs, func(urgent bool) {
			e.SetLive(me) // the first one is SubscriptionStarted: snapshot to cover the gap before it
			e.Poke(urgent)
		})
		e.ClearLive(me)
		cancel()
		resubbed := e.TakeResubbed()
		if resubbed || ctx.Err() != nil {
			continue
		}
		if time.Since(started) > time.Minute {
			backoff = time.Second
			logs.Reset()
		}
		if err != nil && backoff >= 8*time.Second && logs.Due(time.Now()) {
			logger.Printf("herdr events: %v (retrying in %s)", err, backoff)
		}
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// RunHostWatch keeps a non-Herdr watcher host's change stream open (herdr-core
// today), reopening with backoff. Faithful move of Node.watchHost.
func RunHostWatch(ctx context.Context, w host.Watcher, sig *WatcherSignals) {
	me := sig.WatcherID()
	backoff := time.Second
	for ctx.Err() == nil {
		started := time.Now()
		_ = w.Watch(ctx, nil, func(urgent bool) {
			sig.SetLive(me) // the first one is the stream starting: snapshot to cover the gap before it
			sig.Poke(urgent)
		})
		sig.ClearLive(me)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > time.Minute {
			backoff = time.Second
		}
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// HostDue reports whether a host needs a snapshot on this tick: always without
// a signal; for a watcher host when kicked, its stream is not live, the slow
// snapshot elapsed, or it runs a compatible CLI pane whose spinner title emits
// no event (hasTraex). Faithful move of Node.hostDue's predicate.
func HostDue(sig *WatcherSignals, last time.Time, kicked, hasTraex bool) bool {
	if kicked || !sig.IsLive() || time.Since(last) >= SlowSnapshot {
		return true
	}
	return hasTraex
}

// Watchers tracks the current generation of host subscriptions. Updates are
// serialized with registry replacement by the engine mutex.
type Watchers struct {
	base, watch context.Context
	stop        context.CancelFunc
	hostStop    map[string]context.CancelFunc
	signals     map[string]*WatcherSignals
}

func NewWatchers(kinds ...string) Watchers {
	w := Watchers{signals: make(map[string]*WatcherSignals, len(kinds))}
	for _, kind := range kinds {
		w.signals[kind] = NewWatcherSignals()
	}
	return w
}

func (w *Watchers) Reset(hosts *host.Registry, events *Events) {
	sigs := map[string]*WatcherSignals{}
	for _, h := range hosts.All() {
		if _, ok := h.(host.Watcher); !ok {
			continue
		}
		if h.Kind() == host.Herdr {
			sigs[host.Herdr] = events.Signal()
		} else {
			sigs[h.Kind()] = NewWatcherSignals()
		}
	}
	w.signals = sigs
}

// Serve starts a subscription generation under the engine lock.
func (w *Watchers) Serve(ctx context.Context, hosts *host.Registry, events *Events, book *panes.PaneBook, logger *log.Logger, focus func(context.Context)) {
	w.base = ctx
	w.Restart(hosts, events, book, logger, focus)
}

// Restart cancels the old streams together. Every host gets a separate
// lifetime so an optional engine can disappear without affecting the others.
func (w *Watchers) Restart(hosts *host.Registry, events *Events, book *panes.PaneBook, logger *log.Logger, focus func(context.Context)) {
	if w.stop != nil {
		w.stop()
	}
	if w.base == nil {
		return
	}
	w.watch, w.stop = context.WithCancel(w.base)
	w.hostStop = map[string]context.CancelFunc{}
	for _, h := range hosts.All() {
		watcher, ok := h.(host.Watcher)
		if !ok {
			continue
		}
		ctx := w.subscribe(h.Kind())
		if h.Kind() == host.Herdr {
			go RunHerdrWatch(ctx, events, hosts, book, logger)
			focus(ctx)
		} else {
			go RunHostWatch(ctx, watcher, w.signals[h.Kind()])
		}
	}
}

func (w *Watchers) subscribe(kind string) context.Context {
	ctx, stop := context.WithCancel(w.watch)
	w.hostStop[kind] = stop
	return ctx
}

// Reconcile preserves the subscriptions of all unaffected hosts.
func (w *Watchers) Reconcile(added []host.Host, removed []string) {
	sigs := maps.Clone(w.signals)
	if sigs == nil {
		sigs = make(map[string]*WatcherSignals)
	}
	for _, kind := range removed {
		if stop := w.hostStop[kind]; stop != nil {
			stop()
			delete(w.hostStop, kind)
		}
		delete(sigs, kind)
	}
	for _, h := range added {
		if watcher, ok := h.(host.Watcher); ok {
			sigs[h.Kind()] = NewWatcherSignals()
			if w.watch != nil {
				go RunHostWatch(w.subscribe(h.Kind()), watcher, sigs[h.Kind()])
			}
		}
	}
	w.signals = sigs
}

func (w *Watchers) Signal(kind string) (*WatcherSignals, bool) {
	sig, ok := w.signals[kind]
	return sig, ok
}

func (w *Watchers) Snapshot() map[string]*WatcherSignals { return maps.Clone(w.signals) }
