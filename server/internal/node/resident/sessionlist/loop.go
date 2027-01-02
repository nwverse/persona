package sessionlist

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/proto"
)

// Facts names the evidence used to decide whether this particular list is complete.
type Facts interface {
	Evidence() (*Round, *codexhome.WriterSnapshot, int)
}
type Builder[P Facts] interface {
	NewFacts(poll bool) P
	BuildRows(context.Context, bool, P) []proto.Session
}
type Loop[P Facts] struct {
	publisher Publisher
	writer    *codexdaemon.Registry
	builder   Builder[P]
}

func NewLoop[P Facts](p Publisher, writer *codexdaemon.Registry, builder Builder[P]) Loop[P] {
	return Loop[P]{p, writer, builder}
}
func (l Loop[P]) List(ctx context.Context, refresh bool) []proto.Session {
	return l.builder.BuildRows(ctx, refresh, l.builder.NewFacts(false))
}
func (l Loop[P]) writers(pass P) (bool, bool) {
	if l.writer == nil {
		return false, false
	}
	_, w, _ := pass.Evidence()
	return l.writer.WriterStatus(w)
}

// Snapshot retries once with fresh writer evidence, without repeating the host refresh.
func (l Loop[P]) Snapshot(ctx context.Context, refresh bool) ([]proto.Session, bool) {
	pass := l.builder.NewFacts(false)
	list := l.builder.BuildRows(ctx, refresh, pass)
	retry, incomplete := l.writers(pass)
	if retry {
		pass = l.builder.NewFacts(true)
		list = l.builder.BuildRows(ctx, false, pass)
		_, incomplete = l.writers(pass)
	}
	return list, l.incomplete(pass, true, incomplete) || ctx.Err() != nil
}

// Poll publishes only if the inventory generation still matches the scan.
func (l Loop[P]) Poll(ctx context.Context) ([]proto.Session, P, time.Time, bool) {
	gen := l.publisher.outsideListGen.Load()
	pass := l.builder.NewFacts(true)
	list := l.builder.BuildRows(ctx, false, pass)
	listed := time.Now()
	retry, incomplete := l.writers(pass)
	if l.publisher.outsideListGen.Load() != gen || retry {
		gen = l.publisher.outsideListGen.Load()
		pass = l.builder.NewFacts(true)
		list = l.builder.BuildRows(ctx, false, pass)
		listed = time.Now()
		_, incomplete = l.writers(pass)
	}
	revs := l.publisher.PublishGen(list, gen, l.incomplete(pass, true, incomplete))
	return list, pass, listed, len(revs) > 0
}
func (l Loop[P]) Incomplete(pass P, recordLog bool) bool {
	_, incomplete := l.writers(pass)
	return l.incomplete(pass, recordLog, incomplete)
}
func (l Loop[P]) incomplete(pass P, recordLog, writersIncomplete bool) bool {
	n := l.publisher
	round, _, unavailableHomes := pass.Evidence()
	var snap runtimeowner.ListSnapshot
	if round != nil {
		snap = round.runtimeSnap
	}
	unlistedName, unlistedRuntime := n.runtimes.IncompleteSince(snap)
	if unlistedRuntime && unlistedName == "" {
		unlistedName = "unknown"
	}
	incomplete := unavailableHomes > 0 || unlistedRuntime || writersIncomplete
	if recordLog {
		if prev := n.inventory.SetIncomplete(incomplete); prev != incomplete && n.logger != nil {
			if incomplete {
				n.logger.Printf("session list incomplete (unavailable_codex_homes=%d unlisted_runtime=%q writer_scan_incomplete=%t): keeping hub state marks and sending whole lists until complete",
					unavailableHomes, unlistedName, writersIncomplete)
			} else {
				n.logger.Printf("session list complete again: resuming incremental session patches and hub state-mark pruning")
			}
		}
	}
	return incomplete
}
