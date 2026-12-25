package turnend

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Work is what the running turn has done so far, off the messages its process prints. It keeps counts and kinds, never
// words. The zero Work is a turn that has done nothing.
type Work struct {
	began   time.Time
	tools   int
	last    string // the kind of its last block (blockKinds)
	replied bool   // it wrote words after its last tool call: there is a reply to show
	silent  bool   // it closed the round with nothing to say, by design (supervision's silent finish, a quiet run)
	stop    string
}

// blockKinds are the kinds of content block the line names; stopReasons the stop reasons. Anything else reads "other":
// a gateway may put any words there.
var (
	blockKinds = map[string]string{"text": "text", "thinking": "thinking", "redacted_thinking": "thinking",
		"tool_use": "tool_use", "server_tool_use": "tool_use"}
	stopReasons = map[string]bool{"end_turn": true, "max_tokens": true, "stop_sequence": true, "tool_use": true,
		"pause_turn": true, "refusal": true, "model_context_window_exceeded": true}
)

// Message takes in an "assistant" line: one or more blocks of a message. A subagent's are not the turn's own.
func (w *Work) Message(line []byte, now time.Time) {
	var m struct {
		Parent  string `json:"parent_tool_use_id"`
		Message struct {
			Content []struct {
				Type  string          `json:"type"`
				Name  string          `json:"name"`
				Text  string          `json:"text"`
				Input json.RawMessage `json:"input"`
			} `json:"content"`
		} `json:"message"`
	}
	// A field of another type than these fails the line but not the fields around it.
	_ = json.Unmarshal(line, &m)
	if m.Parent != "" {
		return
	}
	for _, b := range m.Message.Content {
		if w.began.IsZero() {
			w.began = now
		}
		kind := blockKinds[b.Type]
		switch {
		case kind == "":
			kind = "other"
		case kind == "tool_use":
			w.tools++
			w.called(transcript.PersonaToolCall(proto.Item{ToolName: b.Name, ToolInput: b.Input}))
		case kind == "text" && strings.TrimSpace(b.Text) != "":
			w.replied = true
		}
		w.last = kind
	}
}

// called takes in a call of Persona's tool name ("" for any other tool). The calls that only close a round leave the
// words before them standing as the reply (transcript.lastFormalReply); any other displaces them.
func (w *Work) called(name string, input json.RawMessage) {
	switch name {
	case "supervision_finish":
		var in struct {
			Visibility string `json:"visibility"`
		}
		_ = json.Unmarshal(input, &in)
		w.silent = in.Visibility == "silent"
	case "schedule_run_quiet":
		w.silent = true
	default:
		w.replied, w.silent = false, false
	}
}

// Stopped is why the turn's last message stopped, as the model service said it (a message_delta's stop_reason); "" as
// a message starts, so that one cut off before it said so reads "none", not the reason of the message before it.
func (w *Work) Stopped(reason string) { w.stop = reason }

// End ends the turn, with result as the reply its process reports, and is the log line for one that did work and has no
// reply to show; "" for any other turn, and for one that did not end well (it failed, or the user stopped it).
// runtime_text_chars tells whose doing it is: above 0, the process had a reply and its messages did not carry it here;
// 0, the model wrote none. background: it left background work running, which wakes it for another turn.
//
// The values are bare words. What is in quotes is taken out of a log line before it is sent to a log service
// (errreport.Scrubber.Message), and the launcher and the models are what such turns are counted by.
func (w *Work) End(well, background bool, launcher, asked, reported, result string, now time.Time) string {
	t := *w
	*w = Work{}
	if !well || t.last == "" || t.replied || t.silent {
		return ""
	}
	stop := t.stop
	switch {
	case stop == "":
		stop = "none"
	case !stopReasons[stop]:
		stop = "other"
	}
	return fmt.Sprintf("turn_end_without_text runtime=claude launcher=%s asked_model=%s reported_model=%s stop=%s tools=%d "+
		"last_step=%s runtime_text_chars=%d background=%t elapsed_ms=%d", word(launcher), word(asked), word(reported), stop, t.tools, t.last,
		utf8.RuneCountInString(strings.TrimSpace(result)), background, now.Sub(t.began).Milliseconds())
}

// word is a name as one word of the line: "-" for none, with anything a name of a launcher or a model does not have
// as "_".
func word(s string) string {
	if s == "" {
		return "-"
	}
	s = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._:/@-", r) {
			return r
		}
		return '_'
	}, s)
	return s[:min(len(s), 80)]
}
