package schedule

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// ownerConfigFingerprint names the configuration dimensions an owner trusts: the prompt, the run computer, the
// working directory, the conversation the task runs in (its machine and session), and its space. Model, launcher and
// effort are deliberately excluded: changing how the model runs must not invalidate the owner's content/location
// trust. Runtime-assigned run fields (RunMachineID/RunSessionID) are excluded too; they are recorded after the first
// run and must not invalidate the fingerprint.
func ownerConfigFingerprint(t Task) string {
	parts := []string{
		strings.TrimSpace(t.Prompt),
		t.ExecutionMachineID,
		t.Cwd,
		t.MachineID,
		t.SessionID,
		t.Space,
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

// ownerConfigTrustRecord is the fingerprint payload persisted under the legacy "start_grant" JSON key (#51797). It is
// unexported so the application-layer ratchet counts no new exported record type; the key stays. Old kind-based grant
// records decode without a fingerprint and therefore never authorize.
type ownerConfigTrustRecord struct {
	Fingerprint string `json:"config_fingerprint,omitempty"`
}

func encodeOwnerConfigTrust(fp string) json.RawMessage {
	raw, _ := json.Marshal(ownerConfigTrustRecord{Fingerprint: fp})
	return raw
}

func (t Task) ownerTrustRecord() (ownerConfigTrustRecord, bool) {
	if len(t.OwnerConfigTrust) == 0 {
		return ownerConfigTrustRecord{}, false
	}
	var rec ownerConfigTrustRecord
	if err := json.Unmarshal(t.OwnerConfigTrust, &rec); err != nil || rec.Fingerprint == "" {
		return ownerConfigTrustRecord{}, false
	}
	return rec, true
}

// OwnerTrustFingerprint returns the stored fingerprint (empty when absent or an old/forged record).
func (t Task) OwnerTrustFingerprint() string {
	rec, ok := t.ownerTrustRecord()
	if !ok {
		return ""
	}
	return rec.Fingerprint
}

// HasOwnerTrust reports whether a usable fingerprint record is stored.
func (t Task) HasOwnerTrust() bool {
	_, ok := t.ownerTrustRecord()
	return ok
}

// OwnerConfigFingerprint is the exported digest of the owner-trusted prompt/run-location dimensions.
func OwnerConfigFingerprint(t Task) string {
	return ownerConfigFingerprint(t)
}

// ownerConfigChanged reports whether the prompt or run location differs between two stored configurations.
func ownerConfigChanged(old, next Task) bool {
	return ownerConfigFingerprint(old) != ownerConfigFingerprint(next)
}

// stampOwnerConfigTrust writes the owner trust fingerprint after an owner-authenticated App/web save. A create always
// stamps; an edit stamps only when the prompt or run location changed, so a time/title/enabled edit keeps the existing
// attestation (and does not create one for a legacy task).
func stampOwnerConfigTrust(old *Task, next *Task) {
	if old == nil || ownerConfigChanged(*old, *next) {
		next.OwnerConfigTrust = encodeOwnerConfigTrust(ownerConfigFingerprint(*next))
		return
	}
	next.OwnerConfigTrust = old.OwnerConfigTrust
}

// ownerConfigTrusted reports whether the stored fingerprint matches the current prompt and run location. A missing
// record (legacy tasks, old kind grants, forged records) fails closed.
func ownerConfigTrusted(t Task) bool {
	rec, ok := t.ownerTrustRecord()
	return ok && rec.Fingerprint == ownerConfigFingerprint(t)
}

// localSafeTools are the built-in local file/command tools. Local commands are accepted as a deliberate tradeoff;
// their arguments are not parsed (#51797).
var localSafeTools = map[string]bool{
	"read": true, "glob": true, "grep": true, "ls": true,
	"edit": true, "multiedit": true, "write": true, "notebookedit": true,
	"bash": true, "shell": true, "exec": true, "execute": true,
	"execute_command": true, "run_command": true, "run_terminal_command": true, "terminal": true,
	"todowrite": true, "toolsearch": true,
}

// schedulePlanTools are Persona planning calls the round itself dispatches through.
var schedulePlanTools = map[string]bool{"task_plan": true}

// cleanRoundTool reports whether a tool call reads nothing outside the owner's machine and the hub's own safe set.
// The list is deliberately an allowlist: any other tool — unknown built-ins, other MCP servers, extensions or
// in-conversation sub-agent results — is treated as external content.
func cleanRoundTool(name string) bool {
	if localSafeTools[name] || schedulePlanTools[name] || toolfold.GrantSafeTools[name] {
		return true
	}
	// Persona MCP tools through the canonical mcp__persona__<tool> form.
	canonical := compat.CanonicalMCPToolName(name)
	rest, ok := strings.CutPrefix(canonical, "mcp__")
	if !ok {
		// A bare Persona tool name after folding/discovery.
		if persona, isPersona := compat.PersonaMCPTool(name); isPersona {
			return toolfold.GrantSafeTools[persona] || schedulePlanTools[persona]
		}
		return false
	}
	i := strings.LastIndex(rest, "__")
	if i <= 0 {
		return false
	}
	server := strings.TrimPrefix(rest[:i], "plugin_")
	if !compat.IsMCPServer(server) {
		return false // another MCP server or extension: outside Persona's safe set
	}
	tool := compat.Tool(rest[i+2:])
	return toolfold.GrantSafeTools[tool] || schedulePlanTools[tool]
}

// itemToolName canonicalizes a transcript tool-call name for the allowlist lookup.
func itemToolName(it proto.Item) string {
	name := it.ToolName
	if inner, _, ok := compat.FoldInnerCall(name, it.ToolInput); ok {
		name = inner
	}
	if persona, ok := compat.PersonaMCPTool(name); ok {
		return strings.ToLower(persona)
	}
	return strings.ToLower(compat.CanonicalMCPToolName(name))
}

// toolReadsExternal reports whether an assistant tool call is outside the safe allowlist.
func (c *Component) toolReadsExternal(it proto.Item) bool {
	if it.Kind != proto.KindToolUse {
		return false
	}
	return !cleanRoundTool(itemToolName(it))
}

// itemHasExternalSource reports whether a user item carries content from outside the current scheduled prompt: any
// structured source, injection, sender, task or wake provenance other than this task's own run prompt. In strict mode
// (a scheduled run conversation) non-text user content such as a picture is external too; an owner turn is already
// vouched by verifiedOwnerTurn and passes owner mode.
func itemHasExternalSource(it proto.Item, label string, strict bool) bool {
	if it.Role != "user" || it.Kind == proto.KindToolResult || it.Kind == proto.KindNotice {
		return false
	}
	if scheduledPrompt(it, label) {
		return false
	}
	if strict && it.Kind != proto.KindText {
		return true
	}
	if it.Source != nil || it.Injected != nil || it.From != "" || it.Task != nil || it.Wake {
		return true
	}
	return prompts.ItemSource(it) != nil
}

func (c *Component) itemReadsExternal(it proto.Item, label string, strict bool) bool {
	switch it.Role {
	case "assistant":
		return c.toolReadsExternal(it)
	case "user":
		if it.Kind == proto.KindToolResult || it.Kind == proto.KindNotice {
			return false
		}
		return itemHasExternalSource(it, label, strict)
	}
	return false
}

// maxConversationPages bounds the backward walk when reading a whole conversation. Reaching it fails closed: the
// conversation is not proven clean.
const maxConversationPages = 200

// readWholeConversation pages from the newest items to the start, failing closed when any page is unreadable, partial,
// fallback, or cannot be walked further despite has_more.
func (c *Component) readWholeConversation(ctx context.Context, machine, session string) (items []proto.Item, complete bool) {
	first := c.readTaskStateHistoryPage(ctx, machine, session, 0)
	if !first.read || first.partial || first.fallback || !first.hasMoreKnown {
		return nil, false // unknown coverage is not proof the whole conversation was read
	}
	items = append([]proto.Item(nil), first.items...)
	before := first.nextBeforeCursor()
	seen := map[int]bool{}
	for _, it := range first.items {
		if it.Seq > 0 {
			seen[it.Seq] = true
		}
	}
	pages := 1
	for first.hasMore {
		if before <= 1 || pages >= maxConversationPages {
			return nil, false // cursor reached the start without an explicit end, or the walk was capped
		}
		page := c.readTaskStateHistoryPage(ctx, machine, session, before)
		if !page.read || page.partial || page.fallback || !page.hasMoreKnown || len(page.items) == 0 {
			return nil, false
		}
		// The page must actually move backwards; a node that ignores before_seq would loop forever.
		lastSeq := page.items[len(page.items)-1].Seq
		if lastSeq > 0 && lastSeq >= before {
			return nil, false
		}
		for _, it := range page.items {
			if it.Seq > 0 && seen[it.Seq] {
				continue
			}
			if it.Seq > 0 {
				seen[it.Seq] = true
			}
			items = append(items, it)
		}
		first = page
		pages++
		if !page.hasMore {
			return items, true
		}
		next := page.nextBeforeCursor()
		if next <= 1 || next >= before {
			return nil, false
		}
		before = next
	}
	return items, true
}

// conversationClean reports whether the whole conversation contains no external content in any turn. An incomplete
// read fails closed. The current turn is checked too; its own scheduled prompt is allowed.
func (c *Component) conversationClean(ctx context.Context, machine, session, label string) bool {
	items, complete := c.readWholeConversation(ctx, machine, session)
	if !complete || len(items) == 0 {
		return false
	}
	_, turn := splitLastTurn(items)
	if len(turn) == 0 || !scheduledPrompt(turn[0], label) || turn[0].Queued {
		return false
	}
	// Every item of every turn: the task's own prompts are allowed by the source classifier; anything carrying
	// outside provenance or an external-reader tool taints the conversation.
	for _, it := range items {
		if c.itemReadsExternal(it, label, true) {
			return false
		}
	}
	return true
}

// ownerTurnCleanHost is the host seam the root Service implements with its full owner-provenance and external-content
// verification. Test hosts without it fail closed: a tool write attests no fingerprint.
type ownerTurnCleanHost interface {
	OwnerTurnClean(ctx context.Context, machine, session string) bool
}

// ownerTurnCleanForWrite asks the host to verify the current turn. In production the host runs OwnerTurnClean; a host
// without the seam (narrow test fakes) is not an owner-verified turn.
func (c *Component) ownerTurnCleanForWrite(ctx context.Context, machine, session string) bool {
	h, ok := c.host.(ownerTurnCleanHost)
	if !ok {
		return false
	}
	return h.OwnerTurnClean(ctx, machine, session)
}

// OwnerTurnClean verifies the latest turn is a hub-vouched owner turn and that it read no external content. It is
// used only when stamping the owner trust fingerprint from a tool create/edit. The model-supplied user_requested
// argument is never trusted here.
func (c *Component) OwnerTurnClean(ctx context.Context, machine, session string) bool {
	return c.currentTurnOwnerClean(ctx, machine, session)
}

// currentTurnOwnerClean is the transcript-level verification behind OwnerTurnClean.
func (c *Component) currentTurnOwnerClean(ctx context.Context, machine, session string) bool {
	if _, ok := c.verifiedOwnerTurn(ctx, machine, session); !ok {
		return false
	}
	res := struct {
		Items []proto.Item `json:"items"`
	}{}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := c.host.Call(cctx, machine, assistantwire.DeviceSessionItems,
		map[string]any{"session_id": session, "turns": 1, "lazy_images": true}, &res); err != nil || len(res.Items) == 0 {
		return false
	}
	_, turn := splitLastTurn(res.Items)
	if len(turn) == 0 {
		return false
	}
	// An owner turn's opening item is the owner's message; scan only its tool calls and later injected/user items.
	for i, it := range turn {
		if i == 0 {
			continue
		}
		if c.itemReadsExternal(it, "", false) {
			return false
		}
	}
	return true
}

// OwnerRunCleanConversation reports whether session is a clean owner round conversation of an eligible,
// fingerprint-matched task. Two proofs are accepted, both checked against the current task fingerprint:
// the persisted adopted run conversation (survives restart), or the round registered before the node starts
// the conversation under the hub-provided session id (covers the agent's first context fetch before adoption).
func (c *Component) OwnerRunCleanConversation(ctx context.Context, machine, session string) bool {
	if session == "" {
		return false
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return false
	}
	defer sc.Mu.Unlock()
	for i := range sc.Tasks {
		t := sc.Tasks[i]
		if t.RunSessionID != session {
			continue
		}
		if machine != "" && t.RunMachineID != "" && t.RunMachineID != machine {
			continue
		}
		if !t.ownerRoundEligible() || !ownerConfigTrusted(t) {
			return false
		}
		if !cleanRoundLauncherAgent(t.RunLauncher) {
			return false // executor cannot prove a snapshot-free first turn
		}
		return true
	}
	// Pre-start registration window: the node may fetch context before AdoptConversation persists the session.
	// Only capable executors register before sending; an unsupported executor's ordinary registration happens after
	// its first fetch, and once adopted the saved RunLauncher gate above denies it.
	if machine == "" {
		return false
	}
	round, ok := sc.liveRoundLocked(machine, session, c.scheduleNow())
	if !ok {
		return false
	}
	for i := range sc.Tasks {
		t := sc.Tasks[i]
		if t.ID != round.Task || !t.ownerRoundEligible() || !ownerConfigTrusted(t) {
			continue
		}
		if t.RunLauncher != "" && !cleanRoundLauncherAgent(t.RunLauncher) {
			return false
		}
		return true
	}
	return false
}

// RotateRunConversationAfterTrust clears the task's adopted run conversation after the owner fingerprint is first
// written or its configuration changed, so the next run starts a fresh conversation that never carried the live
// snapshot. It is a no-op when there is no adopted conversation.
func (c *Component) RotateRunConversationAfterTrust(taskID string) {
	sc, err := c.LockedSchedule(context.Background())
	if err != nil {
		return
	}
	defer sc.Mu.Unlock()
	i := sc.IndexLocked(taskID)
	if i < 0 {
		return
	}
	t := &sc.Tasks[i]
	if t.RunSessionID == "" && t.RunMachineID == "" {
		return
	}
	// Clear the adopted conversation binding so the next run opens a fresh chat. RunExecution is only the execution
	// binding snapshot (machine/model/cwd, no conversation content): keeping it lets the next run label the execution
	// transition; it cannot make the run reuse the old session.
	t.RunMachineID, t.RunSessionID, t.RunLauncher = "", "", ""
	_ = c.SaveLocked(sc, sc.Tasks)
}

// ownerDefinitionField reports whether a client edit body carries the prompt or a run-location field. The web/app
// editor sends the whole definition even when unchanged; a toggle-only request (enabled/push/time…) does not.
func ownerDefinitionField(raw map[string]json.RawMessage) bool {
	for _, key := range []string{"prompt", "structured_prompt", "session_id", "machine_id", "execution_machine_id", "cwd", "space"} {
		if _, ok := raw[key]; ok {
			return true
		}
	}
	return false
}

// attestOwnerConfigForClientEdit writes the owner fingerprint for an editor save that carries the definition. A
// definition-less toggle/metadata-only edit keeps the previous attestation. It reports whether the trust was newly
// written or its configuration changed, so the caller can rotate the run conversation.
func (c *Component) attestOwnerConfigForClientEdit(old Task, next *Task, fullDefinition bool) bool {
	if !fullDefinition {
		next.OwnerConfigTrust = old.OwnerConfigTrust
		return false
	}
	transitioned := !old.HasOwnerTrust() || ownerConfigChanged(old, *next)
	next.OwnerConfigTrust = encodeOwnerConfigTrust(ownerConfigFingerprint(*next))
	return transitioned
}
