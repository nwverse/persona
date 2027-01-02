package textfmt

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// ArchiveSourceLine renders a concise, machine- and model-readable provenance summary for an archived session.
func ArchiveSourceLine(src *proto.ArchiveSource) string {
	if src.Empty() {
		return ""
	}
	var parts []string
	if src.Kind != "" {
		parts = append(parts, "by="+string(src.Kind))
	}
	if src.Action != "" && string(src.Action) != string(src.Kind) {
		parts = append(parts, "action="+string(src.Action))
	}
	if src.Client != "" {
		parts = append(parts, "client="+src.Client)
	}
	if src.Device != "" {
		parts = append(parts, "device="+OneLine(src.Device))
	}
	if src.Tool != "" {
		parts = append(parts, "tool="+src.Tool)
	}
	if src.Extension != "" {
		parts = append(parts, "extension="+src.Extension)
	}
	if src.SessionID != "" {
		parts = append(parts, "from="+string(src.SessionID))
	}
	if src.TodoID != "" {
		parts = append(parts, "todo="+string(src.TodoID))
	}
	if src.Reason != "" {
		parts = append(parts, "reason="+Clip(OneLine(src.Reason), 120))
	}
	return strings.Join(parts, " ")
}
