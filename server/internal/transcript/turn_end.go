package transcript

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// LastTurnEnd finds the end of the latest turn in items (a session's last turn as its node pages it). The key is empty while the
// turn is open, or when the transcript has no end to go by. A turn ends where the runtime says so: Codex's
// task_complete, Claude Code's turn_duration, and Antigravity's agy_turn_end (all turn_duration items), or the user's
// stop (the interrupted notice, Codex's turn_aborted). Anything after that end that the agent wrote or that starts a
// turn (a message, a wake, a background task's notice, an injected line) belongs to a turn still going, or to one that
// left no end: it is not the turn that ended. A notice of the transcript's own after the end (a compaction) changes nothing.
func LastTurnEnd(items []proto.Item) (key string, at time.Time) {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch {
		case it.Kind == "turn_duration":
			key = it.ID
			if d := it.TurnDuration; d != nil && d.TurnID != "" {
				key = d.TurnID
			}
			return key, it.TS
		case it.Kind == proto.KindNotice && it.Text == InterruptedNotice:
			return it.ID, it.TS
		case it.Kind == proto.KindText, it.Kind == proto.KindToolUse, it.Kind == proto.KindToolResult, it.Kind == proto.KindThinking,
			it.Kind == proto.KindImage, it.Role == "user", it.Wake, it.Task != nil, it.Injected != nil:
			return "", time.Time{}
		}
	}
	return "", time.Time{}
}

// WithoutCompletionPlaceholders keeps the native end and its actual reply
// together when a runtime appends synthetic rows on reopening a transcript.
// A placeholder alone cannot establish that a turn completed.
func WithoutCompletionPlaceholders(items []proto.Item) []proto.Item {
	end := len(items)
	for end > 0 {
		it := items[end-1]
		if !resumePlaceholder(it) || it.Wake || it.Task != nil || it.Injected != nil || it.ModelRefusal != nil {
			break
		}
		end--
	}
	if end > 0 && end < len(items) && items[end-1].Kind == "turn_duration" {
		return items[:end]
	}
	return items
}

// LastTurnEndForSession excludes standalone compaction from task turn recovery. Older runtimes without turn_duration
// may confirm a completed assistant reply with StatusDone. Claude Code and Codex require a native end.
func LastTurnEndForSession(row proto.Session, items []proto.Item) (key string, at time.Time) {
	if row.Compaction.Running() {
		return "", time.Time{}
	}
	key, at = LastTurnEnd(WithoutCompletionPlaceholders(items))
	if key == "" {
		key, at = replyTurnEnd(row, items)
	}
	if writtenWhileCompacting(row, at) {
		return "", time.Time{}
	}
	return key, at
}

// WithoutCompactionEnds is items (one page, in order) without the turn_duration records row's own compaction wrote:
// those inside its interval, which LastTurnEndForSession leaves out too, and those since it started while it runs. A
// turn that ended before the session was compacted keeps its end, and so does one whose end names its own input
// (namesOwnInput). Any other end inside the interval may be the compaction's: it goes, since work continued once too
// often is better than work lost.
func WithoutCompactionEnds(row proto.Session, items []proto.Item) []proto.Item {
	c := row.Compaction
	if c == nil {
		return items
	}
	out := make([]proto.Item, 0, len(items))
	var input settledInputGroup
	asked, unasked := false, false // a compaction with its command on the page, and one without in this turn
	for _, it := range items {
		switch {
		case isSettledTurnInput(it):
			input.observe(it)
			unasked = false
		case it.Kind == "turn_duration":
			input.active = false
			if (writtenWhileCompacting(row, it.TS) || c.Running() && !it.TS.Before(c.StartedAt)) && !namesOwnInput(it, &input, unasked) {
				continue
			}
		default:
			input.active = false
			input.observeQueued(it)
			switch {
			case it.Kind != proto.KindNotice:
			case it.Text == CompactNotice:
				asked = true
			case it.Text == CompactedNotice:
				asked, unasked = false, unasked || !asked
			}
		}
		out = append(out, it)
	}
	return out
}

// namesOwnInput reports whether end proves that it closes the turn of input rather than a compaction.
//   - Codex compacts in a task of its own that no input opened, so that task's end names none.
//   - Antigravity's end names none behind a /compact line. Its export can lack that line, and then what the compaction
//     says is put down to the input before it. So behind a compaction without its command (unasked) a name proves nothing.
//   - Claude Code's end names only the record before it, whatever wrote it.
func namesOwnInput(end proto.Item, input *settledInputGroup, unasked bool) bool {
	d := end.TurnDuration
	if d == nil || !input.matches(d.UserItemID) {
		return false
	}
	return d.Source == "codex_task_complete" || d.Source == "agy_turn_end" && !unasked
}

// writtenWhileCompacting reports whether at falls inside row's finished compaction.
func writtenWhileCompacting(row proto.Session, at time.Time) bool {
	c := row.Compaction
	return c != nil && c.FinishedAt != nil && !c.StartedAt.IsZero() && !at.Before(c.StartedAt) && !at.After(*c.FinishedAt)
}

func replyTurnEnd(row proto.Session, items []proto.Item) (key string, at time.Time) {
	if row.Status != proto.StatusDone || row.Agent == "" && row.Launcher == "" ||
		row.Agent == "claude" || row.Agent == "codex" ||
		row.Launcher == "claude" || row.Launcher == "codex" {
		return "", time.Time{}
	}
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch {
		case it.Kind == proto.KindText && it.Role == "assistant" && !it.Narration:
			if it.ID == "" || it.TS.IsZero() || it.IsError || it.ModelRefusal != nil || it.CodexHeartbeatQuiet ||
				assistantwire.CutOff(it.Text) || (it.FullSize == 0 && strings.TrimSpace(it.Text) == "") {
				return "", time.Time{}
			}
			return "reply:" + it.ID, it.TS
		case it.Kind == proto.KindNotice && !it.IsError && it.ModelRefusal == nil &&
			it.Text != InterruptedNotice && !strings.HasPrefix(it.Text, APIErrorPrefix) && !assistantwire.CutOff(it.Text) &&
			!it.Wake && it.Task == nil && it.Injected == nil:
			continue
		default:
			return "", time.Time{}
		}
	}
	return "", time.Time{}
}
