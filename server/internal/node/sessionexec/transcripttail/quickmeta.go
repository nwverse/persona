package transcripttail

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// turnFailure is the package-internal backing record for TurnFailure so the
// application-layer record ratchet stays at zero while callers read fields.
type turnFailure struct {
	Text, Kind, Code string
	Line             string
	Streak           int
	ResetsAt         time.Time
	Resumes          bool
	AfterWork        bool
}

// TurnFailure is how the latest turn failed on the model service.
type TurnFailure = turnFailure

type readHooks struct {
	OpenZst           func(*os.File) (io.Reader, func(), error)
	PromptTitle       func(string) string
	CarryCodexContext func(prevTokens int, prevAt time.Time, prevTotal int64, curTokens int, curAt time.Time, curTotal int64, compacted bool) (int, time.Time, int64)
}

// ReadHooks supplies the optional non-leaf helpers ReadQuickMetaSince uses for
// compressed rollouts, prompt-title caching and Codex context-sample carry.
type ReadHooks = readHooks

type quickMeta struct {
	Size              int64
	Mtime             time.Time
	Title             string
	TitleManual       bool
	TitleSource       string
	OutputTokens      int
	Codex             bool
	First             string
	PromptTitle       string
	PromptTitleSet    bool
	Activity          time.Time
	Queue             []string
	QueuedInternal    int
	GoalTurn          bool
	AgentIntroduced   bool
	Cwd               string
	Start             string
	Model             string
	ServiceTier       string
	ServiceTierAt     time.Time
	Surface           string
	LastText          string
	Answer            string
	Asks              string
	LastTextAt        time.Time
	ByOrca            bool
	OrcaRollout       bool
	QuietEnd          bool
	SaidAt            time.Time
	LastPromptAt      time.Time
	Doing             string
	DoingAt           time.Time
	DoingWords        string
	Tool              string
	Wake              bool
	Mode              string
	ModeAt            time.Time
	ModeFromHead      bool
	Effort            string
	EffortAt          time.Time
	ModelAt           time.Time
	Version           string
	VersionAt         time.Time
	Ultracode         *bool
	UltracodeAt       time.Time
	Speed             transcript.SpeedObservation
	Sandbox           string
	ClaudeModelSet    string
	ClaudeModelSetAt  time.Time
	ContextTokens     int
	ContextWindow     int
	ContextAt         time.Time
	ContextCompacted  bool
	LastCompactAt     time.Time
	CodexContextTotal int64
	CacheTTL          proto.PromptCacheTTL
	ContextStats      transcript.ContextStats
	ContextFullWindow bool
	TurnClosed        bool
	CodexClosedTurnID string
	ClaudeTurn        bool
	ContentAt         time.Time
	TurnOpen          bool
	TurnActivityAt    time.Time
	TurnErr           TurnFailure
	ModelFallback     *proto.ModelRefusal
	Rewound           []string
}

// QuickMeta is the cheap head+tail summary ReadQuickMetaSince reads from a
// transcript file.
type QuickMeta = quickMeta

// ReadQuickMeta reads a transcript's head+tail summary with no prior state.
func ReadQuickMeta(path string, st os.FileInfo) QuickMeta {
	return ReadQuickMetaSince(path, st, QuickMeta{}, ReadHooks{})
}

// ReadQuickMetaSince reads a transcript's quick meta; prev is its meta from the
// last read (zero when there is none).
//
// The head is read for what belongs to the session's start (its first prompt,
// where it started, what a rollout says once at its start) and the tail for
// where the session stands, each into a Meta of its own: read into one, the
// first prompt's time, its open turn and its mode were the session's latest
// whenever the tail held no exchange, and one line can fill a tail (#5896).
// What the tail's lines do not say is as it stood before them: the last read's
// when nothing written since is out of the tail, else what the lines further
// back say (lookBack).
func ReadQuickMetaSince(path string, st os.FileInfo, prev QuickMeta, hooks ReadHooks) QuickMeta {
	if st == nil {
		return QuickMeta{}
	}
	m := QuickMeta{Size: st.Size(), Mtime: st.ModTime()}
	f, err := os.Open(path)
	if err != nil {
		return m
	}
	defer f.Close()
	if strings.HasSuffix(path, ".zst") {
		head, start, agentIntro := readHeadZst(f, hooks.OpenZst)
		m.AgentIntroduced = agentIntro
		m.Codex = head.Codex
		m.Cwd, m.Start = head.Cwd, start
		if identity.IsAssistantDir(start) || identity.InSpace(start) || start != "" && identity.IsAssistantDir(m.Cwd) {
			m.Cwd = start
		}
		m.First = head.FirstUser
		if hooks.PromptTitle != nil {
			m.PromptTitle, m.PromptTitleSet = hooks.PromptTitle(m.First), true
		}
		m.Surface = head.Surface
		m.Model, m.ModelAt = head.Model, head.ModelAt
		m.ServiceTier, m.ServiceTierAt = head.ServiceTier, head.ServiceTierAt
		m.Effort, m.EffortAt = head.Effort, head.EffortAt
		m.Version, m.VersionAt = head.Version, head.VersionAt
		m.LastPromptAt = head.LastPromptAt
		m.Mode, m.ModeAt, m.Sandbox = head.PermissionMode, head.ModeAt, head.CodexSandbox
		m.ModeFromHead = m.Mode != ""
		return m
	}
	var head transcript.Meta
	var start string
	if prev.Size > 0 && prev.Size <= st.Size() && prev.First != "" {
		head = transcript.Meta{Codex: prev.Codex, Cwd: prev.Cwd, FirstUser: prev.First, Surface: prev.Surface, Version: prev.Version, VersionAt: prev.VersionAt, Model: prev.Model, ModelAt: prev.ModelAt, ServiceTier: prev.ServiceTier, ServiceTierAt: prev.ServiceTierAt, Effort: prev.Effort, EffortAt: prev.EffortAt, LastPromptAt: prev.LastPromptAt, PermissionMode: prev.Mode, ModeAt: prev.ModeAt, CodexSandbox: prev.Sandbox, OrcaRollout: prev.OrcaRollout}
		start, m.AgentIntroduced = prev.Start, prev.AgentIntroduced
	} else {
		head, start, m.AgentIntroduced = transcript.ReadHead(f)
	}
	// What the tail may not repeat: a rollout names its directory, version and client on its first line only, its model
	// and effort once a turn. Nothing of the head's exchange, turn or mode.
	tm := transcript.Meta{Codex: head.Codex, Cwd: head.Cwd, Version: head.Version, VersionAt: head.VersionAt, Surface: head.Surface,
		Model: head.Model, ModelAt: head.ModelAt, ServiceTier: head.ServiceTier, ServiceTierAt: head.ServiceTierAt, Effort: head.Effort, EffortAt: head.EffortAt,
		GoalTurn: prev.GoalTurn, OrcaRollout: head.OrcaRollout}
	if prev.TitleManual && prev.Size <= st.Size() {
		tm.Title, tm.TitleManual, tm.TitleSource = prev.Title, true, "manual"
	}
	off := max(st.Size()-Window, 0)
	// covered: nothing written since the last read is out of the tail, so what that read knew stands where the tail's
	// lines say nothing.
	covered := off > 0 && prev.Size >= off && prev.Size <= st.Size()
	if covered {
		// All newly appended rows are in the tail, so it can invalidate the previous fallback itself.
		tm.ModelFallback = prev.ModelFallback
		tm.Speed = prev.Speed
		tm.ClaudeModelSet, tm.ClaudeModelSetAt = prev.ClaudeModelSet, prev.ClaudeModelSetAt
		if tm.Codex && prev.ModelAt.After(tm.ModelAt) {
			tm.Model, tm.ModelAt = prev.Model, prev.ModelAt
		}
		if tm.Codex && prev.ServiceTierAt.After(tm.ServiceTierAt) {
			tm.ServiceTier, tm.ServiceTierAt = prev.ServiceTier, prev.ServiceTierAt
		}
	}
	// The tail's lines in the transcript's tree: a turn the user went back over (a rewind in the terminal, then a recap
	// beside it) is not where the agent's last words come from (transcript/branch.go).
	var tail transcript.Tail
	tail.PriorModelFallback(tm.ModelFallback)
	tail.Rewound(prev.Rewound)
	m.Rewound = prev.Rewound
	whole := off // where the tail's whole lines begin: after the line off cuts
	buf := make([]byte, st.Size()-off)
	n, _ := f.ReadAt(buf, off)
	lines := bytes.Split(buf[:n], []byte("\n"))
	if off > 0 && len(lines) > 0 {
		whole += int64(len(lines[0]))
		lines = lines[1:] // first line is partial
	} else if off == 0 && len(lines) > 0 {
		lines[0] = bytes.TrimPrefix(lines[0], utf8BOM)
	}
	readTail := func() {
		var codexTurnAt time.Time
		for _, line := range lines {
			if len(line) == 0 {
				continue
			}
			ts := LineTime(line)
			if ts.After(m.ContentAt) {
				m.ContentAt = ts
			}
			prevOpen, prevClosed := tm.TurnOpen, tm.TurnClosed
			Line(line, &tm, &tail)
			tm.ObserveSpeed(line)
			tm.ObserveClaudeModelSet(line)
			if tm.Codex {
				switch {
				case tm.TurnClosed && !prevClosed:
					codexTurnAt = time.Time{}
				case tm.TurnOpen && !prevOpen:
					codexTurnAt = ts
				case tm.TurnOpen || (off > 0 && !tm.TurnClosed):
					if ts.After(codexTurnAt) {
						codexTurnAt = ts
					}
				}
			}
		}
		if tm.Codex && !tm.TurnClosed && (tm.TurnOpen || off > 0) {
			m.TurnActivityAt = codexTurnAt
		}
	}
	base := tm
	readTail()
	if rest, ok := tail.Revoked(); ok { // Claude went on from a turn the node took for rewound (transcript.File.RewoundAt)
		m.Rewound = rest
	}
	rewound := tail.Settle(&tm)
	// before: the transcript as it stood before the tail's lines, for what they do not say. Only its last words and
	// their time, last exchange, last prompt, Claude turn and mode are read. The last read's stand when nothing written
	// since is out of the tail and no turn in it was gone back over: after a rewind, what that read knew may all be the
	// turn gone back over (its words, its turn left working, its prompt and mode), so it is read again from the lines
	// before the tail, which the rewound turn's lines in the tail are not part of.
	var before QuickMeta
	if covered && !rewound {
		before = prev
	} else if off > 0 {
		// words: the tail has no words of the agent's (none, or only the rewound turn's).
		words := tm.LastText == "" && !tm.QuietEnd
		turn := !tm.TurnOpen && !tm.TurnClosed
		// An unscoped Codex command may turn out to belong to a closed turn.
		exchange := tm.LastActivity.IsZero() || tm.Codex && turn
		// Claude Code names the mode on every prompt, so it is at most a turn back. A rollout names it once a turn and
		// its turns outgrow the reach: its mode is taken when the lines read on the way say it, not looked for.
		mode := !tm.Codex && tm.PermissionMode == ""
		if words || exchange || turn || mode {
			before = lookBack(f, whole, transcript.Meta{Codex: tm.Codex, OrcaRollout: tm.OrcaRollout}, words, exchange, turn, mode, tm.LastPromptAt.IsZero())
		}
	}
	if tm.Codex && !tm.TurnOpen && !tm.TurnClosed && before.TurnClosed {
		// Only a command completion or metadata may be left in this window.
		// Decode from the known closed turn so cold and warm reads both keep
		// that turn's activity time rather than the later command's time.
		tm, tail = base, transcript.Tail{}
		tm.TurnClosed, tm.CodexClosedTurnID = true, before.CodexClosedTurnID
		m.TurnActivityAt = time.Time{}
		readTail()
	}
	words := off > 0 && tm.LastText == "" && (!covered || rewound) // the words that stand come from before the tail
	m.Title, m.Cwd, m.Model, m.LastText, m.First, m.Activity, m.Queue = tm.Title, tm.Cwd, tm.Model, tm.LastText, head.FirstUser, tm.LastActivity, tm.Queue
	m.QueuedInternal = tm.QueuedInternal()
	if prev.PromptTitleSet && prev.First == m.First {
		m.PromptTitle, m.PromptTitleSet = prev.PromptTitle, true
	} else if hooks.PromptTitle != nil {
		m.PromptTitle, m.PromptTitleSet = hooks.PromptTitle(m.First), true
	}
	if m.Activity.IsZero() {
		// No exchange in the tail (a tool result or a request bigger than it, then only a recap, a title, a hook's
		// summary): the last one before it. Never the head's, the session's first; none known leaves the file's time.
		m.Activity = before.Activity
	}
	if tm.LastText != "" {
		m.Answer = tm.TurnAnswer()
	}
	m.Codex = tm.Codex
	m.ServiceTier, m.ServiceTierAt = tm.ServiceTier, tm.ServiceTierAt
	m.TitleManual, m.TitleSource = tm.TitleManual, tm.TitleSource
	if off == 0 {
		m.OutputTokens = tm.OutputTokens // a whole-file tail; the incremental scan supplies larger files' totals
		if !tm.Codex && m.TitleSource == "" {
			m.TitleSource = "prompt"
		}
	} else if !m.TitleManual {
		m.TitleSource = "" // a historical custom-title may be outside this bounded read
	}
	m.Start = start
	if identity.IsAssistantDir(start) || identity.InSpace(start) || start != "" && identity.IsAssistantDir(m.Cwd) {
		m.Cwd = start
	}
	m.Surface = tm.Surface
	if m.Surface == "" {
		m.Surface = prev.Surface // Claude writes it on every line, a rollout on its first: the head read above has it
	}
	m.CodexClosedTurnID = tm.CodexClosedTurnID
	m.Wake, m.TurnClosed, m.LastTextAt, m.LastPromptAt = tm.LastTurnWake, tm.TurnClosed, tm.LastTextAt, tm.LastPromptAt
	m.GoalTurn = tm.GoalTurn
	if m.LastText == "" {
		m.LastText, m.Answer = before.LastText, before.Answer
		if m.LastTextAt.IsZero() {
			m.LastTextAt = before.LastTextAt // when the words that stand were written
		}
	}
	if m.LastPromptAt.IsZero() {
		// No message in the tail: the latest before it, the session's first when none nearer is known (one did come in).
		if m.LastPromptAt = before.LastPromptAt; m.LastPromptAt.IsZero() {
			m.LastPromptAt = head.LastPromptAt
		}
	}
	m.ByOrca, m.OrcaRollout = tm.RunByOrca() || prev.ByOrca, tm.OrcaRollout
	// A tail with no words, no start and no end of a turn leaves a quiet end as it stood before it.
	m.QuietEnd = tm.QuietEnd || off > 0 && tm.LastText == "" && !tm.TurnOpen && !tm.TurnClosed && before.QuietEnd
	if m.QuietEnd {
		if covered && !rewound && prev.QuietEnd && prev.LastTextAt.Equal(m.LastTextAt) {
			m.LastText, m.Answer, m.SaidAt, m.Asks = prev.LastText, prev.Answer, prev.SaidAt, prev.Asks // the same end, read before
		} else {
			text, at, answered := StandingWords(f, st.Size(), transcript.Meta{Codex: tm.Codex, OrcaRollout: tm.OrcaRollout})
			if assistantwire.CutOff(text) {
				text, at = "", time.Time{} // a turn that failed: this one's end is past it
			}
			m.LastText, m.Answer, m.SaidAt = text, text, at
			if !answered {
				m.Asks = closeout.AskOf(text)
			}
		}
	}
	succeeded := tm.TurnSucceeded()
	if !succeeded && off > 0 && assistantwire.CutOff(m.LastText) && (words || !rewound && tm.TurnError == "") {
		end := st.Size()
		if rewound {
			end = off
		}
		_, succeeded = LastWordsBefore(f, end)
	}
	if succeeded && assistantwire.CutOff(m.LastText) {
		m.LastText, m.Answer = "", ""
	}
	if !m.QuietEnd && !m.LastPromptAt.After(m.LastTextAt) { // a message after the question answered it (#5096)
		m.Asks = closeout.AskOf(m.LastText)
	}
	if t := tm.LastTool; t != nil {
		m.Doing, m.DoingWords = transcript.ActivityWords(t.Name, t.Input)
		m.DoingAt, m.Tool = t.At, t.Name
	}
	m.TurnOpen = tm.Codex && (tm.TurnOpen || off > 0 && !tm.TurnClosed)
	m.ClaudeTurn = !tm.Codex && tm.TurnOpen
	if !tm.Codex && !tm.TurnOpen && !tm.TurnClosed {
		m.ClaudeTurn, m.TurnClosed = before.ClaudeTurn, before.TurnClosed
	}
	m.ModelFallback = tm.ModelFallback
	streak := tm.UpstreamErrorStreak
	if prev.Size > 0 && prev.Size <= st.Size() && !rewound {
		streak = tm.ResolveUpstreamStreak(off, prev.TurnErr.Streak, prev.TurnErr.Line)
	}
	upstreamLine := ""
	if streak > 0 {
		upstreamLine = tm.LastUpstreamLine()
	}
	errCode := tm.TurnErrorCode
	if errCode == "" && tm.TurnError != "" && (streak >= 2 || modelretry.AccountExhausted(tm.TurnError)) {
		errCode = proto.TurnErrorUpstreamUnavailable
	}
	m.TurnErr = TurnFailure{Text: tm.TurnError, Kind: tm.TurnErrorKind, Code: errCode, Line: upstreamLine,
		Streak: streak, ResetsAt: tm.TurnErrorResetsAt, Resumes: tm.TurnErrorResumes, AfterWork: tm.TurnErrorAfterWork}
	if tm.TurnErrorKind == proto.TurnErrorUsageLimit && !tm.TurnErrorResumesSaid() && prev.Size > 0 && prev.Size <= st.Size() {
		m.TurnErr.Resumes = prev.TurnErr.Resumes
	}
	m.Mode, m.ModeAt, m.Effort, m.EffortAt, m.ModelAt, m.Sandbox = tm.PermissionMode, tm.ModeAt, tm.Effort, tm.EffortAt, tm.ModelAt, tm.CodexSandbox
	if m.Mode == "" && m.Sandbox == "" {
		if m.Mode, m.ModeAt, m.Sandbox = before.Mode, before.ModeAt, before.Sandbox; m.Mode == "" && m.Sandbox == "" {
			m.Mode, m.ModeAt, m.Sandbox = head.PermissionMode, head.ModeAt, head.CodexSandbox
			m.ModeFromHead = m.Mode != ""
		}
	}
	m.Speed = tm.Speed
	m.ClaudeModelSet, m.ClaudeModelSetAt = tm.ClaudeModelSet, tm.ClaudeModelSetAt
	m.Version, m.VersionAt, m.Ultracode, m.UltracodeAt = tm.Version, tm.VersionAt, tm.Ultracode, tm.UltracodeAt
	m.ContextTokens, m.ContextWindow, m.ContextAt, m.CacheTTL = tm.ContextTokens, tm.ContextWindow, tm.ContextAt, tm.CacheTTL
	m.ContextCompacted, m.LastCompactAt = tm.ContextCompacted, tm.LastCompactAt
	m.CodexContextTotal = tm.CodexContextTotal
	if tm.Codex && covered && !rewound && prev.CodexContextTotal > 0 && hooks.CarryCodexContext != nil {
		m.ContextTokens, m.ContextAt, m.CodexContextTotal = hooks.CarryCodexContext(
			prev.ContextTokens, prev.ContextAt, prev.CodexContextTotal,
			m.ContextTokens, m.ContextAt, m.CodexContextTotal,
			tm.ContextCompacted,
		)
	}
	m.ContextStats = tm.ContextStats
	m.ContextFullWindow = off == 0 || tm.ContextStats.CompactedInWindow
	if m.LastCompactAt.IsZero() && !rewound && prev.Size > 0 && prev.Size <= st.Size() {
		m.LastCompactAt = prev.LastCompactAt
	}
	if m.ContextTokens == 0 && !tm.ContextCompacted && prev.Size > 0 && prev.Size <= st.Size() {
		// Do not carry pre-compaction context tokens across a compaction boundary that fell out of the tail.
		if (covered && !rewound && prev.ContextCompacted) || (!covered && prev.Size < whole && hasCompactionBetween(f, prev.Size, whole)) {
			m.ContextCompacted = true
		} else {
			m.ContextTokens, m.ContextWindow, m.ContextAt = prev.ContextTokens, prev.ContextWindow, prev.ContextAt
			m.CodexContextTotal = prev.CodexContextTotal
		}
	}
	if m.CacheTTL == "" && prev.Size > 0 && prev.Size <= st.Size() {
		m.CacheTTL = prev.CacheTTL
	}
	if m.ContextTokens > 0 && m.ContextStats.Empty() && !tm.ContextCompacted && !m.ContextCompacted && prev.Size > 0 && prev.Size <= st.Size() {
		m.ContextStats, m.ContextFullWindow = prev.ContextStats, prev.ContextFullWindow
	}
	return m
}

// LastUsed returns when the session was last really used: its last exchange, or
// the file's modification time for transcripts without any (only system lines).
func LastUsed(activity time.Time, st os.FileInfo) time.Time {
	if !activity.IsZero() {
		return activity.UTC()
	}
	if st == nil {
		return time.Time{}
	}
	return st.ModTime().UTC()
}

func readHeadZst(f *os.File, openZst func(*os.File) (io.Reader, func(), error)) (head transcript.Meta, start string, agentIntroduced bool) {
	if openZst == nil {
		return transcript.Meta{}, "", false
	}
	reader, closeReader, err := openZst(f)
	if err != nil {
		return transcript.Meta{}, "", false
	}
	defer closeReader()
	const maxHead = 256 * 1024
	var buf []byte
	for target := 32 * 1024; ; target *= 2 {
		if target > maxHead {
			target = maxHead
		}
		chunk := make([]byte, target-len(buf))
		n, rerr := io.ReadFull(reader, chunk)
		if n > 0 {
			buf = append(buf, chunk[:n]...)
			head, start, agentIntroduced, _ = transcript.ParseHeadBytes(buf)
			if head.Cwd != "" && head.FirstUser != "" {
				break
			}
		}
		if rerr != nil || len(buf) >= maxHead {
			break
		}
	}
	return head, start, agentIntroduced
}

var (
	permissionModeKey     = []byte(`"permissionMode"`)
	userTypeCompact       = []byte(`"type":"user"`)
	userTypeSpaced        = []byte(`"type": "user"`)
	systemTypeCompact     = []byte(`"type":"system"`)
	systemTypeSpaced      = []byte(`"type": "system"`)
	toolResultKey         = []byte(`"tool_result"`)
	sidechainTrueKey      = []byte(`"isSidechain":true`)
	turnDurationKey       = []byte(`"turn_duration"`)
	stopHookSummaryKey    = []byte(`"stop_hook_summary"`)
	scheduledTaskFireKey  = []byte(`"scheduled_task_fire"`)
	localCommandKey       = []byte(`"local_command"`)
	localCommandStdoutKey = []byte(`<local-command-stdout>`)
	localCommandStderrKey = []byte(`<local-command-stderr>`)
	bashStdoutKey         = []byte(`<bash-stdout>`)
	bashStderrKey         = []byte(`<bash-stderr>`)
	taskNotificationKey   = []byte(`<task-notification>`)
	originKey             = []byte(`"origin"`)
	messageKey            = []byte("message")
	contentKey            = []byte("content")
	typeKey               = []byte("type")
	toolResultValue       = []byte("tool_result")
)

// lookBack reads how the transcript stood before end, where a tail read's whole
// lines begin: the line the tail's start cuts is read whole here (a tool result
// or a prompt bigger than the tail is the last exchange). It reads one stretch
// of lines ending at end into one Meta, a longer one each time (twice the last,
// re-reading the newer lines, as LastWordsBefore does) up to Reach, until that
// has what is asked for: the agent's last words, the last exchange, how the
// turn stands, the mode. For Claude transcripts that only need turn and/or mode,
// it uses a non-overlapping reverse block scan instead of doubling and parsing
// every line.
func lookBack(f io.ReaderAt, end int64, from transcript.Meta, words, exchange, turn, mode bool, needPrompt ...bool) QuickMeta {
	if f == nil || end <= 0 {
		return QuickMeta{}
	}
	wantPrompt := len(needPrompt) == 0 || needPrompt[0]
	floor := max(end-Reach, 0)
	if !from.Codex && !words && !exchange && (turn || mode) {
		if res, ok := lookBackClaudeTurnMode(f, end, floor, from, turn, mode, wantPrompt); ok {
			return res
		}
	}
	var b QuickMeta
	for chunk := int64(Window); end > 0; chunk = min(chunk*2, Reach) {
		start := max(end-chunk, 0)
		buf := make([]byte, end-start)
		if n, err := f.ReadAt(buf, start); err != nil && n < len(buf) {
			break
		}
		lines := bytes.Split(buf, []byte("\n"))
		firstWhole := start
		if start > 0 && len(lines) > 0 {
			firstWhole = start + int64(len(lines[0]))
			lines = lines[1:] // a partial line: whole in the next, longer stretch
		} else if start == 0 && len(lines) > 0 {
			lines[0] = bytes.TrimPrefix(lines[0], utf8BOM)
		}
		tm := from
		for _, line := range lines {
			if len(line) > 0 {
				Line(line, &tm, nil)
			}
		}
		b = QuickMeta{LastText: tm.LastText, LastTextAt: tm.LastTextAt, Activity: tm.LastActivity, LastPromptAt: tm.LastPromptAt,
			ClaudeTurn: tm.TurnOpen, TurnClosed: tm.TurnClosed, CodexClosedTurnID: tm.CodexClosedTurnID, QuietEnd: tm.QuietEnd,
			Mode: tm.PermissionMode, ModeAt: tm.ModeAt, Sandbox: tm.CodexSandbox}
		haveCore := (!words || b.LastText != "") && (!exchange || !b.Activity.IsZero()) && (!turn || b.ClaudeTurn || b.TurnClosed)
		if haveCore && (!mode || b.Mode != "") || start == 0 || chunk == Reach {
			break
		}
		if !from.Codex && (!words || b.LastText != "") && (!exchange || !b.Activity.IsZero()) {
			needTurn := turn && !b.ClaudeTurn && !b.TurnClosed
			needMode := mode && b.Mode == ""
			if (needTurn || needMode) && firstWhole > floor {
				if !needTurn || !chunkHasPrefixDependentTurnLine(lines) {
					if prefix, ok := lookBackClaudeTurnMode(f, firstWhole, floor, from, needTurn, needMode, wantPrompt && b.LastPromptAt.IsZero()); ok {
						if needTurn {
							b.ClaudeTurn, b.TurnClosed = prefix.ClaudeTurn, prefix.TurnClosed
						}
						if needMode {
							b.Mode, b.ModeAt = prefix.Mode, prefix.ModeAt
						}
						if b.LastPromptAt.IsZero() && !prefix.LastPromptAt.IsZero() {
							b.LastPromptAt = prefix.LastPromptAt
						}
						break
					}
				}
			}
		}
	}
	return b
}

// chunkHasPrefixDependentTurnLine reports whether any line in a parsed suffix chunk
// could change its TurnOpen/TurnClosed outcome if an earlier prefix were parsed first
// (a local-command/bash output rolling back an earlier local command, or an sdk-cli
// stop_hook_summary whose matching reply lived in the prefix).
func chunkHasPrefixDependentTurnLine(lines [][]byte) bool {
	for _, line := range lines {
		if len(line) == 0 {
			continue
		}
		if bytes.Contains(line, stopHookSummaryKey) && bytes.Contains(line, []byte(`"sdk-cli"`)) {
			return true
		}
		if bytes.Contains(line, localCommandStdoutKey) || bytes.Contains(line, localCommandStderrKey) ||
			bytes.Contains(line, bashStdoutKey) || bytes.Contains(line, bashStderrKey) {
			return true
		}
	}
	return false
}

// lookBackClaudeTurnMode scans backwards from end down to floor in non-overlapping
// Window blocks to resolve Claude TurnOpen/TurnClosed, PermissionMode/ModeAt, and
// (when wantPrompt is true) LastPromptAt without doubling or decoding unrelated lines
// (large tool_result lines, api-request-blob lines, assistant replies, etc.).
//
// If the scan encounters a context-dependent turn transition whose exact result
// depends on earlier lines (a valid sdk-cli stop_hook_summary, a local-command
// output line that rolls back a local command's turn, or an explicit Codex line),
// it returns ok=false so lookBack falls back to the exact forward scan.
func lookBackClaudeTurnMode(f io.ReaderAt, end, floor int64, from transcript.Meta, wantTurn, wantMode, wantPrompt bool) (QuickMeta, bool) {
	if f == nil || end <= floor {
		return QuickMeta{}, true
	}
	var out QuickMeta
	turnDone := !wantTurn
	modeDone := !wantMode
	// sawAssistantAfterLocal tracks whether a non-sidechain assistant line appeared
	// after an earlier local-command line (in forward order, i.e. seen before it
	// during reverse scan). Only matters if a local-command line itself is encountered
	// without a following local-command output; if a local-command output is seen while
	// turnDone is false, we bail out cleanly to exact forward parsing.
	fallback := false
	done := func() bool {
		return turnDone && modeDone && (!wantPrompt || !out.LastPromptAt.IsZero())
	}

	visit := func(line []byte) bool {
		// Single-pass top-level scan extracts type, permissionMode, isSidechain, and
		// timestamp in one sweep over top-level keys (skipping nested strings/composites
		// via bytes.IndexByte), avoiding repeated full-line bytes.Contains scans on 64 KiB+
		// tool_result and api-request-blob lines.
		hdr, hasHdr := scanLineHeader(line)
		if hasHdr {
			switch string(hdr.typ) {
			case "api-request-blob", "api-request-shape", "api-request", "api-request-route",
				"atis-latch", "cost-state", "tools-used",
				"assistant", "progress", "queue-operation", "file-history-snapshot",
				"custom-title", "ai-title", "last-prompt", "mode", "pr-link":
				// Never sets LastPromptAt, permissionMode, or TurnOpen/TurnClosed directly.
				if wantMode && out.Mode != "" && !modeDone && len(hdr.tsRaw) > 0 {
					if ts, err := time.Parse(time.RFC3339Nano, string(hdr.tsRaw)); err == nil {
						out.ModeAt = ts
						modeDone = true
					}
				}
				return !done()
			case "permission-mode":
				if wantMode && out.Mode == "" && !hdr.sidechain && len(hdr.modeRaw) > 0 {
					if mode, ts, ok := transcript.TopLevelPermissionMode(line); ok {
						out.Mode = mode
						if !ts.IsZero() {
							out.ModeAt = ts
							modeDone = true
						}
					}
				} else if wantMode && out.Mode != "" && !modeDone && len(hdr.tsRaw) > 0 {
					if ts, err := time.Parse(time.RFC3339Nano, string(hdr.tsRaw)); err == nil {
						out.ModeAt = ts
						modeDone = true
					}
				}
				return !done()
			case "user":
				// Fast path for >8 KiB user lines that match Line's skipped-large-user check.
				if len(line) > 8<<10 && bytes.Contains(line, userTypeCompact) && !notAPrompt(line) && !transcript.OrcaPrompt(line) {
					// Skipped large user lines never update tm.Updated, so !modeDone skips them.
					if wantMode && out.Mode == "" && !hdr.sidechain && len(hdr.modeRaw) > 0 {
						if mode, ts, ok := transcript.TopLevelPermissionMode(line); ok {
							out.Mode = mode
							if !ts.IsZero() {
								out.ModeAt = ts
								modeDone = true
							} else if lt := LineTime(line); !lt.IsZero() {
								out.ModeAt = lt
								modeDone = true
							}
						}
					}
					if bytes.Contains(line, toolResultKey) {
						// Skipped >8 KiB tool_result: no prompt time, no turn change.
						return !done()
					}
					if wantPrompt && out.LastPromptAt.IsZero() {
						if lt := LineTime(line); !lt.IsZero() {
							out.LastPromptAt = lt
						}
					}
					if !turnDone {
						out.ClaudeTurn, out.TurnClosed = true, false
						turnDone = true
					}
					return !done()
				}
			}
		}

		if wantPrompt && out.LastPromptAt.IsZero() {
			if pt := linePromptTime(line, from); !pt.IsZero() {
				out.LastPromptAt = pt
			}
		}
		if wantMode {
			if out.Mode == "" {
				if bytes.Contains(line, permissionModeKey) {
					if mode, ts, ok := transcript.TopLevelPermissionMode(line); ok {
						out.Mode = mode
						if !ts.IsZero() {
							out.ModeAt = ts
							modeDone = true
						} else if isSkippedLargeUserLine(line) {
							if lt := LineTime(line); !lt.IsZero() {
								out.ModeAt = lt
								modeDone = true
							}
						}
					}
				}
			} else if !modeDone {
				if ts := lineUpdatedTime(line); !ts.IsZero() {
					out.ModeAt = ts
					modeDone = true
				}
			}
		}
		if !turnDone {
			state, ok := classifyClaudeTurnLine(line, from)
			if !ok {
				fallback = true
				return false
			}
			switch state {
			case claudeTurnLineOpen:
				out.ClaudeTurn, out.TurnClosed = true, false
				turnDone = true
			case claudeTurnLineClosed:
				out.ClaudeTurn, out.TurnClosed = false, true
				turnDone = true
			}
		}
		return !done()
	}

	buf := make([]byte, min(int64(Window), end-floor))
	var rest []byte
	var stitch []byte
	for pos := end; pos > floor; {
		start := max(pos-int64(len(buf)), floor)
		block := buf[:pos-start]
		if n, err := f.ReadAt(block, start); err != nil && n < len(block) {
			return QuickMeta{}, true
		}
		for {
			i := bytes.LastIndexByte(block, '\n')
			if i < 0 {
				break
			}
			line := block[i+1:]
			if len(rest) > 0 {
				stitch = append(stitch[:0], line...)
				stitch = append(stitch, rest...)
				line = stitch
				rest = rest[:0]
			}
			if len(line) > 0 && !visit(line) {
				if fallback {
					return QuickMeta{}, false
				}
				return out, true
			}
			block = block[:i]
		}
		if len(rest) == 0 {
			rest = append(rest[:0], block...)
		} else if len(block) > 0 {
			stitch = append(stitch[:0], block...)
			stitch = append(stitch, rest...)
			rest, stitch = stitch, rest[:0]
		}
		pos = start
	}
	if !done() && floor == 0 && len(rest) > 0 {
		rest = bytes.TrimPrefix(rest, utf8BOM)
		if len(rest) > 0 {
			visit(rest)
			if fallback {
				return QuickMeta{}, false
			}
		}
	}
	return out, true
}

const (
	claudeTurnLineNone uint8 = iota
	claudeTurnLineOpen
	claudeTurnLineClosed
)

// classifyClaudeTurnLine determines whether a single Claude transcript line opens,
// closes, or leaves unchanged TurnOpen/TurnClosed when parsed by Line(line, &tm, nil).
// It returns ok=false whenever the line's turn transition depends on prior lines in the
// stream (such as a stop_hook_summary, a local-command output line, a peer/agent
// subagent notification that may depend on agentCalls/notified, or a Codex rollout line)
// so the caller can fall back to exact forward parsing.
func classifyClaudeTurnLine(line []byte, from transcript.Meta) (uint8, bool) {
	// Fast skip for the overwhelming majority of non-turn-changing lines:
	// assistant lines, pure request metadata lines, progress/hook/snapshot lines, etc.
	hasUser := bytes.Contains(line, userTypeCompact) || bytes.Contains(line, userTypeSpaced)
	hasSystem := bytes.Contains(line, systemTypeCompact) || bytes.Contains(line, systemTypeSpaced)
	hasAttachment := bytes.Contains(line, []byte(`"type":"attachment"`)) || bytes.Contains(line, []byte(`"type": "attachment"`))
	if !hasUser && !hasSystem && !hasAttachment {
		// Still check whether a line would switch the parser into Codex mode
		// (only lines containing "payload" can trigger isCodexLine).
		if bytes.Contains(line, []byte(`"payload"`)) &&
			(bytes.Contains(line, []byte(`"type":"session_meta"`)) || bytes.Contains(line, []byte(`"type":"event_msg"`)) ||
				bytes.Contains(line, []byte(`"type":"response_item"`)) || bytes.Contains(line, []byte(`"type":"turn_context"`)) ||
				bytes.Contains(line, []byte(`"type":"history_mutation"`))) {
			return claudeTurnLineNone, false
		}
		return claudeTurnLineNone, true
	}

	// Fast skip for pure request/trailing metadata lines (api-request-blob, api-request,
	// api-request-shape, api-request-route, atis-latch, cost-state, tools-used): they can
	// embed serialized user/system records inside their request payload, yet never change
	// Claude TurnOpen/TurnClosed.
	if transcript.IsPureRequestMetaLine(line) {
		return claudeTurnLineNone, true
	}

	// Fast path for the most frequent user line in long turns: a skipped >8 KiB user line.
	// Checking this before topLevelStringField avoids scanning 64 KiB+ tool_result payloads.
	if hasUser && !hasSystem && !hasAttachment && isSkippedLargeUserLine(line) {
		if bytes.Contains(line, toolResultKey) {
			return claudeTurnLineNone, true
		}
		return claudeTurnLineOpen, true
	}

	// If a line's real top-level "type" is "assistant" (e.g. an assistant message quoting
	// `"type":"user"` or `"type":"system"` in its prose or tool input), it never directly
	// opens or closes a Claude turn.
	if topTyp, ok := topLevelStringField(line, typeKey); ok {
		switch string(topTyp) {
		case "assistant", "progress", "queue-operation", "file-history-snapshot",
			"custom-title", "ai-title", "last-prompt", "mode", "permission-mode", "pr-link":
			return claudeTurnLineNone, true
		}
	}

	if hasAttachment && bytes.Contains(line, []byte(`"queued_command"`)) {
		// A queued_command attachment with <task-notification> or peer origin can emit a
		// non-queued Wake item depending on meta.agentCalls/notified; check conservatively.
		if bytes.Contains(line, taskNotificationKey) || bytes.Contains(line, originKey) {
			return claudeTurnLineNone, false
		}
	}

	if hasSystem {
		// Only four system subtypes can ever affect Claude TurnOpen/TurnClosed:
		// turn_duration, stop_hook_summary, scheduled_task_fire, and local_command.
		if !bytes.Contains(line, turnDurationKey) &&
			!bytes.Contains(line, stopHookSummaryKey) &&
			!bytes.Contains(line, scheduledTaskFireKey) &&
			!bytes.Contains(line, localCommandKey) {
			if !hasUser {
				return claudeTurnLineNone, true
			}
		} else {
			if bytes.Contains(line, stopHookSummaryKey) {
				// stop_hook_summary only closes sdk-cli turns; sdk-ts/cli stop_hook_summary lines
				// never close a turn in transcript.parseLine (line 1041 checks Entrypoint == "sdk-cli").
				// Skipping non-sdk-cli stop_hook_summary avoids unnecessary forward fallback on sdk-ts files.
				if bytes.Contains(line, []byte(`"sdk-cli"`)) &&
					(bytes.Contains(line, []byte(`"preventedContinuation":false`)) ||
						bytes.Contains(line, []byte(`"preventedContinuation": false`))) {
					return claudeTurnLineNone, false
				}
			}
			if bytes.Contains(line, localCommandKey) &&
				(bytes.Contains(line, localCommandStdoutKey) || bytes.Contains(line, localCommandStderrKey)) {
				// Local command output rolls back a prior local command's turn state.
				return claudeTurnLineNone, false
			}
			tm := from
			Line(line, &tm, nil)
			if tm.Codex {
				return claudeTurnLineNone, false
			}
			if tm.TurnClosed {
				return claudeTurnLineClosed, true
			}
			if tm.TurnOpen {
				return claudeTurnLineOpen, true
			}
			if !hasUser {
				return claudeTurnLineNone, true
			}
		}
	}

	if !hasUser {
		return claudeTurnLineNone, true
	}

	// User line path.
	if isSkippedLargeUserLine(line) {
		if bytes.Contains(line, toolResultKey) {
			return claudeTurnLineNone, true
		}
		return claudeTurnLineOpen, true
	}
	if bytes.Contains(line, sidechainTrueKey) {
		return claudeTurnLineNone, true
	}
	if bytes.Contains(line, toolResultKey) && isPureToolResultUserLine(line) {
		return claudeTurnLineNone, true
	}
	// Context-dependent user lines:
	// - local-command / bash output lines call endLocalTurn() to roll back beforeLocal
	// - task-notification deduplication uses meta.notified across lines
	// - origin peer messages from a subagent use meta.agentCalls/taskCalls across lines
	if bytes.Contains(line, localCommandStdoutKey) || bytes.Contains(line, localCommandStderrKey) ||
		bytes.Contains(line, bashStdoutKey) || bytes.Contains(line, bashStderrKey) {
		return claudeTurnLineNone, false
	}
	if bytes.Contains(line, taskNotificationKey) || bytes.Contains(line, originKey) {
		// Only fallback when the line is actually a user/attachment record that could
		// depend on prior meta.notified or meta.agentCalls state.
		return claudeTurnLineNone, false
	}

	// Non-pure-tool-result user line (small prompt, interrupt, local command, isMeta, compact summary, etc.).
	// Parse in isolation with Line: for all remaining user lines, TurnOpen/TurnClosed is purely local.
	tm := from
	Line(line, &tm, nil)
	if tm.Codex {
		return claudeTurnLineNone, false
	}
	if tm.TurnClosed {
		return claudeTurnLineClosed, true
	}
	if tm.TurnOpen {
		return claudeTurnLineOpen, true
	}
	return claudeTurnLineNone, true
}

type scannedLineHeader struct {
	typ       []byte
	modeRaw   []byte
	tsRaw     []byte
	sidechain bool
}

var (
	headerKeyPermMode  = []byte("permissionMode")
	headerKeyTimestamp = []byte("timestamp")
	headerKeySidechain = []byte("isSidechain")
	headerValTrue      = []byte("true")
)

// scanLineHeader parses a top-level JSON object's unescaped "type", "permissionMode",
// "timestamp", and "isSidechain" fields in a single zero-allocation pass, returning
// ok=false on malformed JSON, escaped keys, or trailing non-whitespace bytes so callers
// fall back to exact parsing.
func scanLineHeader(line []byte) (scannedLineHeader, bool) {
	var h scannedLineHeader
	i := skipSpaceIndex(line, 0, len(line))
	if i >= len(line) || line[i] != '{' {
		return h, false
	}
	i++
	for {
		i = skipSpaceIndex(line, i, len(line))
		if i >= len(line) {
			return h, false
		}
		if line[i] == '}' {
			i = skipSpaceIndex(line, i+1, len(line))
			return h, i == len(line) && len(h.typ) > 0
		}
		if line[i] == ',' {
			i++
			continue
		}
		if line[i] != '"' {
			return h, false
		}
		keyEnd := jsonStringEnd(line, i)
		if keyEnd < 0 {
			return h, false
		}
		key := line[i+1 : keyEnd]
		if bytes.IndexByte(key, '\\') >= 0 {
			return h, false
		}
		i = skipSpaceIndex(line, keyEnd+1, len(line))
		if i >= len(line) || line[i] != ':' {
			return h, false
		}
		i = skipSpaceIndex(line, i+1, len(line))
		if i >= len(line) {
			return h, false
		}
		switch line[i] {
		case '"':
			end := jsonStringEnd(line, i)
			if end < 0 {
				return h, false
			}
			val := line[i+1 : end]
			switch {
			case bytes.Equal(key, typeKey):
				if bytes.IndexByte(val, '\\') >= 0 {
					return h, false
				}
				h.typ = val
			case bytes.Equal(key, headerKeyPermMode):
				h.modeRaw = val
			case bytes.Equal(key, headerKeyTimestamp):
				h.tsRaw = val
			}
			i = end + 1
		case '{', '[':
			if bytes.Equal(key, typeKey) {
				return h, false
			}
			end := jsonSkipComposite(line, i)
			if end < 0 {
				return h, false
			}
			i = end
		default:
			start := i
			for i < len(line) && line[i] != ',' && line[i] != '}' && line[i] != ' ' && line[i] != '\t' && line[i] != '\n' && line[i] != '\r' {
				i++
			}
			if bytes.Equal(key, headerKeySidechain) {
				h.sidechain = bytes.Equal(line[start:i], headerValTrue)
			} else if bytes.Equal(key, typeKey) {
				return h, false
			}
		}
	}
}

// topLevelStringField returns the unescaped raw byte slice of a top-level JSON string field
// on line, or ok=false if missing, escaped, non-string, or malformed.
func topLevelStringField(line, target []byte) ([]byte, bool) {
	valStart, valEnd, ok := findJSONObjectField(line, 0, len(line), target)
	if !ok || valStart >= valEnd || line[valStart] != '"' || valEnd-valStart < 2 {
		return nil, false
	}
	inner := line[valStart+1 : valEnd-1]
	if bytes.IndexByte(inner, '\\') >= 0 {
		return nil, false
	}
	return inner, true
}

// lookBackMode delegates to lookBackClaudeTurnMode with wantTurn=false so mode-only
// and turn+mode scans share one single-pass reverse scanner.
func lookBackMode(f io.ReaderAt, end, floor int64, from transcript.Meta, wantPrompt bool) (string, time.Time, time.Time) {
	res, _ := lookBackClaudeTurnMode(f, end, floor, from, false, true, wantPrompt)
	return res.Mode, res.ModeAt, res.LastPromptAt
}

// linePromptTime returns the LastPromptAt timestamp that Line(line, &tm, nil)
// would record for a Claude user prompt line, skipping pure tool results, meta
// lines, sidechains, and non-user records without JSON decoding.
func linePromptTime(line []byte, from transcript.Meta) time.Time {
	if !bytes.Contains(line, userTypeCompact) && !bytes.Contains(line, userTypeSpaced) {
		return time.Time{}
	}
	if transcript.IsPureRequestMetaLine(line) {
		return time.Time{}
	}
	if isSkippedLargeUserLine(line) {
		if bytes.Contains(line, toolResultKey) {
			return time.Time{}
		}
		return LineTime(line)
	}
	if bytes.Contains(line, sidechainTrueKey) || notAPrompt(line) {
		return time.Time{}
	}
	if bytes.Contains(line, toolResultKey) && isPureToolResultUserLine(line) {
		return time.Time{}
	}
	tm := from
	Line(line, &tm, nil)
	return tm.LastPromptAt
}

// isPureToolResultUserLine reports whether a JSONL user record's message.content
// is an array whose every element is an object with "type":"tool_result". Such
// records never emit a user KindText item in transcript.ParseLine, so they can
// be skipped without JSON decoding while still parsing prompts that mention the
// literal text "tool_result" or mix tool_result blocks with text blocks.
func isPureToolResultUserLine(line []byte) bool {
	msgStart, msgEnd, ok := findJSONObjectField(line, 0, len(line), messageKey)
	if !ok || line[msgStart] != '{' {
		return false
	}
	contentStart, contentEnd, ok := findJSONObjectField(line, msgStart, msgEnd, contentKey)
	if !ok || line[contentStart] != '[' {
		return false
	}
	i := skipSpaceIndex(line, contentStart+1, contentEnd)
	if i >= contentEnd || line[i] == ']' {
		return false
	}
	for {
		if i >= contentEnd || line[i] != '{' {
			return false
		}
		elemEnd := jsonSkipComposite(line, i)
		if elemEnd < 0 || elemEnd > contentEnd {
			return false
		}
		typeStart, typeEnd, ok := findJSONObjectField(line, i, elemEnd, typeKey)
		if !ok || line[typeStart] != '"' || typeEnd-typeStart < 2 {
			return false
		}
		if !bytes.Equal(line[typeStart+1:typeEnd-1], toolResultValue) {
			return false
		}
		i = skipSpaceIndex(line, elemEnd, contentEnd)
		if i >= contentEnd {
			return false
		}
		if line[i] == ']' {
			return true
		}
		if line[i] != ',' {
			return false
		}
		i = skipSpaceIndex(line, i+1, contentEnd)
	}
}

func skipSpaceIndex(line []byte, i, limit int) int {
	for i < limit && (line[i] == ' ' || line[i] == '\t' || line[i] == '\r' || line[i] == '\n') {
		i++
	}
	return i
}

// findJSONObjectField finds the last value span [valStart, valEnd) for an
// unescaped top-level key inside the JSON object at line[objStart:objEnd].
// If a key is escaped or the object is malformed, it returns ok=false so callers
// fall back to full parsing.
func findJSONObjectField(line []byte, objStart, objEnd int, target []byte) (int, int, bool) {
	i := skipSpaceIndex(line, objStart, objEnd)
	if i >= objEnd || line[i] != '{' {
		return 0, 0, false
	}
	i++
	var foundStart, foundEnd int
	found := false
	for {
		i = skipSpaceIndex(line, i, objEnd)
		if i >= objEnd {
			return 0, 0, false
		}
		if line[i] == '}' {
			return foundStart, foundEnd, found
		}
		if line[i] == ',' {
			i++
			continue
		}
		if line[i] != '"' {
			return 0, 0, false
		}
		keyEnd := jsonStringEnd(line, i)
		if keyEnd < 0 || keyEnd >= objEnd {
			return 0, 0, false
		}
		key := line[i+1 : keyEnd]
		if bytes.IndexByte(key, '\\') >= 0 {
			return 0, 0, false
		}
		i = skipSpaceIndex(line, keyEnd+1, objEnd)
		if i >= objEnd || line[i] != ':' {
			return 0, 0, false
		}
		i = skipSpaceIndex(line, i+1, objEnd)
		if i >= objEnd {
			return 0, 0, false
		}
		valStart := i
		var valEnd int
		switch line[i] {
		case '"':
			end := jsonStringEnd(line, i)
			if end < 0 || end >= objEnd {
				return 0, 0, false
			}
			valEnd = end + 1
		case '{', '[':
			end := jsonSkipComposite(line, i)
			if end < 0 || end > objEnd {
				return 0, 0, false
			}
			valEnd = end
		default:
			for i < objEnd && line[i] != ',' && line[i] != '}' && line[i] != ' ' && line[i] != '\t' && line[i] != '\n' && line[i] != '\r' {
				i++
			}
			valEnd = i
		}
		if bytes.Equal(key, target) {
			foundStart, foundEnd, found = valStart, valEnd, true
		}
		i = valEnd
	}
}

// isSkippedLargeUserLine reports whether Line skips full transcript.ParseLine
// for this line.
func isSkippedLargeUserLine(line []byte) bool {
	return bytes.Contains(line, userTypeCompact) && len(line) > 8<<10 && !notAPrompt(line) && !transcript.OrcaPrompt(line) && !transcript.IsPureRequestMetaLine(line)
}

// lineUpdatedTime returns the timestamp that Line(line, &tm, nil) would record
// into tm.Updated for a preceding line when resolving ModeAt for a timestamp-less
// permission-mode record.
func lineUpdatedTime(line []byte) time.Time {
	// Skipped large user lines (>8 KiB) return early in Line without calling
	// transcript.ParseLine, so they never update tm.Updated.
	if isSkippedLargeUserLine(line) {
		return time.Time{}
	}
	if !bytes.Contains(line, timestampKey) {
		return time.Time{}
	}
	return topLevelTimestamp(line)
}

// topLevelTimestamp extracts a valid top-level "timestamp" from a JSON object
// line, matching transcript.ParseLine's e.Timestamp without full JSON decoding
// of nested message/tool payloads.
func topLevelTimestamp(line []byte) time.Time {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t' || line[i] == '\r' || line[i] == '\n') {
		i++
	}
	if i >= len(line) || line[i] != '{' {
		return time.Time{}
	}
	var ts time.Time
	i++
	for {
		for i < len(line) && (line[i] == ' ' || line[i] == '\t' || line[i] == '\r' || line[i] == '\n') {
			i++
		}
		if i >= len(line) {
			return time.Time{}
		}
		if line[i] == '}' {
			for i++; i < len(line); i++ {
				if line[i] != ' ' && line[i] != '\t' && line[i] != '\r' && line[i] != '\n' {
					return time.Time{}
				}
			}
			return ts
		}
		if line[i] == ',' {
			i++
			continue
		}
		if line[i] != '"' {
			return time.Time{}
		}
		keyEnd := jsonStringEnd(line, i)
		if keyEnd < 0 {
			return time.Time{}
		}
		key := line[i+1 : keyEnd]
		i = keyEnd + 1
		for i < len(line) && (line[i] == ' ' || line[i] == '\t' || line[i] == '\r' || line[i] == '\n') {
			i++
		}
		if i >= len(line) || line[i] != ':' {
			return time.Time{}
		}
		i++
		for i < len(line) && (line[i] == ' ' || line[i] == '\t' || line[i] == '\r' || line[i] == '\n') {
			i++
		}
		if i >= len(line) {
			return time.Time{}
		}
		switch line[i] {
		case '"':
			valEnd := jsonStringEnd(line, i)
			if valEnd < 0 {
				return time.Time{}
			}
			if bytes.Equal(key, []byte("timestamp")) {
				if parsed, err := time.Parse(time.RFC3339Nano, string(line[i+1:valEnd])); err == nil {
					ts = parsed
				}
			}
			i = valEnd + 1
		case '{', '[':
			next := jsonSkipComposite(line, i)
			if next < 0 {
				return time.Time{}
			}
			i = next
		default:
			for i < len(line) && line[i] != ',' && line[i] != '}' && line[i] != ' ' && line[i] != '\t' && line[i] != '\n' && line[i] != '\r' {
				i++
			}
		}
	}
}

func jsonStringEnd(line []byte, start int) int {
	i := start + 1
	for i < len(line) {
		rel := bytes.IndexByte(line[i:], '"')
		if rel < 0 {
			return -1
		}
		q := i + rel
		bs := 0
		for j := q - 1; j > start && line[j] == '\\'; j-- {
			bs++
		}
		if bs%2 == 0 {
			return q
		}
		i = q + 1
	}
	return -1
}

func jsonSkipComposite(line []byte, start int) int {
	depth := 0
	for i := start; i < len(line); i++ {
		switch line[i] {
		case '"':
			end := jsonStringEnd(line, i)
			if end < 0 {
				return -1
			}
			i = end
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

func hasCompactionBetween(f *os.File, start, end int64) bool {
	if f == nil || start < 0 || end <= start {
		return false
	}
	const maxGapScan = 64 << 20
	if end-start > maxGapScan {
		start = end - maxGapScan
	}
	r := bufio.NewReaderSize(io.NewSectionReader(f, start, end-start), 64*1024)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			compact := bytes.ReplaceAll(line, []byte(`": "`), []byte(`":"`))
			if bytes.Contains(compact, []byte(`"subtype":"compact_boundary"`)) ||
				bytes.Contains(compact, []byte(`"type":"compacted"`)) ||
				bytes.Contains(compact, []byte(`"type":"context_compacted"`)) {
				return true
			}
		}
		if err != nil {
			return false
		}
	}
}

// QuietAsks returns asks for a normal session and drops it for a bot chat: a bot's prose never asks the owner directly,
// only its items and cards do (#42034).
func QuietAsks(s *proto.Session, asks string) string {
	if s.IsBot() {
		return ""
	}
	return asks
}
