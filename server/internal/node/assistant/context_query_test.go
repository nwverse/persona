package assistant

import (
	"strings"
	"testing"
)

func TestCleanContextQueryPrecedesByteLimit(t *testing.T) {
	raw := "<persona-context kind=\"context\">" + strings.Repeat("quoted header ", 400) + "</persona-context>\nalpha-gateway"
	if got := CleanContextQuery(raw); got != "alpha-gateway" {
		t.Fatalf("CleanContextQuery() = %q, want only the user body", got)
	}
}

func TestCleanContextQueryKeepsOwnerProvenance(t *testing.T) {
	raw := "<persona-context kind=\"context\">channel header</persona-context>\n" +
		"<persona-context kind=\"message-source\">{\"author\":\"user\"}</persona-context>\n" +
		"A2A task-42 answer\nowner text"
	want := "<persona-context kind=\"message-source\">{\"author\":\"user\"}</persona-context>\n" +
		"A2A task-42 answer\nowner text"
	if got := CleanContextQuery(raw); got != want {
		t.Fatalf("CleanContextQuery() = %q, want %q", got, want)
	}
}
