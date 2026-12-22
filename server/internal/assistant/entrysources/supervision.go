package entrysources

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	supervisionRecallTime  = 180 * time.Millisecond
	supervisionRecallBytes = 768
	supervisionRecallCount = 3
)

// One in-flight preparation bounds process-wide work even if an optional
// provider ignores cancellation. The slot belongs to the work, not its caller.
var supervisionRecallSlot = make(chan struct{}, 1)

var ErrSupervisionScopeChanged = errors.New("supervision recall scope unavailable or changed")

// SupervisionReviewReply returns a prepared advisory section with a successful review.
func SupervisionReviewReply(section string, receipt func(bool)) func(*string, *error) {
	return func(reply *string, err *error) {
		if *err == nil {
			*reply += section
		}
		receipt(*err == nil)
	}
}

// ReadSupervision uses the internal Recall port and compares its ledger hits
// against a fresh active projection before they can go on the wire.
func ReadSupervision(ctx context.Context, scope memoryapp.SupervisionScope, assembly memoryapp.Assembly, ledger memoryapp.EntrySource, ext func(context.Context) (RecallSources, error), currentGeneration func() uint64, selectEntries func(context.Context, RecallSources) []proto.AssistantEntry) ([]proto.AssistantEntry, error) {
	read := func(ctx context.Context, p proto.AssistantEntriesParams, personal bool) ([]proto.AssistantEntry, error) {
		if ledger == nil {
			return nil, nil
		}
		page, err := ledger.NewestAssistantEntries(ctx, p, personal)
		entries := slices.Clone(page.Entries)
		slices.Reverse(entries)
		return entries, err
	}
	port := NewRecallPortFromEntrySource(read, func(ctx context.Context, _ RecallRequest) (RecallSources, error) {
		return ext(ctx)
	}, currentGeneration, func(ctx context.Context, _ RecallRequest, sources RecallSources) (RecallSelection, error) {
		entries := selectEntries(ctx, sources)
		return NewRecallSelection(nil, nil, 0, entries, nil, memoryapp.EntryBytes(entries), nil), nil
	}, nil)
	p := scope.LedgerParams()
	result, err := Assemble(ctx, port, RecallSceneSupervision(), assembly, p, ledger != nil, nil)
	entries := result.Entries()
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	active, err := read(ctx, p, ledger != nil)
	if err != nil {
		return nil, err
	}
	return currentSupervisionLedger(entries, active), nil
}

// PrepareSupervision adds a short advisory section to a single send attempt.
// The caller retains the original text for any queue admission or retry.
func PrepareSupervision(ctx context.Context, text string, room int, collect func(context.Context) ([]proto.AssistantEntry, error), logf func(string, ...any)) (string, func(bool)) {
	omitted := func(reason string) (string, func(bool)) {
		logf("memory recall scene=supervision outcome=omitted reason=%s", reason)
		return text, func(bool) {}
	}
	room = min(room, supervisionRecallBytes)
	if room <= 0 {
		return omitted("inline_budget")
	}
	select {
	case supervisionRecallSlot <- struct{}{}:
	default:
		return omitted("busy")
	}
	work, cancel := context.WithTimeout(ctx, supervisionRecallTime)
	defer cancel()
	type result struct {
		entries []proto.AssistantEntry
		err     error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-supervisionRecallSlot }()
		entries, err := collect(work)
		done <- result{entries, err}
	}()
	select {
	case <-work.Done():
		return omitted("timeout")
	case got := <-done:
		switch {
		case work.Err() != nil || errors.Is(got.err, context.DeadlineExceeded):
			return omitted("timeout")
		case errors.Is(got.err, ErrSupervisionScopeChanged):
			return omitted("scope")
		case got.err != nil:
			return omitted("provider")
		case len(got.entries) == 0:
			return omitted("no_match")
		}
		section, count := renderSupervisionRecall(got.entries, room)
		if count == 0 {
			return omitted("inline_budget")
		}
		return text + section, func(delivered bool) {
			if delivered {
				logf("memory recall scene=supervision outcome=delivered entries=%d bytes=%d", count, len(section))
				return
			}
			logf("memory recall scene=supervision outcome=omitted reason=unconfirmed")
		}
	}
}

func renderSupervisionRecall(entries []proto.AssistantEntry, room int) (string, int) {
	var section string
	var bodies []string
	seen := make(map[string]bool)
	for _, entry := range entries {
		body := strings.TrimSpace(entry.Text)
		if body == "" || seen[body] || len(body) > room {
			continue
		}
		next := append(bodies, body)
		rendered := "\n\n" + prompts.RenderSupervisionRecall(next)
		if len(rendered) > room {
			continue
		}
		bodies, section = next, rendered
		seen[body] = true
		if len(bodies) == supervisionRecallCount {
			break
		}
	}
	return section, len(bodies)
}

// currentSupervisionLedger keeps only entries whose effective active row still
// matches the original. An edit, supersession, expiry or deletion drops a hit.
func currentSupervisionLedger(selected, active []proto.AssistantEntry) []proto.AssistantEntry {
	current := make(map[proto.AssistantEntryID]proto.AssistantEntry, len(active))
	for _, entry := range active {
		current[entry.ID] = entry
	}
	var valid []proto.AssistantEntry
	for _, entry := range selected {
		if strings.HasPrefix(string(entry.ID), memoryapp.ExtensionEntryIDPrefix) || reflect.DeepEqual(entry, current[entry.ID]) {
			valid = append(valid, entry)
		}
	}
	return valid
}
