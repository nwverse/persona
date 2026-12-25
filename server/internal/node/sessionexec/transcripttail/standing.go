package transcripttail

import (
	"bytes"
	"io"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	// StandingReach is how far back StandingWords looks: about a hundred quiet turns of half a megabyte each.
	StandingReach = 64 << 20
	standingBlock = 512 << 10
	// standingLineMost: a longer line is a tool's result or a picture, never the words looked for.
	standingLineMost = 4 << 20
)

// Standing is what an agent said last outside its turns that ended with nothing to say (a bot's NO_REPLY in Orca:
// transcript.Meta.QuietEnd): what stands after such a turn, whatever it said on the way. Answered: a person wrote to
// the agent since, so a question in Text is no longer open.
type Standing struct {
	Text     string
	At       time.Time
	Answered bool
}

// StandingWords reads it back from end; from holds what a rollout says on its first line only. Text is "" when nothing
// is found within StandingReach.
//
// It goes line by line, as a bot woken by events can have many quiet turns in a row, and parses only what was said:
// nearly all of those turns is what their tools gave back.
func StandingWords(f io.ReaderAt, end int64, from transcript.Meta) Standing {
	var s Standing
	quiet := false // inside a quiet turn, whose words are passed over up to its start
	linesBack(f, end, max(end-StandingReach, 0), standingBlock, func(line []byte) bool {
		m := from
		switch kind := kindOf(line); {
		case kind == turnLine:
			quiet = false
		case kind == inputLine:
			quiet = quiet && m.Codex // a Claude turn starts with its message, a Codex one before it
			s.Answered = s.Answered || slices.ContainsFunc(transcript.ParseLine(0, line, &m), byOwner)
		case kind == steerLine:
			s.Answered = s.Answered || slices.ContainsFunc(transcript.ParseLine(0, line, &m), byOwner)
		case kind == replyLine:
			items := transcript.ParseLine(0, line, &m)
			if m.QuietEnd {
				quiet = true
			} else if !quiet && m.LastText != "" {
				s.Text = m.LastText
				if i := slices.IndexFunc(items, byAgent); i >= 0 {
					s.At = items[i].TS
				}
				return false
			}
		}
		return true
	})
	return s
}

// byAgent: words of the agent's, or a page it showed, which can be all of a reply.
func byAgent(it proto.Item) bool {
	return it.Role == "assistant" && (it.Kind == proto.KindText || it.Kind == proto.KindVisualization)
}

// byOwner: a message a person typed: not a run's, a notice, another agent's, or a tool's result.
func byOwner(it proto.Item) bool {
	return it.Role == "user" && it.Kind == proto.KindText && it.ToolUseID == "" && it.From == "" && it.Source == nil
}

// lineKind is what a line is to StandingWords.
type lineKind int

const (
	otherLine lineKind = iota
	replyLine          // can hold a text of the agent's
	inputLine          // a message to the agent
	steerLine          // one taken in while a Claude turn ran
	turnLine           // a Codex turn's start
)

func kindOf(line []byte) lineKind {
	has := func(s string) bool { return bytes.Contains(line, []byte(s)) }
	switch {
	case has(`"type":"AgentMessage"`):
		return replyLine
	case has(`"type":"UserMessage"`):
		return inputLine
	case has(`"type":"task_started"`):
		return turnLine
	case has(`"isSidechain":true`):
		return otherLine
	case has(`"type":"assistant"`):
		if has(`"type":"text"`) {
			return replyLine
		}
	case has(`"type":"user"`):
		if !has(`"tool_result"`) && !notAPrompt(line) {
			return inputLine
		}
	case has(`"queued_command"`):
		return steerLine
	}
	return otherLine
}

// linesBack gives visit the lines of f that end between floor and end, the last first, until it returns false, reading
// a block at a time. A line is good until the next call. An empty one, and one longer than standingLineMost, is passed
// over.
func linesBack(f io.ReaderAt, end, floor, size int64, visit func(line []byte) bool) {
	buf := make([]byte, size)
	var rest []byte // the end of the line the block before starts in
	passing := false
	for end > floor {
		start := max(end-size, floor)
		block := buf[:end-start]
		if n, _ := f.ReadAt(block, start); n < len(block) {
			return
		}
		for {
			i := bytes.LastIndexByte(block, '\n')
			if i < 0 {
				break
			}
			line := block[i+1:]
			if len(rest) > 0 {
				line = append(slices.Clone(line), rest...)
				rest = rest[:0]
			}
			if !passing && len(line) > 0 && !visit(line) {
				return
			}
			passing, block = false, block[:i]
		}
		if passing = passing || len(rest)+len(block) > standingLineMost; passing {
			rest = rest[:0]
		} else {
			rest = append(slices.Clone(block), rest...)
		}
		end = start
	}
	if floor == 0 && !passing && len(rest) > 0 {
		visit(rest)
	}
}
