package ext

import (
	"crypto/sha256"
	"fmt"
	"strings"
)

// ExperimentalConversationSources binds each logical session to exactly one
// project. An unscoped main conversation requires its own explicit selection.
func ExperimentalConversationSources(raw string) map[string]string {
	var out map[string]string
	for _, pair := range strings.Split(raw, ",") {
		project, session, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if !ok || project == "" || session == "" || strings.Contains(session, "=") || strings.TrimSpace(project) != project || strings.TrimSpace(session) != session {
			return nil
		}
		if _, duplicate := out[session]; duplicate {
			return nil
		}
		if out == nil {
			out = make(map[string]string)
		}
		if project == "~" {
			project = ""
		}
		out[session] = project
	}
	return out
}

// ExperimentalConversationInactive replaces a selected project's digests while
// no selected conversation is bound to it. Its ordinary records stay eligible.
const ExperimentalConversationInactive = "inactive"

// ExperimentalSummarySegment precedes the segment of a project's own summary
// among its digests. Timeline entries and decisions have other segments.
const ExperimentalSummarySegment = "segment:"

func ExperimentalConversationSource(project, session string) string {
	return fmt.Sprintf("conversation:%x", sha256.Sum256([]byte(project+"\x00"+session)))
}
