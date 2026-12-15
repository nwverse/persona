package inboxrun

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Verdict is the JSON a registered script prints on stdout.
type Verdict struct {
	Action string `json:"action"`
	Note   string `json:"note,omitempty"`
}

// ParseVerdict decodes and validates a script's verdict. Any problem fails
// closed to escalation by the caller; ParseVerdict itself returns the error.
func ParseVerdict(stdout string) (Verdict, error) {
	var v Verdict
	raw := strings.TrimSpace(stdout)
	if raw == "" {
		return Verdict{}, errors.New("script printed no verdict")
	}
	// Scripts may emit a single JSON object among log lines; take the last
	// JSON object on its own line when strict decode fails.
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		for _, line := range strings.Split(raw, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "{") && strings.HasSuffix(line, "}") {
				if e := json.Unmarshal([]byte(line), &v); e == nil {
					break
				}
			}
		}
		if v.Action == "" {
			return Verdict{}, fmt.Errorf("invalid verdict JSON: %w", err)
		}
	}
	switch v.Action {
	case VerdictDone, VerdictFYI, VerdictEscalate:
	default:
		return Verdict{}, fmt.Errorf("unknown verdict action %q", v.Action)
	}
	if len(v.Note) > MaxRecordBytes {
		v.Note = v.Note[:MaxRecordBytes]
	}
	return v, nil
}

// ItemPayload is the bounded JSON handed to a script on stdin. It contains only
// the item's data, never credentials or instructions.
type ItemPayload struct {
	ID      string `json:"id"`
	Source  string `json:"source"`
	Kind    string `json:"kind,omitempty"`
	Title   string `json:"title"`
	Preview string `json:"preview,omitempty"`
	Body    string `json:"body,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Tags    []Tag  `json:"tags,omitempty"`
}

// AuditEntry is one source-run or script-run record persisted in the audit KV.
type AuditEntry struct {
	ID         string `json:"id"`
	At         string `json:"at"`   // RFC3339 UTC
	Kind       string `json:"kind"` // source_run | script_run
	RefID      string `json:"ref_id"`
	RefName    string `json:"ref_name,omitempty"`
	ItemID     string `json:"item_id,omitempty"`
	RuleID     string `json:"rule_id,omitempty"`
	OK         bool   `json:"ok"`
	ExitCode   int    `json:"exit_code,omitempty"`
	Verdict    string `json:"verdict,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
	TimedOut   bool   `json:"timed_out,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	Detail     string `json:"detail,omitempty"` // bounded error/note, no secrets
}
