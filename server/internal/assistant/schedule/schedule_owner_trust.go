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

// ClearOwnerTrust drops the stored record (test fixtures for legacy tasks).
func (t *Task) ClearOwnerTrust() { t.OwnerConfigTrust = nil }

// WithOwnerConfigTrust returns the task with its owner config fingerprint attached, for test fixtures that stand in
// for an owner App/web save.
func (t Task) WithOwnerConfigTrust() Task {
	t.OwnerConfigTrust = encodeOwnerConfigTrust(ownerConfigFingerprint(t))
	return t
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

// externalDataToolHost is the host seam for extension tools that declare external_data (exttools.TaintsTurn). The
// schedule component only sees the narrow predicate; test hosts without it classify no extension tools.
type externalDataToolHost interface {
	ExternalDataTool(name string) bool
}

// externalReaderTools are the built-in tools that read content written outside Persona's own state: web pages and
// search, mail, the Inbox, chats and messages, other agents/conversations, code hosts and meeting recordings. Reading
// local files (Read/Glob/Grep/LS), running local shell commands (Bash and friends) and editing local files is not
// external content (#51797 rework).
var externalReaderTools = map[string]bool{
	// Web and browser.
	"webfetch": true, "websearch": true, "web_extract": true, "search_web": true,
	"browser_run": true, "browser_look": true, "browser_fetch_download": true,
	// Mail.
	"mail_read": true, "mail_search": true, "mail_mailboxes": true, "mail_accounts": true,
	// Inbox.
	"inbox_list": true, "inbox_get": true, "inbox_folders": true, "inbox_replay": true,
	"inbox_suggest": true, "inbox_draft": true,
	// Chat, messages and other conversations/agents.
	"conversation_read": true, "conversations_list": true, "conversation_new": true,
	"lark_messages": true, "lark_chats": true, "lark_search": true, "lark_image": true,
	"larkcli_messages": true, "larkcli_chats": true, "larkcli_search": true,
	"imessage_read": true, "imessage_search": true, "imessage_chats": true, "imessage_inbox_things": true,
	"a2a_read": true, "a2a_get": true, "a2a_sessions": true,
	"agent_read": true,
	// Third-party code hosts, connectors and external sources.
	"github_read": true, "github_search": true, "github_diff": true, "github_checks": true,
	"connector_inbox_things": true, "external_sources_read": true,
	"orca_bot_read": true, "orca_bot_list": true,
	// Meeting recordings and notes.
	"meeting_read_doc": true, "meeting_lines": true, "meeting_artifacts": true, "meeting_earlier": true,
}

// itemToolName canonicalizes a transcript tool-call name to the bare Persona/tool name used by the tables above.
func itemToolName(it proto.Item) string {
	name := it.ToolName
	if inner, _, ok := compat.FoldInnerCall(name, it.ToolInput); ok {
		name = inner
	}
	if persona, ok := compat.PersonaMCPTool(name); ok {
		name = persona
	}
	name = compat.CanonicalMCPToolName(name)
	name = strings.ToLower(name)
	if i := strings.LastIndex(name, "__"); strings.HasPrefix(name, "mcp__") && i > 0 {
		name = name[i+2:]
	}
	return name
}

// toolReadsExternal reports whether an assistant tool call read outside Persona. Extension tools declaring
// external_data are classified by the host registry; unknown built-in tools are not assumed external here: the
// documented built-in table above is the catalog and local tools stay allowed.
func (c *Component) toolReadsExternal(it proto.Item) bool {
	if it.Kind != proto.KindToolUse {
		return false
	}
	name := itemToolName(it)
	if externalReaderTools[name] {
		return true
	}
	if h, ok := c.host.(externalDataToolHost); ok && h.ExternalDataTool(it.ToolName) {
		return true
	}
	return false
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
