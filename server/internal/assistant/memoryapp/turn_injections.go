package memoryapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	sessionMethodItems = "session.items"
	sessionMethodItem  = "session.item"
)

var turnMemoryLeadingXML = lazyre.New(`(?s)^\s*(?:<persona-context\b[^>]*>.*?</persona-context>\s*)+`)

// TurnMemoryStore persists and lists per-turn injected reference memories.
type TurnMemoryStore interface {
	UpsertTurnMemoryInjection(ctx context.Context, rec proto.TurnMemoryRecord) error
	ListTurnMemoryInjections(ctx context.Context, conversationID string, limit int) ([]proto.TurnMemoryRecord, error)
}

// ClassifyInjectionSource maps a delivered memory entry onto a closed UI source label.
func ClassifyInjectionSource(e Entry) proto.MemoryInjectionSource {
	src := strings.ToLower(strings.TrimSpace(e.source))
	if e.workerShared {
		return proto.MemoryInjectionSourceProjectShared
	}
	if src != "" && src != "archive" && src != "local" && src != "kb" && src != "local_kb" {
		return proto.MemoryInjectionSourceExtension
	}
	return proto.MemoryInjectionSourceLocalKB
}

// MainFactsWithInjections renders policy-selected facts for the model prompt and
// returns matching summary-free TurnMemoryInjection records carrying only closed
// source labels (never content summaries, raw text, match terms, scores, or paths).
// Both hold the same entries, without a count or size limit of their own.
// An optional callback receives the closed reason when nothing survives; it
// never receives entry text or source ids.
func MainFactsWithInjections(entries []Entry, lang string, dedup *memrecall.TurnDedup, norm func(string) string, note ...func(reason string)) (string, []proto.AssistantEntry, []proto.TurnMemoryInjection) {
	d := prompts.StandingMemory{Language: lang}
	var sent []proto.AssistantEntry
	var injected []proto.TurnMemoryInjection
	for _, e := range entries {
		id, key := ExtensionEntryIDPrefix+e.ID(), norm(e.record.Text)
		if key == "" || dedup.Has(id, key) {
			continue
		}
		d.Entries = append(d.Entries, prompts.MemoryEntry{Text: FactLine(e.PromptText(lang))})
		dedup.Add(id, key)
		sent = append(sent, proto.AssistantEntry{ID: proto.AssistantEntryID(id), MemoryExtension: e.source})
		injected = append(injected, proto.TurnMemoryInjection{Source: ClassifyInjectionSource(e)})
	}
	section := ""
	if len(d.Entries) > 0 {
		section = prompts.RenderReferenceFacts(d)
	}
	if len(injected) == 0 && len(entries) > 0 && len(note) > 0 {
		note[0]("already_injected")
	}
	return section, sent, injected
}

func normalizeInjectionSource(src proto.MemoryInjectionSource) proto.MemoryInjectionSource {
	switch strings.ToLower(strings.TrimSpace(string(src))) {
	case "", string(proto.MemoryInjectionSourceLocalKB), "archive", "local", "kb":
		return proto.MemoryInjectionSourceLocalKB
	case string(proto.MemoryInjectionSourceProjectShared):
		return proto.MemoryInjectionSourceProjectShared
	default:
		return proto.MemoryInjectionSourceExtension
	}
}

func sanitizeRecordTurnMemoryInjections(items proto.TurnMemoryInjections) proto.TurnMemoryInjections {
	if len(items) == 0 {
		return nil
	}
	out := make(proto.TurnMemoryInjections, 0, len(items))
	for _, it := range items {
		out = append(out, proto.TurnMemoryInjection{Source: normalizeInjectionSource(it.Source)})
	}
	return out
}

// TurnQueryHash produces a deterministic normalized digest of a user's turn text
// so historical transcripts from older nodes (without client_msg_id) can still match
// their recorded turn memory injections without persisting raw user text.
func TurnQueryHash(query string) string {
	cleaned := turnMemoryLeadingXML.ReplaceAllString(query, "")
	cleaned = strings.Join(strings.Fields(strings.TrimSpace(cleaned)), " ")
	if cleaned == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(cleaned))
	return hex.EncodeToString(sum[:16])
}

// RecordTurnMemoryInjection persists summary-free turn injection metadata when a
// backing TurnMemoryStore is present. Content summaries, raw text, match terms,
// scores, and private paths are always stripped before persistence.
func RecordTurnMemoryInjection(ctx context.Context, store any, conversationID, machineID, sessionID string, clientMsgID wireids.ClientMsgID, query string, items proto.TurnMemoryInjections, logf func(string, ...any)) {
	clean := sanitizeRecordTurnMemoryInjections(items)
	if len(clean) == 0 || conversationID == "" {
		return
	}
	st, ok := store.(TurnMemoryStore)
	if !ok || st == nil {
		return
	}
	rec := proto.TurnMemoryRecord{
		ConversationID: wireids.ConversationID(conversationID),
		MachineID:      wireids.MachineID(machineID),
		SessionID:      wireids.SessionID(sessionID),
		ClientMsgID:    wireids.ClientMsgID(strings.TrimSpace(clientMsgID.String())),
		QueryHash:      TurnQueryHash(query),
		DeliveredAt:    time.Now().UTC(),
		Items:          clean,
	}
	if err := st.UpsertTurnMemoryInjection(ctx, rec); err != nil && logf != nil {
		logf("memory: record turn injections: %v", err)
	}
}

type sessionItemsReq struct {
	SessionID  string `json:"session_id"`
	UserInputs bool   `json:"user_inputs"`
	Strict     bool   `json:"strict"`
	StrictRead bool   `json:"strict_read"`
}

// SessionItemsID extracts session_id from a session.items request payload.
func SessionItemsID(reqRaw json.RawMessage) string {
	var p sessionItemsReq
	if json.Unmarshal(reqRaw, &p) != nil {
		return ""
	}
	return p.SessionID
}

// IsSessionReadMethod reports whether method returns transcript items that must
// pass through turn-memory stripping and projection before leaving the manager.
func IsSessionReadMethod(method string) bool {
	switch method {
	case sessionMethodItems, sessionMethodItem, proto.MethodSessionItemsWindow:
		return true
	default:
		return false
	}
}

// ProjectSessionReadTurnMemory strips any upstream-attached turn memory capsules
// from session.items, session.items_window, and session.item responses (including
// archived-item and direct-node fallbacks). Disabling memory_turn_display never
// bypasses stripping. store and resolveConversation stay in the exported signature
// for its callers; the historical persisted-record lookup they supported was removed.
func ProjectSessionReadTurnMemory(ctx context.Context, store any, enabled func(context.Context) bool, resolveConversation func(context.Context, string) string, method string, reqRaw, respRaw json.RawMessage) json.RawMessage {
	if len(respRaw) == 0 || !IsSessionReadMethod(method) {
		return respRaw
	}
	on := enabled != nil && enabled(ctx)
	var req sessionItemsReq
	_ = json.Unmarshal(reqRaw, &req)
	strict := req.Strict || req.StrictRead
	if method == sessionMethodItem {
		return overlaySingleTurnMemoryItem(on && !strict, respRaw)
	}
	return overlayTurnMemoryList(on && !req.UserInputs && !strict, respRaw)
}

func stripItemsListMemoryInjections(respRaw json.RawMessage) (map[string]json.RawMessage, []json.RawMessage, bool, bool) {
	var doc map[string]json.RawMessage
	if json.Unmarshal(respRaw, &doc) != nil || doc == nil {
		return nil, nil, false, false
	}
	turnOriginStripped := false
	if originRaw, ok := doc["turn_origin"]; ok && len(originRaw) > 0 {
		if strippedOrigin, changed := proto.StripTurnOriginMemoryInjectionsJSON(originRaw); changed {
			doc["turn_origin"] = strippedOrigin
			turnOriginStripped = true
		}
	}
	rawItems, ok := doc["items"]
	if !ok || len(rawItems) == 0 {
		return doc, nil, false, turnOriginStripped
	}
	var rawList []json.RawMessage
	if json.Unmarshal(rawItems, &rawList) != nil || len(rawList) == 0 {
		return doc, nil, false, turnOriginStripped
	}
	itemsStripped := false
	for i, elem := range rawList {
		if encoded, changed := proto.StripItemMemoryInjectionsJSON(elem); changed {
			rawList[i] = encoded
			itemsStripped = true
		}
	}
	return doc, rawList, itemsStripped, turnOriginStripped
}

func overlaySingleTurnMemoryItem(stripUnconditionally bool, respRaw json.RawMessage) json.RawMessage {
	if !stripUnconditionally && !proto.HasEncodedMemoryInjectionsKey(respRaw) {
		return respRaw
	}
	strippedRaw, _ := proto.StripItemMemoryInjectionsJSON(respRaw)
	return strippedRaw
}

func overlayTurnMemoryList(stripUnconditionally bool, respRaw json.RawMessage) json.RawMessage {
	if !stripUnconditionally && !proto.HasEncodedMemoryInjectionsKey(respRaw) {
		return respRaw
	}
	doc, rawList, itemsStripped, turnOriginStripped := stripItemsListMemoryInjections(respRaw)
	if doc == nil {
		return respRaw
	}
	finish := func(itemsChanged bool) json.RawMessage {
		if !itemsChanged && !turnOriginStripped {
			return respRaw
		}
		if itemsChanged {
			encodedItems, err := json.Marshal(rawList)
			if err != nil {
				return respRaw
			}
			doc["items"] = encodedItems
		}
		out, err := json.Marshal(doc)
		if err != nil {
			return respRaw
		}
		return out
	}
	return finish(itemsStripped)
}
