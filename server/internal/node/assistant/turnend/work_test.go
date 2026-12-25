package turnend_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/errreport"
	"github.com/nwverse/persona/server/internal/node/assistant/turnend"
)

var began = time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)

func block(kind, name, text, input string) string {
	b, _ := json.Marshal(map[string]any{"type": kind, "name": name, "text": text, "input": json.RawMessage(input)})
	return string(b)
}

func said(text string) string         { return block("text", "", text, "{}") }
func called(name, args string) string { return block("tool_use", name, "", args) }

func message(blocks ...string) []byte {
	return []byte(`{"type":"assistant","message":{"content":[` + strings.Join(blocks, ",") + `]}}`)
}

// turn is the line of a turn whose process printed blocks, one line each, and then stopped.
func turn(well bool, stop, result string, blocks ...string) string {
	var w turnend.Work
	for _, b := range blocks {
		w.Stopped("")
		w.Message(message(b), began)
	}
	w.Stopped(stop)
	return w.End(well, false, "work-claude", "claude-sonnet-5-6", "claude-sonnet-5-6-gateway", result, began.Add(64*time.Second))
}

const work = "Bash"

func TestATurnThatEndsWithoutAReplySaysWhy(t *testing.T) {
	for _, c := range []struct {
		name, line, want string
	}{
		{"worked, then nothing", turn(true, "end_turn", "", said("Looking."), called(work, "{}"), said("Next."), called(work, "{}")),
			"stop=end_turn tools=2 last_step=tool_use runtime_text_chars=0"},
		{"reached the output limit", turn(true, "max_tokens", "", called(work, "{}"), block("thinking", "", "", "{}")),
			"stop=max_tokens tools=1 last_step=thinking runtime_text_chars=0"},
		{"the message was cut off", turn(true, "", "", called(work, "{}")),
			"stop=none tools=1 last_step=tool_use runtime_text_chars=0"},
		{"the process had a reply that did not come", turn(true, "end_turn", " 好的。 ", called(work, "{}")),
			"stop=end_turn tools=1 last_step=tool_use runtime_text_chars=3"},
		{"only thought", turn(true, "end_turn", "", block("thinking", "", "", "{}")),
			"stop=end_turn tools=0 last_step=thinking runtime_text_chars=0"},
		{"blank words are no reply", turn(true, "a reason of a gateway", "", called(work, "{}"), said(" \n")),
			"stop=other tools=1 last_step=text runtime_text_chars=0"},
	} {
		want := "turn_end_without_text runtime=claude launcher=work-claude asked_model=claude-sonnet-5-6 " +
			"reported_model=claude-sonnet-5-6-gateway " + c.want + " background=false elapsed_ms=64000"
		if c.line != want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, c.line, want)
		}
	}
}

func TestATurnWithAReplyOrNoneByDesignSaysNothing(t *testing.T) {
	silent := `{"visibility":"silent"}`
	for name, line := range map[string]string{
		"replied":                           turn(true, "end_turn", "Done.", called(work, "{}"), said("Done.")),
		"replied, then closed the round":    turn(true, "end_turn", "", said("Done."), called("mcp__persona__supervision_finish", `{"visibility":"user"}`)),
		"the user stopped it, or it failed": turn(false, "tool_use", "", called(work, "{}")),
		"a silent finish":                   turn(true, "end_turn", "", called(work, "{}"), called("mcp__persona__supervision_finish", silent)),
		"a scheduled run with no news":      turn(true, "end_turn", "", called("mcp__persona__schedule_run_quiet", "{}")),
		"a local command":                   turn(true, "", ""),
	} {
		if line != "" {
			t.Errorf("%s: %q", name, line)
		}
	}
}

func TestOnlyTheTurnsOwnMessagesCount(t *testing.T) {
	var w turnend.Work
	w.Message(message(called(work, "{}")), began)
	w.Message([]byte(`{"type":"assistant","parent_tool_use_id":"toolu_1","message":{"content":[{"type":"text","text":"a subagent"}]}}`), began)
	if line := w.End(true, true, "claude", "", "", "", began); !strings.Contains(line, "tools=1") || !strings.Contains(line, "asked_model=- reported_model=-") || !strings.Contains(line, "background=true") {
		t.Fatalf("a subagent's words were taken as the reply: %q", line)
	}
	if line := w.End(true, true, "claude", "", "", "", began); line != "" {
		t.Fatalf("the turn after it carried its work: %q", line)
	}
}

// The line has no words of the conversation, whatever is in it, and it stays one line of bare key=value words, so
// that a log service gets the launcher and the models too (it takes out what is in quotes).
func TestTheLineHasNoWordsOfTheConversation(t *testing.T) {
	scrub := errreport.NewScrubber()
	rapid.Check(t, func(r *rapid.T) {
		const secret = "Zqx"
		words := rapid.StringMatching(secret + `[ a-z"\n]{0,20}`)
		var blocks []string
		for range rapid.IntRange(0, 5).Draw(r, "blocks") {
			switch rapid.IntRange(0, 2).Draw(r, "kind") {
			case 0:
				blocks = append(blocks, said(words.Draw(r, "text")))
			case 1:
				blocks = append(blocks, block(words.Draw(r, "type"), "", "", "{}"))
			default:
				in, _ := json.Marshal(map[string]string{"command": words.Draw(r, "command")})
				blocks = append(blocks, called(words.Draw(r, "tool"), string(in)))
			}
		}
		line := turn(true, words.Draw(r, "stop"), words.Draw(r, "result"), blocks...)
		if strings.Contains(line, secret) {
			r.Fatalf("words of the conversation are in %q", line)
		}
		if line == "" {
			return
		}
		if len(strings.Fields(line)) != 11 || strings.Contains(line, "\n") {
			r.Fatalf("not one line of eleven words: %q", line)
		}
		if got := scrub.Message(line); got != line {
			r.Fatalf("a log service gets %q for %q", got, line)
		}
	})
	// The companion's name for a channel of its own is no mail address to the scrubber.
	if line := "turn_end_without_text runtime=agy launcher=agy@work asked_model=claude-sonnet-5-6"; scrub.Message(line) != line {
		t.Fatalf("a log service gets %q", scrub.Message(line))
	}
	var w turnend.Work
	w.Message(message(called(work, "{}")), began)
	if line := w.End(true, true, "my \"own\"\nlauncher", strings.Repeat("m", 200), "", "", began); !strings.Contains(line, "launcher=my__own__launcher asked_model="+strings.Repeat("m", 80)+" ") {
		t.Fatalf("a name did not become one word: %q", line)
	}
}
