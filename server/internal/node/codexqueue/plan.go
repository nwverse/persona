package codexqueue

import "encoding/json"

type entryInput struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// Entry is one entry of a Codex app-server thread's persistent queue (`thread/queue/list`).
type Entry struct {
	id                  string
	clientUserMessageID string
	clientID            string
	input               []entryInput
}

// NewTextEntry builds a text-only queue entry.
func NewTextEntry(id, text string) Entry {
	return Entry{
		id:    id,
		input: []entryInput{{Type: "text", Text: text}},
	}
}

// UnmarshalJSON decodes a `thread/queue/list` JSON item into Entry.
func (e *Entry) UnmarshalJSON(data []byte) error {
	var raw struct {
		ID                  string       `json:"id"`
		ClientUserMessageID string       `json:"clientUserMessageId"`
		ClientID            string       `json:"client_id"`
		Input               []entryInput `json:"input"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	e.id = raw.ID
	e.clientUserMessageID = raw.ClientUserMessageID
	e.clientID = raw.ClientID
	e.input = raw.Input
	return nil
}

// ID returns the persistent queuedSubmissionId.
func (e Entry) ID() string {
	return e.id
}

// ClientMsgID returns the trimmed Persona client message id carried by the entry, if any.
func (e Entry) ClientMsgID() string {
	return FirstTrimmedNonEmpty(e.clientUserMessageID, e.clientID)
}

// Text concatenates the entry's text input items separated by newlines.
func (e Entry) Text() string {
	out := ""
	for _, in := range e.input {
		if in.Type == "text" && in.Text != "" {
			if out != "" {
				out += "\n"
			}
			out += in.Text
		}
	}
	return out
}

// TextOnly reports whether the entry contains at least one input and only text items.
func (e Entry) TextOnly() bool {
	if len(e.input) == 0 {
		return false
	}
	for _, in := range e.input {
		if in.Type != "text" {
			return false
		}
	}
	return true
}

// PlanSendNow decides which persistent Codex queue entry a Send-now for want (the first message
// Persona shows as queued) must steer into the running turn. Returns the matched index, or an
// RPC refusal code and human-readable message when Send-now cannot safely proceed.
func PlanSendNow(want string, count int, at func(i int) (id, text string, textOnly bool)) (index int, code, msg string) {
	if want == "" {
		return -1, "nothing_queued", "Nothing is queued for the Codex conversation any more."
	}
	if count == 0 {
		return -1, "send_now_unsupported", "This Codex surface keeps its queue in the terminal, so Persona cannot send it now without risking a duplicate."
	}
	var matches []int
	for i := 0; i < count; i++ {
		id, text, textOnly := at(i)
		if id == "" {
			continue
		}
		if TextMatches(want, text) {
			if !textOnly {
				return -1, "send_now_unsupported", "The queued Codex entry carries an attachment or non-text input, so Persona cannot safely send only its text and remove it."
			}
			matches = append(matches, i)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], "", ""
	case 0:
		return -1, "send_now_unrecognized", "The queued Codex message is not in its app-server queue, so it cannot be sent safely."
	default:
		return -1, "send_now_unrecognized", "Several identical Codex messages are queued; Persona cannot tell which one to send now."
	}
}

// TextMatches compares projected queue text (parsed from screen or transcript) with stored
// app-server text. Codex prefixes terminal rows with "↳ " and projection may truncate long lines.
func TextMatches(projected, stored string) bool {
	p := NormalizeText(projected)
	s := NormalizeText(stored)
	if p == "" || s == "" {
		return false
	}
	if p == s {
		return true
	}
	const minPrefix = 24
	if len(p) >= minPrefix && len(s) > len(p) && s[:len(p)] == p {
		return true
	}
	if len(s) >= minPrefix && len(p) > len(s) && p[:len(s)] == s {
		return true
	}
	return false
}

// NormalizeText strips Codex's terminal queue prefix and collapses whitespace runs.
func NormalizeText(s string) string {
	out := make([]rune, 0, len(s))
	space := false
	for _, r := range s {
		if r == '↳' {
			continue
		}
		if r == ' ' || r == '\n' || r == '\t' || r == '\r' {
			space = true
			continue
		}
		if space && len(out) > 0 {
			out = append(out, ' ')
		}
		space = false
		out = append(out, r)
	}
	return string(out)
}
