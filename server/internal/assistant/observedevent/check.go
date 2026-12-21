// Package observedevent validates the untrusted fields of an extension's assistant.event before the assistant root
// admits one to a conversation. It has no Service, store or transport dependency; the root maps a returned message
// to its RPC invalid-params error.
//
//persona:layer library
package observedevent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The most characters of each field (the schema says the same: schema/extension/assistant.schema.json).
const (
	KeyMost          = 128
	TitleMost        = 200
	BodyMost         = 4000
	ActionMost       = 500
	StateMost        = 64
	ConversationMost = 128
)

// ConversationPattern validates an optional target conversation_id (no whitespace or control characters).
var ConversationPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`)

// Checked is an event whose fields are within their limits, trimmed, with severity and replacement filled in.
type Checked struct {
	assistantwire.AssistantEventParams
	ReplaceQueued bool
}

// Check parses and validates one assistant.event params object. The returned error text has no method prefix; the
// caller adds its own RPC method when building the invalid-params result.
func Check(raw json.RawMessage) (Checked, error) {
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	var p assistantwire.AssistantEventParams
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return Checked{}, err
	}
	bad := func(msg string) (Checked, error) { return Checked{}, fmt.Errorf("%s", msg) }
	p.Key, p.Title = strings.TrimSpace(p.Key), strings.TrimSpace(p.Title)
	p.Body, p.ActionHint = strings.TrimSpace(p.Body), strings.TrimSpace(p.ActionHint)
	p.State = assistantwire.AssistantEventState(strings.TrimSpace(string(p.State)))
	rawConv := string(p.ConversationID)
	trimmedConv := strings.TrimSpace(rawConv)
	if rawConv != "" && trimmedConv == "" {
		return bad("conversation_id must not be blank")
	}
	p.ConversationID = assistantwire.AssistantConversationID(trimmedConv)
	for _, f := range []struct {
		name  string
		value string
		most  int
		need  bool
	}{
		{"key", p.Key, KeyMost, true}, {"title", p.Title, TitleMost, true}, {"body", p.Body, BodyMost, false},
		{"action_hint", p.ActionHint, ActionMost, false}, {"state", string(p.State), StateMost, false},
		{"conversation_id", string(p.ConversationID), ConversationMost, false},
	} {
		if f.need && f.value == "" {
			return bad(f.name + " is required")
		}
		if n := utf8.RuneCountInString(f.value); n > f.most {
			return bad(f.name + " is longer than " + strconv.Itoa(f.most) + " characters")
		}
	}
	if p.ConversationID != "" && !ConversationPattern.MatchString(string(p.ConversationID)) {
		return bad("conversation_id has invalid characters")
	}
	switch p.Severity {
	case "":
		p.Severity = assistantwire.EventSeverityInfo
	case assistantwire.EventSeverityInfo, assistantwire.EventSeverityWarning, assistantwire.EventSeverityCritical:
	default:
		return bad("severity must be info, warning or critical")
	}
	return Checked{AssistantEventParams: p, ReplaceQueued: p.Replace.Replaces()}, nil
}
