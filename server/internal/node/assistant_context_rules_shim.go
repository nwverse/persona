package node

import (
	"github.com/nwverse/persona/server/internal/sessionexec/assistant"
)

// Snapshot context-delta rules live in the node-free sessionexec/assistant core
// (W10-1d3). These root identifiers keep the Node delivery path and the
// white-box tests that exercise turnContext's per-conversation state unchanged.

type snapshotSection struct {
	key  string
	text string
}

func snapshotSections(text string) []snapshotSection {
	in := assistant.SnapshotSections(text)
	out := make([]snapshotSection, len(in))
	for i, s := range in {
		out[i] = snapshotSection{key: s.Key, text: s.Text}
	}
	return out
}

func sectionKey(line string) string { return assistant.SectionKey(line) }

func sectionRows(text string) (string, []string) { return assistant.SectionRowsText(text) }

func snapshotRowIDs(key, text string) (head string, rows, ids []string, ok bool) {
	return assistant.SnapshotRowIDs(key, text)
}

func inlineItems(text string, id func(string) string) (head string, items map[string]string, ids []string, ok bool) {
	return assistant.InlineItems(text, id)
}

func inlineTodo(item string) string { return assistant.InlineTodo(item) }

var inlineIDs = map[string]func(string) string{
	assistant.OpenTodoIndexKey: inlineTodo,
}

var rowIDs = assistant.RowIDMap()

func contextDelta(seen map[string]string, snapshot string) (string, map[string]string) {
	return assistant.ContextDelta(seen, snapshot)
}

func contextDeltaMode(seen map[string]string, full bool, snapshot string) (string, map[string]string) {
	return assistant.ContextDeltaMode(seen, full, snapshot)
}

const (
	timeSection                    = assistant.TimeSection
	knowledgeSection               = assistant.KnowledgeSection
	chineseTopicsSection           = assistant.ChineseTopicsSection
	englishTopicsSection           = assistant.EnglishTopicsSection
	japaneseTopicsSection          = assistant.JapaneseTopicsSection
	chineseLeaderDecisionsSection  = assistant.ChineseLeaderDecisionsSection
	englishLeaderDecisionsSection  = assistant.EnglishLeaderDecisionsSection
	japaneseLeaderDecisionsSection = assistant.JapaneseLeaderDecisionsSection
	quotaSection                   = assistant.QuotaSection
	listMark                       = assistant.ListMark
	openTodoIndexKey               = assistant.OpenTodoIndexKey
	topicTrailerID                 = assistant.TopicTrailerID
)
