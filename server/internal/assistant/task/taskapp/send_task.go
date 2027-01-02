package taskapp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

type rawSendTask struct {
	Title         string   `json:"title"`
	DoneWhen      []string `json:"done_when"`
	ExpectMinutes int      `json:"expect_minutes"`
	PartOf        string   `json:"part_of,omitempty"`
	CreateOnly    bool     `json:"create_only,omitempty"`
}

// DecodeSendTask parses agent_send's optional task object and reports whether any non-blank field was provided.
func DecodeSendTask(raw json.RawMessage, cleanDoneWhen func([]string) []string) (title string, doneWhen []string, expectMinutes int, partOf string, createOnly, ok bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil, 0, "", false, false
	}
	var t rawSendTask
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&t); err == nil && strings.TrimSpace(t.Title) == "" && len(cleanDoneWhen(t.DoneWhen)) == 0 && t.ExpectMinutes <= 0 && strings.TrimSpace(t.PartOf) == "" && !t.CreateOnly {
		return "", nil, 0, "", false, false
	}
	return t.Title, t.DoneWhen, t.ExpectMinutes, t.PartOf, t.CreateOnly, true
}

// CheckSendTaskPreconditions enforces live archive/deletion and create_only preconditions without leaking competing task metadata.
func CheckSendTaskPreconditions(label string, c proto.Session, stopped, open, createOnly, withNoSent bool) error {
	suffix := ""
	if withNoSent {
		suffix = "; nothing was sent"
	}
	if !stopped && (c.Archived || c.IsDeleted()) {
		return fmt.Errorf("%s is archived or deleted%s", label, suffix)
	}
	if !createOnly {
		return nil
	}
	if open {
		return fmt.Errorf("%s is already assigned to an open task: create_only requires an idle unassigned Agent%s", label, suffix)
	}
	if c.Starting || c.Status == proto.StatusWorking || c.Status == proto.StatusBlocked || c.State == proto.StateWorking || c.State == proto.StateNeedsYou || c.BackgroundWorking || c.PendingInteractions > 0 {
		return fmt.Errorf("%s is busy or waiting for input: create_only requires an idle unassigned Agent%s", label, suffix)
	}
	return nil
}

// CheckSendTaskPartOf validates visibility and piece-graph constraints for an optional agent_send task part_of parent.
func CheckSendTaskPartOf(partOf string, visible func(string) (bool, error), checkPiece func(string) error) error {
	partOf = strings.TrimSpace(partOf)
	if partOf == "" {
		return nil
	}
	shown, err := visible(partOf)
	if err != nil {
		return fmt.Errorf("verify part_of visibility: %w; nothing was sent", err)
	}
	if !shown {
		return fmt.Errorf("part_of: no to-do %q (todo_list has their ids); nothing was sent", partOf)
	}
	if err := checkPiece(partOf); err != nil {
		return fmt.Errorf("%w; nothing was sent", err)
	}
	return nil
}

// CheckSendTaskOpenPartOf rejects changing part_of on an already open task without leaking the existing task ID.
func CheckSendTaskOpenPartOf(label, taskPartOf, openPartOf string, withNoSent bool) error {
	taskPartOf = strings.TrimSpace(taskPartOf)
	if taskPartOf == "" || taskPartOf == openPartOf {
		return nil
	}
	if withNoSent {
		return fmt.Errorf("%s already works on an open task with a different part_of; nothing was sent", label)
	}
	return fmt.Errorf("%s already works on an open task with a different part_of", label)
}

// OtherWorkNote returns the advisory for a differently titled agent_send task on the Agent's current task, or ""
// when the titles match. Both orchestration tiers send the message under the existing task with this note, which continues the receipt.
func OtherWorkNote(label, openID, openTitle, wantClipped, openClipped string) string {
	if wantClipped != "" && wantClipped != openClipped {
		return fmt.Sprintf(" Note: %s is already working on your task %s (%q); your message was routed under that task.", label, openID, openTitle)
	}
	return ""
}

// IdenticalParentPrompt reports whether a spawn's prompt is exactly the trimmed parent assignment. Exact trimmed
// equality only: a bounded subtask or scope narrowing changes the text and starts without the advisory.
func IdenticalParentPrompt(parentAssignment, prompt string) bool {
	return strings.TrimSpace(parentAssignment) == prompt
}

// IdenticalParentPromptNotice is the receipt note for a child prompt that copies the parent assignment verbatim.
func IdenticalParentPromptNotice() string {
	return "The child prompt is identical to the parent assignment; it was started as given, but give future spawns a bounded subtask with scope and evidence to return."
}
