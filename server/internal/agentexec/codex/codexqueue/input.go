package codexqueue

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Message is one Codex App chat message queued for a running thread. The node keeps its own
// unexported-field mirror because its tests construct it directly; DesktopInput is the wire
// codec shared by the legacy bus and the native queue.
type Message = message

type message struct {
	Text     string
	Paths    []string // the pictures, saved on this computer
	ClientID string   // stable clientUserMessageId carried across held/native-queue fallback
	Lang     i18n.Lang
}

// InputItem is one item of a turn/steer or thread/queue/add input array. The wire orders
// keys alphabetically (encoding/json sorts map keys): the text variant is
// text,text_elements,type and the localImage variant is path,type. The field order below
// mirrors that order; MarshalJSON omits the fields a variant does not carry while keeping
// text_elements an explicit empty array for text items.
type InputItem = inputItem

type inputItem struct {
	Text         string            `json:"text,omitempty"`
	TextElements []json.RawMessage `json:"text_elements,omitempty"`
	Type         string            `json:"type"`
	Path         string            `json:"path,omitempty"`
}

// MarshalJSON renders only the keys the variant carries, in the wire's sorted order.
func (i inputItem) MarshalJSON() ([]byte, error) {
	fields := map[string]json.RawMessage{}
	if i.Text != "" {
		b, err := json.Marshal(i.Text)
		if err != nil {
			return nil, err
		}
		fields["text"] = b
	}
	if i.Type == "text" || len(i.TextElements) > 0 {
		elements := i.TextElements
		if elements == nil {
			elements = []json.RawMessage{}
		}
		b, err := json.Marshal(elements)
		if err != nil {
			return nil, err
		}
		fields["text_elements"] = b
	}
	if i.Path != "" {
		b, err := json.Marshal(i.Path)
		if err != nil {
			return nil, err
		}
		fields["path"] = b
	}
	typeBytes, err := json.Marshal(i.Type)
	if err != nil {
		return nil, err
	}
	fields["type"] = typeBytes
	return json.Marshal(fields)
}

// TextInput builds the single text input turn/steer expects, with text_elements present but empty.
func TextInput(text string) InputItem {
	return InputItem{Text: text, TextElements: []json.RawMessage{}, Type: "text"}
}

// SteerInput builds the single text input turn/steer expects.
func SteerInput(text string) []InputItem {
	return []InputItem{TextInput(text)}
}

// DesktopInput merges the held desktop messages into one wire input: all texts joined with a
// blank line in send order, then every image path as a localImage item.
func DesktopInput(msgs []Message) []InputItem {
	var texts []string
	var paths []string
	for _, m := range msgs {
		if m.Text != "" {
			texts = append(texts, m.Text)
		}
		paths = append(paths, m.Paths...)
	}
	input := []InputItem{}
	if len(texts) > 0 {
		input = append(input, TextInput(strings.Join(texts, "\n\n")))
	}
	for _, p := range paths {
		input = append(input, InputItem{Type: "localImage", Path: p})
	}
	return input
}
