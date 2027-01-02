package metadata

import (
	"cmp"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/transcripttail"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Meta is a cheap summary of a transcript read from its head and tail only.
type Meta struct {
	tail                      transcripttail.QuickMeta
	loop                      *proto.LoopInfo
	toolLoop                  toolLoopScan
	goal                      *proto.GoalInfo // from backgroundTasks too: a goal is often set at the start of a long transcript
	plan                      *proto.PlanInfo // from the same scan (bgPlan): a TodoWrite is often far back in a long turn
	codexPlanAt               time.Time
	bg                        []proto.BackgroundTask // from backgroundTasks: the tail alone misses tasks started earlier in a long turn
	bgEnded                   []proto.BackgroundTask // recent shell / Monitor outcomes from the same scan
	bgWait                    bool                   // bg and loop are not known yet (a big first read is running)
	wf                        []proto.Workflow       // workflow runs, as the transcript tells them (bgWorkflows)
	wfScript                  map[string]string      // their script files by run id
	readAt                    time.Time
	codexModelSwitchAt        time.Time
	contextRestartRecommended bool
}

// Failure is how the latest turn failed on the model service (Session.TurnError…): its text, its kind, a usage
// limit's reset (zero: not known), whether the CLI goes on by itself after it and whether the turn did work first.
type Failure transcripttail.TurnFailure

// set puts the failure into a session; none clears what the session says of one.
func (f Failure) Set(s *proto.Session) {
	s.TurnError, s.TurnErrorKind, s.TurnErrorResumes, s.TurnErrorAfterWork = f.Text, f.Kind, f.Resumes, f.AfterWork
	s.TurnErrorCode = f.Code
	s.TurnErrorResetsAt = nil
	if !f.ResetsAt.IsZero() {
		t := f.ResetsAt.UTC()
		s.TurnErrorResetsAt = &t
	}
}

// Reported is the failure an app-server said of a turn (text, kind) before the rollout read may have it: with what the
// rollout adds (a usage limit's reset, the work) when its read already has the same failure. A read the file changed
// since has none (Node.meta), so what it has is the latest turn's.
func Reported(text, kind string, rollout Failure) Failure {
	f := Failure{Text: text, Kind: kind}
	if rollout.Text != "" && rollout.Kind == kind {
		f.ResetsAt, f.AfterWork = rollout.ResetsAt, rollout.AfterWork
		if rollout.Text == text {
			f.Code = rollout.Code
		}
	}
	if f.Code == "" && modelretry.AccountExhausted(text) {
		f.Code = proto.TurnErrorUpstreamUnavailable
	}
	return f
}

// QuickTail: how much of a transcript's end Read reads for its title and last words. One line can fill it:
// Claude Code writes its api-request-blob lines whole (300–500 KB each, 2026-11).
const QuickTail = transcripttail.Window

// MinInterval: how stale a growing transcript's title / last text / background tasks may get in the list.
const MinInterval = 3 * time.Second

// metaNow is meta with what was written since the last read, however recent that read: for a decision a list's read
// of a few seconds ago must not make (MinInterval).
func (n Reader) Fresh(path string, st os.FileInfo) Meta {
	n.mu.Lock()
	if prev, ok := n.cache.Metas().Get(path); ok {
		prev.readAt = time.Time{}
		n.cache.Metas().Put(path, prev)
	}
	n.mu.Unlock()
	return n.Read(path, st)
}

func (n Reader) Read(path string, st os.FileInfo) Meta {
	return n.metaWithBG(path, st, true)
}

// metaQuick reads head+tail metadata without starting full-file Scan work (for offline history and search discovery).
func (n Reader) Quick(path string, st os.FileInfo) Meta {
	return n.metaWithBG(path, st, false)
}

func (n Reader) metaWithBG(path string, st os.FileInfo, withBG bool) Meta {
	n.mu.Lock()
	m, ok := n.cache.Metas().Get(path)
	n.mu.Unlock()
	if len(m.tail.Rewound) == 0 {
		if rw := n.persisted(path); len(rw) > 0 {
			m.tail.Rewound = rw
			ok = false
		}
	}
	// A working agent's transcript grows all the time and every list rebuild (each herdr event) would re-read its
	// 384 KB tail and scan the new bytes: a dozen busy agents with large transcripts kept a node reading ~20 MB/s.
	// A growing file's meta is re-read at most every MinInterval; the list's rev comes from stat, so it stays exact.
	if ok && (m.tail.Size == st.Size() && m.tail.Mtime.Equal(st.ModTime()) || time.Since(m.readAt) < MinInterval) {
		// Retention advances even when the transcript does not. The scan itself stays cached.
		m.bgEnded = RecentBackgroundEnded(m.bgEnded)
		m.loop = ActiveLoop(m.loop, time.Now())
		if withBG && m.bgWait { // the background read may be done now
			m.bg, m.loop, m.goal, m.bgWait = n.BackgroundTasks(path)
			m.wf, m.wfScript = n.Workflows(path)
			m.bgEnded = n.Ended(path)
			m.tail.Ultracode, m.tail.UltracodeAt = n.Ultracode(path)
			m.plan, m.codexPlanAt = n.Plan(path)
			n.MergeFallback(path, &m)
			n.MergeNaming(path, &m)
			n.mu.Lock()
			current := n.cache.Metas().Value(path)
			m.toolLoop = current.toolLoop
			n.cache.Metas().Put(path, m)
			n.mu.Unlock()
		}
		if m.tail.Size != st.Size() || !m.tail.Mtime.Equal(st.ModTime()) {
			// Written since that read: a turn error it saw may be over (a "Continue" ran and ended well within the interval),
			// and a stale one would have it continued again. None for a few seconds is the safe side (#2185). The CLI's word
			// that it resumes by itself stays: it keeps anything from typing into the session, the safe side too, and the
			// writes that make the read stale are its own continuation at the reset or the wakes of the wait (#1710).
			m.tail.TurnErr = transcripttail.TurnFailure{Resumes: m.tail.TurnErr.Resumes, Line: m.tail.TurnErr.Line, Streak: m.tail.TurnErr.Streak}
		}
		return m
	}
	m = ReadSince(path, st, m) // m: the last read's, zero when there is none
	if m.tail.Start == "" {
		// A first prompt bigger than the head read (an inline image) hides where the session started: the node's own
		// assistant or health project says it (#2368).
		if dir := sessionexec.AssistantProjectOf(n.home, filepath.Base(filepath.Dir(path))); dir != "" {
			m.tail.Cwd = dir
		}
	}
	m.readAt = time.Now()
	if withBG {
		m.bg, m.loop, m.goal, m.bgWait = n.BackgroundTasks(path)
		m.wf, m.wfScript = n.Workflows(path)
		m.bgEnded = n.Ended(path)
		m.tail.Ultracode, m.tail.UltracodeAt = n.Ultracode(path)
		m.plan, m.codexPlanAt = n.Plan(path)
		n.MergeFallback(path, &m)
		n.MergeNaming(path, &m)
	} else {
		if !m.tail.TitleManual && st.Size() <= SyncLimit {
			n.MergeNaming(path, &m)
		}
		m.bgWait = true // a subsequent full n.meta call will populate Scan state
	}
	n.mu.Lock()
	current := n.cache.Metas().Value(path)
	m.toolLoop = current.toolLoop
	n.cache.Metas().Put(path, m)
	n.mu.Unlock()
	return m
}

func Read(path string, st os.FileInfo) Meta {
	return ReadSince(path, st, Meta{})
}

// ReadSince redirects to transcripttail.ReadQuickMetaSince, supplying
// the node's zst opener, prompt-title helper and Codex context-sample carryover.
func ReadSince(path string, st os.FileInfo, prev Meta) Meta {
	got := transcripttail.ReadQuickMetaSince(path, st, prev.Tail(), transcripttail.ReadHooks{
		OpenZst:           transcript.OpenRollout,
		PromptTitle:       PromptTitle,
		CarryCodexContext: codexhistory.CarryContextSample,
	})
	return FromTail(got)
}

func (m Meta) Tail() transcripttail.QuickMeta  { return m.tail }
func FromTail(t transcripttail.QuickMeta) Meta { return Meta{tail: t} }

// mergeNamingMetadata reuses the existing incremental scan, including when a cold scan finishes without another
// file append. Never publish a partial tail's automatic provenance before historical manual titles are checked.
func (n Reader) MergeNaming(path string, m *Meta) {
	sc := n.BackgroundScan(path)
	if sc == nil {
		return
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.pending || sc.off != m.tail.Size {
		if !m.tail.TitleManual {
			m.tail.TitleSource = ""
		}
		return
	}
	if sc.meta.Speed.Supersedes(m.tail.Speed) {
		m.tail.Speed = sc.meta.Speed
	}
	if sc.meta.ClaudeModelSetAt.After(m.tail.ClaudeModelSetAt) { // a long tool result can push it out of the tail
		m.tail.ClaudeModelSet, m.tail.ClaudeModelSetAt = sc.meta.ClaudeModelSet, sc.meta.ClaudeModelSetAt
	}
	m.tail.OutputTokens = sc.meta.OutputTokens
	m.contextRestartRecommended = sc.meta.ContextRestartRecommended()
	if m.tail.Codex && sc.meta.ModelAt.After(m.tail.ModelAt) {
		// A long tool result can push the latest turn_context out of the quick tail.
		m.tail.Model, m.tail.ModelAt = sc.meta.Model, sc.meta.ModelAt
	}
	if m.tail.Codex && sc.meta.Model == m.tail.Model {
		m.codexModelSwitchAt = sc.meta.CodexModelSwitchAt
	}
	if m.tail.Codex && sc.meta.ServiceTierAt.After(m.tail.ServiceTierAt) {
		m.tail.ServiceTier, m.tail.ServiceTierAt = sc.meta.ServiceTier, sc.meta.ServiceTierAt
	}
	if m.tail.Codex && sc.meta.EffortAt.After(m.tail.EffortAt) {
		// A long tool result can push the latest turn_context out of the quick tail.
		m.tail.Effort, m.tail.EffortAt = sc.meta.Effort, sc.meta.EffortAt
	}
	if sc.meta.TitleManual {
		m.tail.Title, m.tail.TitleManual, m.tail.TitleSource = sc.meta.Title, true, "manual"
	} else if sc.meta.TitleSource != "" {
		m.tail.Title, m.tail.TitleManual, m.tail.TitleSource = sc.meta.Title, false, sc.meta.TitleSource
	} else if m.tail.Codex {
		// Rollouts do not distinguish a manually chosen thread name from an automatic one.
		m.tail.TitleSource = ""
	} else if m.tail.TitleSource == "" {
		m.tail.TitleSource = "prompt"
	}
}

func ParseTranscriptHeadBytes(b []byte) (head transcript.Meta, start string, agentIntroduced bool) {
	head, start, agentIntroduced, _ = transcript.ParseHeadBytes(b)
	return head, start, agentIntroduced
}

// putActivity puts the session's activity on s for the list: what its latest tool call does, since when, and the
// Agent's own words its line quotes, whole (Session.ActivityOriginal, #24758; the manager adds the summary).
func (m Meta) PutActivity(s *proto.Session) {
	s.Activity, s.ActivityAt = m.tail.Doing, nil
	if m.tail.Doing != "" && !m.tail.DoingAt.IsZero() {
		at := m.tail.DoingAt.UTC()
		s.ActivityAt = &at
	}
	s.SetActivityParts(s.ActivitySummary(), m.tail.DoingWords)
}

// putQuietEnd puts on a runtime's row at rest that its latest turn ended with nothing to say, and what stands in its
// place: the words from before that turn (the runtime's own, when none are known), and the question they still ask.
func (m Meta) PutQuietEnd(s *proto.Session) {
	quiet := m.tail.QuietEnd && (s.Status == proto.StatusDone || s.Status == proto.StatusIdle)
	s.SetQuietEnd(quiet, m.tail.SaidAt)
	if quiet {
		s.LastText = cmp.Or(Snippet(m.tail.LastText), s.LastText)
		s.Asks, s.AsksRead = transcripttail.QuietAsks(s, m.tail.Asks), true
	}
}

// metaOfRow is meta for a runtime's row s. What a turn that just ended said is read now, not up to MinInterval
// later: until then an Orca chat's NO_REPLY would stand as a finished turn nobody has seen.
func (n Reader) ForRow(path string, st os.FileInfo, s *proto.Session) Meta {
	m := n.Read(path, st)
	if m.tail.ByOrca && s.Status == proto.StatusDone && (m.tail.Size != st.Size() || !m.tail.Mtime.Equal(st.ModTime())) {
		return n.Fresh(path, st)
	}
	return m
}

// LastUsed is when the session was last really used: its last exchange, or the file time for transcripts
// without any (only system lines).
func LastUsed(m Meta, st os.FileInfo) time.Time {
	return transcripttail.LastUsed(m.tail.Activity, st)
}

// Untitled gives sessions without an AI title (headless ones) their first message as title (promptTitle).
func Untitled(s *proto.Session, m Meta) {
	if s.Title != "" {
		return
	}
	title := m.tail.PromptTitle
	if !m.tail.PromptTitleSet {
		title = PromptTitle(m.tail.First)
	}
	if title != "" {
		s.Title = title
		if m.tail.TitleSource == "prompt" {
			s.TitleSource = proto.TitleSourcePrompt
		}
	}
}

// promptTitle is a first message as a row's title: what the user wrote, not the context blocks it starts with (the
// main conversation's, a Feishu /agent request's), or the title of the block it is made of only ("continue the old main
// chat"). Stripped first, clipped after. An agy pane's row falls back to it too (agytitle.go).
func PromptTitle(first string) string {
	first = transcript.Title(first)
	if first == "" {
		return ""
	}
	r := []rune(Snippet(first))
	if len(r) > 40 {
		r = append(r[:40], '…')
	}
	return string(r)
}

// Reader shares the cache lock with the other connection resources. The scan
// lock is taken only after releasing the connection lock.
type Reader struct {
	mu        *sync.Mutex
	cache     *transcriptindex.MetaCache[Meta, *Scan]
	home      string
	persisted func(string) []string
}

func New(mu *sync.Mutex, cache *transcriptindex.MetaCache[Meta, *Scan], home string, persisted func(string) []string) Reader {
	return Reader{mu, cache, home, persisted}
}
func (m Meta) Failure() Failure     { return Failure(m.tail.TurnErr) }
func (m Meta) ClaudeTurnOpen() bool { return m.tail.ClaudeTurn && !m.tail.TurnClosed }

// RewindLocked invalidates the same cached summary for a newly applied rewind
// and one restored on reconnect. The caller holds the connection lock.
func (n Reader) RewindLocked(path string, f *transcript.File) {
	m := n.cache.Metas().Value(path)
	m.tail.Rewound, m.tail.Mtime, m.readAt = f.RewoundLines(), time.Time{}, time.Time{}
	n.cache.Metas().Put(path, m)
}

// ExpireLocked lets the next read see new input even within MinInterval.
// Callers hold the connection lock. Absent paths stay absent.
func (n Reader) ExpireLocked(path string) {
	if m, ok := n.cache.Metas().Get(path); ok {
		m.readAt = time.Time{}
		n.cache.Metas().Put(path, m)
	}
}

func (m Meta) Loop() *proto.LoopInfo                        { return m.loop }
func (m Meta) WithLoop(v *proto.LoopInfo) Meta              { m.loop = v; return m }
func (m Meta) Goal() *proto.GoalInfo                        { return m.goal }
func (m Meta) Plan() *proto.PlanInfo                        { return m.plan }
func (m Meta) CodexPlanAt() time.Time                       { return m.codexPlanAt }
func (m Meta) Background() []proto.BackgroundTask           { return m.bg }
func (m Meta) WithBackground(v []proto.BackgroundTask) Meta { m.bg = v; return m }
func (m Meta) Ended() []proto.BackgroundTask                { return m.bgEnded }
func (m Meta) WithEnded(v []proto.BackgroundTask) Meta      { m.bgEnded = v; return m }
func (m Meta) Pending() bool                                { return m.bgWait }
func (m Meta) Workflows() []proto.Workflow                  { return m.wf }
func (m Meta) WithWorkflows(v []proto.Workflow) Meta        { m.wf = v; return m }
func (m Meta) Scripts() map[string]string                   { return m.wfScript }
func (m Meta) WithScripts(v map[string]string) Meta         { m.wfScript = v; return m }
func (m Meta) ReadAt() time.Time                            { return m.readAt }
func (m Meta) WithReadAt(v time.Time) Meta                  { m.readAt = v; return m }
func (m Meta) CodexModelSwitchAt() time.Time                { return m.codexModelSwitchAt }
func (m Meta) ContextRestartRecommended() bool              { return m.contextRestartRecommended }
func (m Meta) WithStampOf(other Meta) Meta {
	m.readAt, m.tail.Mtime = other.readAt, other.tail.Mtime
	return m
}

func (m Meta) WithTurnOpen(v bool) Meta                     { m.tail.TurnOpen = v; return m }
func (m Meta) WithModelFallback(v *proto.ModelRefusal) Meta { m.tail.ModelFallback = v; return m }
func (m Meta) WithContextAt(v time.Time) Meta               { m.tail.ContextAt = v; return m }
func (m Meta) WithContextTokens(v int) Meta                 { m.tail.ContextTokens = v; return m }
func (m Meta) WithSize(v int64) Meta                        { m.tail.Size = v; return m }

func Snippet(s string) string { return hooks.Snippet(s, 200) }
