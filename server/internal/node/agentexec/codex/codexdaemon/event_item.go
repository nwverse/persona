package codexdaemon

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
)

// RemoteNotification is the parsed JSON payload of a Codex app-server event.
type RemoteNotification struct {
	ThreadID  string          `json:"threadId"`
	TurnID    string          `json:"turnId"`
	ItemID    string          `json:"itemId"`
	Delta     string          `json:"delta"`
	RequestID json.RawMessage `json:"requestId"`
	Turn      struct {
		ID     string          `json:"id"`
		Status string          `json:"status"`
		Error  json.RawMessage `json:"error"`
	} `json:"turn"`
	Item     RemoteEventItem     `json:"item"`
	Settings codex.SettingsEvent `json:"threadSettings"`
	Status   struct {
		Type        string   `json:"type"`
		ActiveFlags []string `json:"activeFlags"`
	} `json:"status"`
	ThreadName *string `json:"threadName"`
}

// RemoteEventItem is the `item` object of a Codex app-server event. Some
// servers nest it under `payload`; UnmarshalJSON accepts both shapes.
type RemoteEventItem = remoteEventItem

type remoteEventItem struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	ClientID string `json:"clientId"` // userMessage: the id its sender gave it
	Phase    string `json:"phase"`    // agentMessage: "commentary" | "final_answer"
	Text     string `json:"text"`
	Changes  []struct {
		Path string `json:"path"`
	} `json:"changes"`
}

// UnmarshalJSON reads either a flat item or an envelope carrying the item in
// its payload field.
func (it *remoteEventItem) UnmarshalJSON(raw []byte) error {
	type plain remoteEventItem
	var envelope struct {
		Payload json.RawMessage `json:"payload"`
		*plain
	}
	envelope.plain = (*plain)(it)
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return err
	}
	if len(envelope.Payload) > 0 && string(envelope.Payload) != "null" {
		return json.Unmarshal(envelope.Payload, (*plain)(it))
	}
	return nil
}

// EventTurnMatches reports whether an item event's turnId belongs to the
// thread's active turn (or is empty). Late notifications from an already-ended
// turn or a different active turn return false.
func EventTurnMatches(eventTurn, activeTurn, endedTurn string) bool {
	if eventTurn == "" {
		return true
	}
	if activeTurn != "" {
		return eventTurn == activeTurn
	}
	return eventTurn != endedTurn
}

// ItemClearsLiveText reports whether a non-message Codex turn item boundary
// supersedes any previously completed live reply text for the current turn.
func ItemClearsLiveText(itemType string) bool {
	return itemType != "" && itemType != "agentMessage" && itemType != "plan" && itemType != "subAgentActivity"
}
