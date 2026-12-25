package orcahost

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/rpc"
)

// What people rely on when they take an Orca chat back to before one of their messages, with the files of its folder or
// without, held against random histories: messages with the same words, a folder that changes by hand, checkpoints Orca
// does not have, another chat at work in the folder, an app that shows an older chat, something that happens between two of
// the bridge's calls, files that cannot be put back or only in part, and answers that get lost:
//
//  1. The answer is what happened. A success that names the files: the chat is back and so are they. One that does not:
//     the chat is back, and the files were not asked for. A refusal: nothing changed. An error after the chat went back
//     says that, and whether the files are as they were or partly put back. Only an answer Orca never gave leaves it open.
//  2. The chat goes back to before the very message the app named, or not at all.
//  3. The files are not touched unless asked for, and go back to what they were at that message or stay, but for the part
//     Orca says it could not undo.
//  4. Orca is not asked for the files without its word that it has them, and an Orca that cannot is never asked.
//  5. A rewind of what is there works.
func TestRapidOrcaRewind(t *testing.T) {
	fake := orcarttest.New(t)
	rapid.Check(t, func(rt *rapid.T) {
		m := newRewindMachine(rt, t, fake)
		rt.Repeat(map[string]func(*rapid.T){
			"say something":     m.say,
			"say something (2)": m.say,
			"the folder changes by hand": func(*rapid.T) {
				m.files = m.next()
			},
			"another chat in the folder": func(*rapid.T) { m.busy = !m.busy },
			"the chat works or stops":    func(*rapid.T) { m.works = !m.works },
			"a checkpoint goes":          m.forget,
			"the app reads the chat":     func(*rapid.T) { m.app = slices.Clone(m.said) },
			"rewind":                     m.rewind,
			"rewind (2)":                 m.rewind,
		})
		if bad := fake.Invalid(); len(bad) > 0 {
			rt.Fatalf("Orca's schema refused %v", bad)
		}
	})
}

// saidOnce is one message of the person's: its id and words, the state of the folder's files right before it, and why Orca
// cannot put those back ("": it can).
type saidOnce struct {
	id, text string
	files    int
	missing  string
}

// partlyBack is the state of files Orca put back in part.
const partlyBack = -1

// rewindMachine is one chat of a fake Orca, its folder, and the app that shows it.
type rewindMachine struct {
	fake *orcarttest.Fake
	b    *Bridge
	can  bool // Orca can put files back

	n           int
	said, app   []saidOnce
	epoch       int
	files       int // each state of the folder has its number
	works, busy bool
	restores    string // how putting the files back goes: all, none, some
	answers     map[string]any
	between     func() // happens once, right before Orca does the rewind
	early       bool   // …or before it says whether it has the files
	loses       int    // so many answers to the rewind get lost
}

const rewindChat = "chat-1"

func newRewindMachine(rt *rapid.T, t *testing.T, fake *orcarttest.Fake) *rewindMachine {
	m := &rewindMachine{fake: fake, can: rapid.IntRange(0, 4).Draw(rt, "older Orca") > 0, answers: map[string]any{}, restores: "all"}
	caps := orcaisotest.ControlsCaps
	if m.can {
		caps = orcaisotest.FilesCaps
	}
	fake.Reset()
	fake.SetStatus(map[string]any{"capabilities": caps})
	fake.SetWorktrees(map[string]any{"worktreeId": "repo::/w/app", "path": "/w/app", "hostId": "local", "agents": []any{map[string]any{
		"paneKey": "structured-agent-session-" + rewindChat + ":leaf", "agentType": "codex", "state": "done", "updatedAt": 1793850000000}}})
	fake.Handle("agentSession.options", func(map[string]any) any {
		return map[string]any{"current": map[string]any{}, "rewind": map[string]any{"supported": true}}
	})
	fake.Handle("agentSession.history", func(map[string]any) any { return map[string]any{"ok": true, "page": m.page()} })
	fake.Handle("agentSession.rewindCheckpoint", m.checkpoint)
	fake.Handle("agentSession.rewind", m.goBack)
	m.b = NewBridge(&orcart.Client{MetaPath: fake.MetaPath}, nil, rewindLocal{}, func(string, ...any) {})
	m.b.peer = rpc.New("o", io.Discard)
	m.b.tabsPoll, m.b.botsPoll = time.Hour, time.Hour
	m.b.refresh(t.Context())
	return m
}

// rewindLocal is as much of the node as the bridge needs to list the chat.
type rewindLocal struct{ BridgeLocal }

func (rewindLocal) StartPrefix() string            { return "persona-" }
func (rewindLocal) Preview(s string) string        { return s }
func (rewindLocal) LauncherModelLimit() int        { return 10 }
func (rewindLocal) PublishChats(map[string]string) {}
func (rewindLocal) PublishBotHomes(*BotHomes)      {}
func (rewindLocal) NoteChat(orca, _, _, title string, _ Worktree, updated int64, _ time.Time) (string, string, int64) {
	return "p-" + orca, title, updated
}
func (rewindLocal) AppendClosed(rows []*orcawire.SessionRow, _ map[string]bool, _ map[string]string, _ map[string]bool, _ time.Time) []*orcawire.SessionRow {
	return rows
}

func (m *rewindMachine) next() int { m.n++; return m.n }

func (m *rewindMachine) say(t *rapid.T) {
	missing := rapid.SampledFrom([]string{"", "", "", "", "no-checkpoint", "capture-failed", "checkpoint-unavailable", "non-git"}).Draw(t, "checkpoint")
	m.said = append(m.said, saidOnce{id: fmt.Sprintf("u-%d", m.next()), text: rapid.SampledFrom([]string{"go on", "fix  it", "and the tests"}).Draw(t, "words"),
		files: m.files, missing: missing})
	if rapid.Bool().Draw(t, "the agent changes files") {
		m.files = m.next()
	}
}

func (m *rewindMachine) forget(t *rapid.T) {
	if len(m.said) == 0 {
		t.Skip("nothing was said")
	}
	m.said[rapid.IntRange(0, len(m.said)-1).Draw(t, "which")].missing = "checkpoint-unavailable"
}

// page is the chat's journal: the person's messages, each with an answer.
func (m *rewindMachine) page() map[string]any {
	items := []any{}
	for i, s := range m.said {
		items = append(items, map[string]any{"itemId": s.id, "revision": 1, "sequence": 2*i + 1, "observedAt": 1793850000000 + i,
			"body": map[string]any{"kind": "message", "role": "user", "blocks": []any{map[string]any{"type": "text", "text": s.text}}}},
			map[string]any{"itemId": "answer-" + s.id, "revision": 1, "sequence": 2*i + 2, "observedAt": 1793850000000 + i,
				"body": map[string]any{"kind": "message", "role": "assistant", "blocks": []any{map[string]any{"type": "text", "text": s.text}}}})
	}
	epoch := fmt.Sprintf("epoch-%d", m.epoch)
	return map[string]any{"epoch": epoch, "fence": 1, "working": m.works, "items": items, "hasOlder": false,
		"liveCursor": map[string]any{"epoch": epoch, "sequence": len(items)}}
}

func (m *rewindMachine) at(id string) int {
	return slices.IndexFunc(m.said, func(s saidOnce) bool { return s.id == id })
}

func (m *rewindMachine) happens() {
	if act := m.between; act != nil {
		m.between = nil
		act()
	}
}

// checkpoint is agentSession.rewindCheckpoint, goBack agentSession.rewind, as Orca 1.4.292 to 1.4.322 answer them (seen on
// an isolated runtime with a stand-in agent, #41193): an operation sent again gets the answer it had.
func (m *rewindMachine) checkpoint(p map[string]any) any {
	if m.early {
		m.happens()
	}
	why := "no-checkpoint"
	if i := m.at(p["itemId"].(string)); i >= 0 {
		if why = m.said[i].missing; why == "" && m.busy {
			why = "workspace-busy"
		}
	}
	if why == "" {
		return map[string]any{"canRestoreFiles": true}
	}
	return map[string]any{"canRestoreFiles": false, "reason": why}
}

func (m *rewindMachine) goBack(p map[string]any) any {
	m.happens()
	op := p["envelope"].(map[string]any)["clientOperationId"].(string)
	if m.answers[op] == nil {
		m.answers[op] = m.rewound(p["itemId"].(string), p["expectedEpoch"].(string), p["restoreFiles"] == true)
	}
	if m.loses--; m.loses >= 0 {
		return orcarttest.Lose()
	}
	return m.answers[op]
}

func (m *rewindMachine) rewound(id, epoch string, files bool) any {
	refused := func(why string) any {
		return map[string]any{"ok": false, "refusal": map[string]any{"code": "agent_session_operation_invalid", "message": "agent_session_rewind:" + why}}
	}
	i := m.at(id)
	switch {
	case epoch != fmt.Sprintf("epoch-%d", m.epoch):
		return refused("stale-epoch")
	case i < 0:
		return refused("invalid-target")
	case m.works:
		return refused("busy")
	case files && m.busy:
		return refused("workspace-busy")
	case files && m.said[i].missing != "":
		return refused("checkpoint-unavailable")
	}
	value := map[string]any{"itemId": id, "epoch": "new"}
	if files {
		value["filesRestored"] = m.restores == "all"
		switch m.restores {
		case "all":
			m.files = m.said[i].files
		case "some":
			m.files, value["filesRollbackIncomplete"] = partlyBack, true
		}
	}
	m.said, m.epoch = slices.Clone(m.said[:i]), m.epoch+1
	return map[string]any{"ok": true, "value": value}
}

func (m *rewindMachine) rewind(t *rapid.T) {
	if len(m.app) == 0 {
		t.Skip("the app shows no message")
	}
	i := rapid.IntRange(0, len(m.app)-1).Draw(t, "to before message")
	named, same := m.app[i], 1
	for _, later := range m.app[i+1:] {
		if later.text == named.text {
			same++
		}
	}
	restore := rapid.SampledFrom([]string{restoreCodeAndConversation, restoreCodeAndConversation, restoreConversation, ""}).Draw(t, "restore")
	files := restore == restoreCodeAndConversation
	m.restores = rapid.SampledFrom([]string{"all", "all", "none", "some"}).Draw(t, "putting the files back")
	m.loses = max(0, rapid.IntRange(-4, 2).Draw(t, "answers lost"))
	m.early = rapid.Bool().Draw(t, "early")
	switch rapid.IntRange(0, 9).Draw(t, "meanwhile") {
	case 7:
		m.between = func() { m.busy = true }
	case 8:
		m.between = func() {
			m.said = append(m.said, saidOnce{id: fmt.Sprintf("u-%d", m.next()), text: "go on", files: m.files})
		}
	case 9:
		m.between = func() {
			for i := range m.said {
				m.said[i].missing = "checkpoint-unavailable"
			}
		}
	}
	calm, lost := m.between == nil && m.loses == 0, m.loses
	fresh := slices.EqualFunc(m.app, m.said, func(a, b saidOnce) bool { return a.id == b.id })
	there := m.at(named.id)
	possible := there >= 0 && !m.works && (!files || m.can && !m.busy && m.said[there].missing == "")
	before, was, rewinds := slices.Clone(m.said), m.files, m.fake.Count("agentSession.rewind")

	raw, _ := json.Marshal(map[string]any{"session_id": "p-" + rewindChat, "prompt": named.text, "occurrence": same, "prompts_after": len(m.app) - 1 - i, "restore": restore})
	out, err := m.b.request(t.Context(), "session.rewind", raw)
	m.between, m.loses = nil, 0

	back := there >= 0 && len(m.said) == there && slices.EqualFunc(m.said, before[:there], func(a, b saidOnce) bool { return a.id == b.id })
	stays := len(m.said) >= len(before) && slices.EqualFunc(m.said[:len(before)], before, func(a, b saidOnce) bool { return a.id == b.id })
	if !back && !stays {
		t.Fatalf("asked to go back to before %q, %v became %v", named.id, before, m.said)
	}
	if !files && m.files != was {
		t.Fatalf("the files changed from %d to %d, and nobody asked for that", was, m.files)
	}
	for _, asked := range m.fake.Params("agentSession.rewind")[rewinds:] {
		if _, names := asked["restoreFiles"]; names && (!m.can || !files) {
			t.Fatalf("Orca was asked for the files: %v", asked)
		}
	}
	if err == nil {
		var answer rewindReply
		raw, _ = json.Marshal(out)
		_ = json.Unmarshal(raw, &answer)
		wanted := was
		if answer.CodeRestored {
			wanted = before[max(there, 0)].files
		}
		if !back || answer.CodeRestored != files || m.files != wanted || answer.Prompt != named.text {
			t.Fatalf("%s to before %q answers %s; the chat went back: %v, the files were %d and are %d", restore, named.id, raw, back, was, m.files)
		}
		return
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("it answers %v, which says nothing of what happened", err)
	}
	var data chatErrorData
	_ = json.Unmarshal(re.Data, &data)
	switch {
	case re.Code == rewindFilesFailed:
		if !back || m.files != was {
			t.Fatalf("it says that only the files failed; the chat went back: %v, the files were %d and are %d", back, was, m.files)
		}
	case re.Code == rewindFailed && data.Reason == "orca_rewind_files_partly":
		if !back || m.files != partlyBack {
			t.Fatalf("it says that the files are partly back; the chat went back: %v, the files are %d", back, m.files)
		}
	case re.Code == rewindFailed && lost > 1: // Orca never said what it did
	case back || m.files != was:
		t.Fatalf("it answers %s (%s), and the chat went back: %v, the files were %d and are %d", re.Code, re.Message, back, was, m.files)
	}
	if calm && fresh && possible && (!files || m.restores == "all") {
		t.Fatalf("%s to before %q, which is there, answers %v", restore, named.id, err)
	}
	if files && m.can && calm && there >= 0 && fresh && before[there].missing != "" && m.fake.Count("agentSession.rewind") > rewinds {
		t.Fatalf("Orca was asked to rewind though it does not have the files (%s)", before[there].missing)
	}
}
