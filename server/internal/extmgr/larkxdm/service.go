// Package larkxdm admits allowlisted Lark private-DM guest requests before they reach the assistant.
//
//persona:layer application
package larkxdm

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	Channel          = "larkx"
	guestVersion     = 1
	modeOff          = "off"
	modeShadow       = "shadow"
	modeConfirm      = "all_confirm"
	modeAuto         = "auto"
	defaultHourly    = 8
	defaultDaily     = 30
	questionMax      = 2000
	answerMax        = 3000
	defaultIdleHours = 24
	guestBusy        = "guest_busy"
)

type config struct {
	enabled       bool
	mode          string
	senders       map[string]bool
	chats         map[string]bool
	projects      []string
	topics        []string
	memory        []string
	mainSummaries []string
	ownerNote     string
	review        string
	reviewError   string
	hourly        int
	daily         int
	questionMax   int
	answerMax     int
	idleHours     int
}

type descriptor struct {
	version   int    `json:"version"`
	senderID  string `json:"sender_id"`
	chatID    string `json:"chat_id"`
	trigger   string `json:"trigger"`
	requestID string `json:"request_id"`
}

type message struct {
	id       string            `json:"id"`
	text     string            `json:"text"`
	chatID   string            `json:"chat_id"`
	chatKind string            `json:"chat_kind"`
	owner    *bool             `json:"owner"`
	guest    *descriptor       `json:"guest"`
	context  string            `json:"context"`
	quote    string            `json:"quote"`
	forward  string            `json:"forward"`
	thread   string            `json:"thread"`
	topic    string            `json:"topic"`
	images   []json.RawMessage `json:"images"`
	files    []json.RawMessage `json:"files"`
}

// Host is the manager surface needed by admission and hand-over.
type Host interface {
	ConfigRaw() json.RawMessage
	Audit(action, reason string, fields map[string]any)
	CallAssistant(ctx context.Context, turn assistantwire.LarkxDMGuestTurn) error
}

// Service owns process-local duplicate, busy and rate-limit state.
type Service struct {
	mu      sync.Mutex
	seen    map[string]time.Time
	hours   map[string][]time.Time
	days    map[string][]time.Time
	running map[string]bool
}

// HasGuestMarker selects the separate path before ordinary owner receive can reject or accept it.
func HasGuestMarker(raw json.RawMessage) bool {
	var in struct {
		Message struct {
			Guest json.RawMessage `json:"guest"`
		} `json:"message"`
	}
	return json.Unmarshal(raw, &in) == nil && len(in.Message.Guest) > 0 && string(in.Message.Guest) != "null"
}
