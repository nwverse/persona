package transcript

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/agyfulltext"
	"github.com/nwverse/persona/server/internal/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/agentexec/agy/agyplan"
	"github.com/nwverse/persona/server/internal/agentexec/agy/filelinks"
	"github.com/nwverse/persona/server/internal/agentexec/agy/promptnotice"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type AgyStepUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadTokens          int64 `json:"cache_read_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheWriteTokens         int64 `json:"cache_write_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheWrite1hTokens       int64 `json:"cache_write_1h_tokens"`
	ContextWindow            int   `json:"context_window"`
	ModelContextWindow       int   `json:"model_context_window"`
}

type AgyToolCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type AgyStepTurnError struct {
	TurnError          string `json:"turn_error"`
	TurnErrorKind      string `json:"turn_error_kind"`
	TurnErrorCode      string `json:"turn_error_code"`
	TurnErrorResetsAt  string `json:"turn_error_resets_at"`
	TurnErrorAfterWork bool   `json:"turn_error_after_work"`
	TurnErrorResumes   bool   `json:"turn_error_resumes"`
}

type AgyStep struct {
	Index                    *int                 `json:"step_index"`
	Type                     string               `json:"type"`
	Source                   string               `json:"source"`
	Steered                  bool                 `json:"steered"`
	Status                   string               `json:"status"`
	CreatedAt                string               `json:"created_at"`
	UpdatedAt                string               `json:"updated_at"`
	Content                  string               `json:"content"`
	ClientMsgID              string               `json:"client_msg_id"`
	Thinking                 string               `json:"thinking"`
	Error                    string               `json:"error"`
	TurnError                *AgyStepTurnError    `json:"turn_error,omitempty"`
	PromptNotice             *promptnotice.Notice `json:"prompt_notice,omitempty"`
	Model                    string               `json:"model"`
	InputTokens              int64                `json:"input_tokens"`
	OutputTokens             int64                `json:"output_tokens"`
	CacheReadTokens          int64                `json:"cache_read_tokens"`
	CacheReadInputTokens     int64                `json:"cache_read_input_tokens"`
	CacheWriteTokens         int64                `json:"cache_write_tokens"`
	CacheCreationInputTokens int64                `json:"cache_creation_input_tokens"`
	CacheWrite1hTokens       int64                `json:"cache_write_1h_tokens"`
	ContextWindow            int                  `json:"context_window"`
	ModelContextWindow       int                  `json:"model_context_window"`
	Usage                    *AgyStepUsage        `json:"usage"`
	TruncatedFields          []string             `json:"truncated_fields"`
	Media                    json.RawMessage      `json:"media"`
	ToolCalls                []*AgyToolCall       `json:"tool_calls"`
	Seq                      int
	Key                      string
	Branch                   string
	Rendered                 [32]byte
	BackgroundStart          string
}

type AgyStepMemo struct {
	Seq      int
	Key      string
	Rendered [32]byte
	Running  bool
}

type AgyTranscriptUsage struct {
	Model         string
	ContextTokens int
	ContextWindow int
	OutputTokens  int
	Compactions   int
	Checkpoints   []AgyCheckpoint // folded transcript identities, populated by ExtractUsage
	LastInput     string          // last ordinary user input's step key, populated by ExtractUsage
	Turns         int
	Compacted     bool
	HasUsage      bool
	ContextStats  transcript.ContextStats
	First         string // the first message the user typed, as shown (agyUserText): an untitled pane's title (agytitle.go)
	Cwd           string // workspace directory from leading persona-context:///workspace.txt (agydesktop.go)
	ParentID      string // parent conversation UUID from a subagent's opening SYSTEM_MESSAGE envelope (agydesktop.go)
	SystemPrompt  string // task prompt from a subagent's opening SYSTEM_MESSAGE envelope (agydesktop.go)
	Turn          AgyTurnEvidence
	ModTime       time.Time       // transcript file mtime in UTC, used as fallback UpdatedAt for herdr agy panes
	Size          int64           // transcript file Size in bytes: a herdr agy pane row's Rev (proto.Session.Rev)
	Plan          *proto.PlanInfo // latest confirmed update_steps checklist (agyplan)
}

type AgyHistory struct {
	Token                string
	ObservedWakeRevision string
	Seq                  int
	Items                []proto.Item
	Usage                AgyTranscriptUsage
	// A compact export can leave full tool output in its step directory.
	Outputs             map[string]int
	Media               map[string]AgyMedia
	StepHashes          map[int][32]byte
	CheckpointSummary   string
	CheckpointSeq       int
	CheckpointSeqLatest bool
}

type AgyRevision struct {
	Length  int
	Hash    [32]byte
	Branch  string
	Native  string
	Rewrite string
	Steps   []AgyStepMemo
	Full    os.FileInfo // snapshot that supplied restored text
}

// renderedHash hashes only the fields projected into transcript items so
// status-only transitions (such as RUNNING -> DONE) or unrendered metadata
// changes do not masquerade as history rewrites.
func (s AgyStep) RenderedHash() [32]byte {
	h := sha256.New()
	var lenBuf [8]byte
	writeLen := func(n int) {
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(n))
		_, _ = h.Write(lenBuf[:])
	}
	write := func(v string) {
		writeLen(len(v))
		_, _ = io.WriteString(h, v)
	}
	writeBytes := func(v []byte) {
		writeLen(len(v))
		_, _ = h.Write(v)
	}
	write(s.Type)
	write(s.Source)
	if s.Steered {
		write("1")
	} else {
		write("")
	}
	write(s.Content)
	write(s.ClientMsgID)
	write(s.Thinking)
	write(s.Error)
	write(promptnotice.RenderedStatus(s.Status))
	if len(s.TruncatedFields) == 0 {
		writeLen(0)
	} else {
		n := len(s.TruncatedFields) - 1
		for _, f := range s.TruncatedFields {
			n += len(f)
		}
		writeLen(n)
		for i, f := range s.TruncatedFields {
			if i > 0 {
				_, _ = h.Write([]byte{0})
			}
			_, _ = io.WriteString(h, f)
		}
	}
	writeBytes(bytes.TrimSpace(s.Media))
	for _, tc := range s.ToolCalls {
		if tc == nil {
			write("")
			continue
		}
		write(tc.Name)
		writeBytes(bytes.TrimSpace(tc.Args))
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

// agyStepsRewritten reports whether a prefix change or file truncation altered
// settled history, rather than normal RUNNING -> DONE progress or non-rendered
// metadata updates.
func StepsRewritten(oldSteps, newSteps []AgyStepMemo) bool {
	if len(newSteps) < len(oldSteps) {
		return true
	}
	bySeq := make(map[int]AgyStepMemo, len(newSteps))
	for _, s := range newSteps {
		bySeq[s.Seq] = s
	}
	for _, prev := range oldSteps {
		cur, ok := bySeq[prev.Seq]
		if !ok {
			return true
		}
		if cur.Key != prev.Key {
			return true
		}
		if cur.Rendered != prev.Rendered && !prev.Running {
			return true
		}
	}
	return false
}

func Digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%x", sum[:10])
}

// agyBrain opens exactly the conversation directory. The directory entry must be
// a real directory, and subsequent reads stay inside it even through symlinks.
func Brain(dir, id string) (*os.Root, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	path := filepath.Join("brain", id)
	entry, err := root.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !entry.IsDir() {
		return nil, os.ErrNotExist
	}
	brain, err := root.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	info, err := brain.Stat(".")
	if err != nil || !os.SameFile(entry, info) {
		brain.Close()
		return nil, os.ErrNotExist
	}
	return brain, nil
}

func ReadFile(brain *os.Root, path string) ([]byte, error) {
	info, err := brain.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, os.ErrNotExist
	}
	return brain.ReadFile(path)
}

// parseAgySteps follows the native export rules in integrations/antigravity/lib/map.js.
// A same-step completion replaces its earlier record. A rewind invalidates the
// abandoned tail and gives replacement steps a new identity.
func ParseSteps(raw []byte, conversation string) ([]AgyStep, AgyRevision) {
	f := AgyFold{Conversation: conversation}
	f.Add(raw)
	return f.Steps, f.Revision(len(raw), sha256.Sum256(raw))
}

// parseAgyStepsMeta parses steps for metadata/usage/subagent inspection without full hashes or revision digests.
func ParseStepsMeta(raw []byte, conversation string) []AgyStep {
	f := AgyFold{Conversation: conversation}
	f.AddWithMode(raw, true)
	return f.Steps
}

// Fold is parseAgySteps' state after the complete lines it has read: the Steps kept and the Branch and Native
// revisions so far. Each line folds in on its own, so lines appended later go on from it (agyParse, agypane.go).
type AgyFold struct {
	Conversation   string
	Steps          []AgyStep
	Branch, Native string
}

// add folds raw's lines in, raw starting at a line.
func (f *AgyFold) Add(raw []byte) {
	f.AddWithMode(raw, false)
}

func (f *AgyFold) AddWithMode(raw []byte, metaOnly bool) {
	Steps, rev := f.Steps, AgyRevision{Branch: f.Branch, Native: f.Native}
	conversation := f.Conversation
	defer func() { f.Steps, f.Branch, f.Native = Steps, rev.Branch, rev.Native }()
	for line := range bytes.SplitSeq(raw, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var step AgyStep
		if json.Unmarshal(line, &step) != nil {
			continue
		}
		if !metaOnly {
			step.Rendered = step.RenderedHash()
		}
		if step.Index != nil && *step.Index >= 0 {
			step.Seq = *step.Index + 1
		} else if len(Steps) > 0 {
			step.Seq = Steps[len(Steps)-1].Seq + 1
		} else {
			step.Seq = 1
		}
		at := len(Steps)
		if len(Steps) > 0 && step.Seq <= Steps[len(Steps)-1].Seq {
			last := Steps[len(Steps)-1]
			// A step whose sequence nothing retained has is a late arrival, not a rewind: parallel tool calls are
			// exported as they finish, so a call that fails at once lands before its sibling's result. It takes its
			// place in order, keeps the Branch (every item ID) and marks the content as changed.
			floor := len(Steps) - 1
			for floor >= 0 && Steps[floor].Seq > step.Seq {
				floor--
			}
			updatesRunning := false
			if floor >= 0 {
				prev := Steps[floor]
				if prev.Seq == step.Seq && step.Type == prev.Type && prev.CreatedAt == step.CreatedAt {
					updatesRunning = liveStatus(prev.Status)
					if prev.Type == "GENERIC" {
						step.BackgroundStart = prev.BackgroundStart
						if step.BackgroundStart == "" && updatesRunning && BackgroundNotice(prev.Content) != "" {
							step.BackgroundStart = prev.Content
						}
					}
				}
			}
			if step.Seq < last.Seq && (floor < 0 || Steps[floor].Seq != step.Seq) {
				at = floor + 1
				if !metaOnly {
					sum := sha256.Sum256(line)
					rev.Native = fmt.Sprintf("%x", sum[:10])
				}
			} else if step.Seq < last.Seq && (updatesRunning || step.BackgroundStart != "") {
				// An earlier RUNNING step (such as a background tool call) finished after later Steps were logged.
				// Update it in place without treating it as a Branch rewind or discarding later Steps.
				step.Branch = Steps[floor].Branch
				step.Key = Steps[floor].Key
				Steps[floor] = step
				continue
			} else {
				if step.Seq < last.Seq || step.Type != last.Type || step.CreatedAt != last.CreatedAt {
					rev.Branch = Digest(rev.Branch + "\n" + string(line))
					rev.Native = ""
				} else if !metaOnly && !liveStatus(last.Status) && step.Rendered != last.Rendered {
					sum := sha256.Sum256(line)
					rev.Native = fmt.Sprintf("%x", sum[:10])
				}
				for len(Steps) > 0 && Steps[len(Steps)-1].Seq >= step.Seq {
					Steps = Steps[:len(Steps)-1]
				}
				at = len(Steps)
			}
		}
		// Pane item IDs mix in the conversation to isolate pane switches; suffixes survive completions.
		step.Branch = rev.Branch
		if !metaOnly || step.Type == "USER_INPUT" || step.Type == "CHECKPOINT" || (step.Type == "PLANNER_RESPONSE" && slices.ContainsFunc(step.ToolCalls, func(tc *AgyToolCall) bool {
			return tc != nil && strings.TrimPrefix(strings.TrimSpace(tc.Name), "default_api:") == "invoke_subagent"
		})) {
			step.Key = strconv.Itoa(step.Seq) + "@" + Digest(conversation+"\n"+step.CreatedAt+"\n"+rev.Branch)
		}
		Steps = slices.Insert(Steps, at, step)
	}
}

// revision is the fold's Revision for the length bytes it read, whose SHA-256 is hash.
func (f *AgyFold) Revision(Length int, Hash [32]byte) AgyRevision {
	rev := AgyRevision{Length: Length, Hash: Hash, Branch: f.Branch, Native: f.Native, Steps: make([]AgyStepMemo, len(f.Steps))}
	for i, s := range f.Steps {
		rev.Steps[i] = AgyStepMemo{
			Seq:      s.Seq,
			Key:      s.Key,
			Rendered: s.Rendered,
			Running:  liveStatus(s.Status),
		}
	}
	return rev
}

func trimAgySpace(s string) string { return agytext.TrimJSSpace(s) }

func containsFileScheme(s string) bool         { return filelinks.ContainsFileScheme(s) }
func agyImagePath(ref string) string           { return agytext.ImagePath(ref) }
func agyLocalFileURLToPath(dest string) string { return filelinks.LocalFileURLToPath(dest) }

func isAgyInterruptedStep(step AgyStep) bool {
	return promptnotice.InterruptedErrorStep(step.Type, step.Status, step.Error, step.Content)
}

func isAgyCancelledErrorStep(step AgyStep) bool {
	return promptnotice.CancelledErrorStep(step.Type, step.Status)
}

func isAgyCompactCommand(text string) bool { return agytext.IsCompactCommand(text) }

func agyWorkspaceCwd(raw string) string { return agytext.WorkspaceCwd(raw) }

func agySystemMessageMeta(raw string) (ParentID, prompt string) {
	return agytext.SystemMessageMeta(raw)
}

func agyUserText(text string) string {
	return compat.CleanAgyUserText(text)
}

func agyToolOutput(text string) string { return agytext.ToolOutput(text) }

func agyAssistantText(raw string) string { return agytext.AssistantText(raw) }

// Match the opaque, branch-specific native step identities written by the AGY companion.
func (s AgyStep) WakeKey() string {
	index, identity, fallback := "", "", ""
	if s.Index != nil {
		index = strconv.Itoa(*s.Index)
	}
	if s.CreatedAt != "" || s.Branch != "" {
		identity = Digest(s.CreatedAt + "\n" + s.Branch)
	}
	if s.CreatedAt == "" {
		fallback = s.Content
	}
	return Digest(strings.Join([]string{index, s.Type, identity, fallback}, "\n"))
}

func ExportedWork(step AgyStep) bool {
	if step.Type == "GENERIC" || step.Type == "CHECKPOINT" || len(step.ToolCalls) > 0 {
		return true
	}
	return step.Type == "PLANNER_RESPONSE" && strings.TrimSpace(step.Content) != ""
}

func ExplicitInput(step AgyStep) bool {
	return step.Type == "USER_INPUT" && (step.Source == "" || step.Source == "USER_EXPLICIT")
}

func StepIndex(step AgyStep) int {
	if step.Index != nil {
		return *step.Index
	}
	return step.Seq - 1
}

// agyFilterRetriedInputs mirrors the companion's withoutRetriedInputs using persisted automatic-retry markers.
// Without a marker, a repeated prompt is never hidden: deliberate user resends stay visible.
func FilterRetriedInputs(Steps []AgyStep, retries *agyinput.Retries) []AgyStep {
	if retries == nil || len(retries.Markers()) == 0 {
		return Steps
	}
	hidden := map[int]bool{}
	for _, marker := range retries.Markers() {
		inputs, First := 0, false
		for i, step := range Steps {
			if hidden[i] {
				continue
			}
			input := ExplicitInput(step)
			if input {
				inputs++
			}
			if StepIndex(step) <= marker.Base() || inputs < marker.InputCount() {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, step.CreatedAt)
			hasAt := err == nil && !at.IsZero()
			atMs := 0.0
			if hasAt {
				atMs = float64(at.UnixMilli())
				if !agyinput.AtOrAfter(atMs, marker.StartedAt()) || atMs > marker.EndedAt() {
					break
				}
			}
			if input {
				if step.Steered || promptnotice.ComparableText(agyUserText(step.Content)) != marker.Text() {
					break
				}
				if First {
					if hasAt && agyinput.AtOrAfter(atMs, marker.RetriedAt()) {
						hidden[i] = true
					}
					break
				}
				First = true
				continue
			}
			if ExportedWork(step) {
				break
			}
			// As in the companion's withoutRetriedInputs: a non-401 error between the owner and the retried
			// input stays visible; only exported work, an out-of-window step or another explicit input stops the scan.
			if step.Type == "ERROR_MESSAGE" && hasAt && atMs <= marker.RetriedAt() && agyinput.Transient401(step.Error, step.Content) {
				hidden[i] = true
			}
		}
	}
	if len(hidden) == 0 {
		return Steps
	}
	out := make([]AgyStep, 0, len(Steps)-len(hidden))
	for i, step := range Steps {
		if !hidden[i] {
			out = append(out, step)
		}
	}
	return out
}

// agyPrepareInputs applies persisted automatic-retry filtering, then marks steered explicit inputs from the
// companion's .persona-steered-inputs markers, keeping notice ordinals and Turn boundaries aligned.
func PrepareInputs(Steps []AgyStep, steered *agyinput.Steered, retrySets ...*agyinput.Retries) []AgyStep {
	var retries *agyinput.Retries
	if len(retrySets) > 0 {
		retries = retrySets[0]
	}
	Steps = FilterRetriedInputs(Steps, retries)
	out := make([]AgyStep, 0, len(Steps))
	ordinal, changed := 0, false
	for _, step := range Steps {
		if ExplicitInput(step) {
			raw := agyUserText(step.Content)
			ordinal++
			if step.Steered || !isAgyCompactCommand(raw) && steered.Matches(ordinal, promptnotice.ComparableText(raw), step.ClientMsgID) {
				if !step.Steered {
					step.Steered = true
					step.Rendered = step.RenderedHash()
					changed = true
				}
			}
		}
		out = append(out, step)
	}
	if !changed && len(out) == len(Steps) {
		return Steps
	}
	return out
}

func MapHistory(Steps []AgyStep, fallback time.Time, receipts map[string]bool) AgyHistory {
	var history AgyHistory
	if len(Steps) > 0 {
		history.StepHashes = make(map[int][32]byte, len(Steps))
	}
	var pairing agyplan.StepPairing
	if fallback.IsZero() {
		fallback = time.Now()
	}
	fallback = fallback.UTC()
	var delivered, priorWakeKey string
	var matchedWakes []string
	var notified bool
	var pendingNoticeKey string
	var pendingNotice *promptnotice.Notice
	var lastSeq int
	flushPendingNotice := func(Seq int) {
		if pendingNotice == nil {
			return
		}
		if base, ok := history.StepHashes[Seq]; ok {
			history.StepHashes[Seq] = pendingNotice.MixStepHash(base)
		}
		ts := fallback
		if parsed, err := time.Parse(time.RFC3339Nano, pendingNotice.TS()); err == nil && !parsed.IsZero() {
			ts = parsed
		}
		history.Items = append(history.Items, proto.Item{ID: pendingNoticeKey + "#1", Seq: Seq, TS: ts,
			Role: "system", Kind: proto.KindNotice, Text: pendingNotice.Text()})
		pendingNotice = nil
	}
	for _, step := range Steps {
		history.Seq = step.Seq
		history.StepHashes[step.Seq] = step.Rendered
		at, err := time.Parse(time.RFC3339Nano, step.CreatedAt)
		if err != nil || at.IsZero() {
			at = fallback
		}
		add := func(suffix, role, kind, text string) *proto.Item {
			history.Items = append(history.Items, proto.Item{ID: step.Key + "#" + suffix, Seq: step.Seq,
				Role: role, Kind: kind, TS: at, Text: text})
			return &history.Items[len(history.Items)-1]
		}
		addMedia := func(role, toolUseID, clientMsgID string, attached map[string]bool) {
			var entries []json.RawMessage
			if len(step.Media) == 0 || json.Unmarshal(step.Media, &entries) != nil {
				return
			}
			for index, entry := range entries {
				var mediaItem AgyMedia
				if json.Unmarshal(entry, &mediaItem) != nil || !mediaItem.IsImage() || attached[agytext.ImagePath(mediaItem.URI)] {
					continue
				}
				image := add("media"+strconv.Itoa(index), role, proto.KindImage, "")
				image.ToolUseID, image.ClientMsgID = toolUseID, clientMsgID
				image.Image = &proto.Image{Mime: mediaItem.Mime, Lazy: true}
				if history.Media == nil {
					history.Media = make(map[string]AgyMedia)
				}
				history.Media[image.ID] = mediaItem
			}
		}
		// Per the companion projection, a system message starts a new exchange only once work resumes.
		// Block -1 precedes that work at its sequence, even if a watch already passed the notification.
		plannerWork := step.Type == "PLANNER_RESPONSE" && (strings.TrimSpace(step.Content) != "" ||
			strings.TrimSpace(step.Thinking) != "" || len(step.ToolCalls) != 0)
		if plannerWork || step.Type == "GENERIC" || (step.Type == "ERROR_MESSAGE" && !isAgyInterruptedStep(step)) {
			observed := false
			if delivered != "" && len(receipts) > 0 {
				link := priorWakeKey + " " + step.WakeKey()
				if receipts[link] {
					observed = true
					matchedWakes = append(matchedWakes, link)
				}
			}
			if delivered != "" && (notified || observed) {
				history.Items = append(history.Items, proto.Item{ID: delivered + "#-1", Seq: step.Seq, TS: at,
					Role: "system", Kind: proto.KindNotice, Wake: true, Text: transcript.BackgroundTaskUpdate})
			}
			delivered, notified = "", false
			if step.Type == "PLANNER_RESPONSE" && stepIsDone(step.Status) && step.Error == "" && strings.TrimSpace(step.Content) != "" && len(step.ToolCalls) == 0 {
				delivered = step.Key
				if len(receipts) > 0 {
					priorWakeKey = step.WakeKey()
				}
			}
		}
		// A call's result follows its planner step. One that never came (interrupted, dropped) must not stay queued
		// to take the next result, which would shift every later result onto the wrong call.
		pairing.ObserveType(step.Type)
		switch step.Type {
		case "SYSTEM_MESSAGE", "CORTEX_STEP_TYPE_SYSTEM_MESSAGE":
			notified = delivered != ""
		case "USER_INPUT":
			if step.Source == "" || step.Source == "USER_EXPLICIT" {
				rawText := agyUserText(step.Content)
				compact := isAgyCompactCommand(rawText)
				steered := step.Steered && !compact
				if !steered {
					flushPendingNotice(lastSeq)
				}
				delivered, notified = "", false
				if compact {
					add("0", "system", proto.KindNotice, transcript.CompactNotice).ClientMsgID = step.ClientMsgID
					break
				}
				if !steered {
					history.Usage.Turns++
				}
				text := rawText
				if visible := transcript.StripAutomaticPromptContext(text); visible != text {
					text = trimAgySpace(visible)
				}
				if text != "" {
					it := add("0", "user", proto.KindText, text)
					it.ClientMsgID, it.Queued = step.ClientMsgID, steered
				}
				beforeMedia := len(history.Items)
				addMedia("user", "", step.ClientMsgID, agyAttachedImagePaths(text))
				if steered {
					for i := beforeMedia; i < len(history.Items); i++ {
						history.Items[i].Queued = true
					}
				}
				if step.PromptNotice != nil {
					pendingNoticeKey, pendingNotice = step.Key, step.PromptNotice
				}
			}
		case "CHECKPOINT":
			pre := history.Usage.ContextTokens
			if _, stepCtx, _, ok := step.TokenUsage(); ok && stepCtx > 0 {
				pre = stepCtx
			}
			history.Usage.ObserveCheckpoint()
			if summary := strings.TrimSpace(step.Content); summary != "" {
				history.CheckpointSummary = summary
				history.CheckpointSeq = step.Seq
				history.CheckpointSeqLatest = true
			} else {
				history.CheckpointSeqLatest = false
			}
			it := add("0", "system", proto.KindNotice, transcript.CompactedNotice)
			if pre > 0 {
				it.Compact = &proto.Compact{PreTokens: pre}
			}
		case "PLANNER_RESPONSE":
			if failure := promptnotice.PlannerFailure(step.Status, step.Error, step.Content); failure.Kind() != "" {
				if failure.Kind() == promptnotice.FailureError {
					text := failure.Text()
					if !strings.HasPrefix(text, "API Error:") {
						text = "API Error: " + text
					}
					add("0", "assistant", proto.KindText, text)
				}
				break
			}
			stepModel := step.NormalizedModel()
			stepUsage, HasUsage := history.Usage.ObservePlanner(step)
			firstIdx := len(history.Items)
			for _, part := range []struct{ kind, text string }{{proto.KindThinking, step.Thinking}, {proto.KindText, step.Content}} {
				if text := strings.TrimSpace(part.text); text != "" {
					if part.kind == proto.KindText {
						clean, vizRefs := transcript.SplitVisualizations(agyAssistantText(text))
						if clean != "" || len(vizRefs) == 0 {
							it := add(part.kind, "assistant", part.kind, clean)
							it.Model = stepModel
						}
						for k, ref := range vizRefs {
							v := add("viz"+strconv.Itoa(k), "assistant", proto.KindVisualization, "")
							v.Model = stepModel
							v.Visualization = &proto.Visualization{Path: ref.Path, Mode: ref.Mode, Title: ref.Title}
						}
						continue
					}
					it := add(part.kind, "assistant", part.kind, text)
					it.Model = stepModel
				}
			}
			truncatedCalls := slices.Contains(step.TruncatedFields, "tool_calls")
			pairing.StartPlanner(step.Seq, step.Index, len(step.ToolCalls))
			for k, call := range step.ToolCalls {
				if call == nil {
					continue
				}
				name, input := agyToolInput(call.Name, call.Args, truncatedCalls)
				callID := fmt.Sprintf("call_%s_%d", step.Key, k)
				it := add("tool"+strconv.Itoa(k), "assistant", proto.KindToolUse, "")
				it.Model = stepModel
				it.ToolName, it.ToolInput, it.ToolUseID = name, input, callID
				pairing.Record(k, callID, call.Name, call.Args, at)
			}
			if HasUsage && len(history.Items) > firstIdx {
				history.Items[firstIdx].Usage = []proto.TokenUsage{stepUsage}
			}
		case "GENERIC":
			text := agyToolOutput(step.Content)
			if step.Error != "" {
				text = step.Error
			}
			callID, planSnap := pairing.Resolve(step.Seq, step.Index, "call_"+step.Key+"_0", step.Error, step.Status, text, at)
			it := add("0", "user", proto.KindToolResult, text)
			it.ToolUseID, it.IsError, it.PlanSnapshot = callID, step.Error != "" || stepStatus(step.Status) == "ERROR", planSnap
			if step.Error == "" && (slices.Contains(step.TruncatedFields, "content") || transcript.IsAntigravityExternalOutputNotice(text)) {
				if history.Outputs == nil {
					history.Outputs = make(map[string]int)
				}
				history.Outputs[it.ID] = step.Seq - 1
			}
			addMedia("assistant", callID, "", nil)
		case "ERROR_MESSAGE":
			if isAgyInterruptedStep(step) {
				break
			}
			text := step.Error
			if text == "" {
				text = step.Content
			}
			if text == "" {
				text = "Error"
			}
			if !strings.HasPrefix(text, "API Error:") {
				text = "API Error: " + text
			}
			add("0", "assistant", proto.KindText, text)
		}
		lastSeq = step.Seq
	}
	flushPendingNotice(lastSeq)
	history.Usage.Plan = pairing.Plan()
	if len(matchedWakes) > 0 {
		history.ObservedWakeRevision = Digest(strings.Join(matchedWakes, "\n"))
	}
	return history
}

func agyAttachedImagePaths(text string) map[string]bool { return agytext.AttachedImagePaths(text) }

func agyTool(name string, raw json.RawMessage) (string, json.RawMessage) {
	return agyinput.ToolInput(name, raw, false)
}

func agyToolInput(name string, raw json.RawMessage, truncated bool) (string, json.RawMessage) {
	return agyinput.ToolInput(name, raw, truncated)
}
