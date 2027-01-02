package agysubagent

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var (
	invokedHeaderRe  = lazyre.New(`(?i)^Created the following (?:[1-9][0-9]* )?subagents?:\s*`)
	labelledConvIDRe = lazyre.New(`(?i)\bconversationId"?\s*[:=]?\s*"?([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\b`)
	brainDirRe       = lazyre.New(`(?i)/brain/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})/`)
	// workspaceURIsRe matches the whole field, also when the text is cut inside it.
	workspaceURIsRe = lazyre.New(`(?i)"workspaceUris"\s*:\s*\[(?:\s*"(?:[^"\\]|\\.)*"\s*,?)*\s*(?:"(?:[^"\\]|\\.)*\\?)?\]?`)
)

// invokedSubagentIDs returns the conversations an invoke_subagent result says it created. The receipt is one JSON
// object, or an array of them, after a header line:
//
//	{"conversationId": "<child>", "logAbsoluteUri": "file:///…/brain/<child>/…", "workspaceUris": ["file:///…"]}
//
// workspaceUris names directories of every session on the same Antigravity process, other sessions' UUIDs in their
// paths, so only conversationId counts, as in the companion (background.js, invokedSubagentIds). A receipt that is cut
// short is no JSON: then the ids come from its labelled conversationId fields, or, when none is left, from the log
// path's brain directory.
func invokedSubagentIDs(step Step, curNum int, readExternal func(int) string) []string {
	if step.errText != "" {
		readExternal = nil
	}
	if strings.Contains(step.content, "The tool's output was truncated") {
		step.truncatedContent = true
	}
	body, complete := resolveGenericOutput(step, curNum, readExternal)
	if loc := invokedHeaderRe.FindStringIndex(body); loc != nil {
		body = body[loc[1]:]
	}
	if uuidExactRe.MatchString(body) {
		return []string{body}
	}
	var ids []string
	if strings.HasPrefix(body, "{") || bareArrayStartRe.MatchString(body) {
		if parsed, ok := receiptConversationIDs(body); ok {
			return parsed
		}
		complete = false
		ids = conversationIDFields(body)
	} else {
		ids = firstGroups(labelledConvIDRe, body)
	}
	if len(ids) > 0 || complete {
		return ids
	}
	return firstGroups(brainDirRe, workspaceURIsRe.ReplaceAllString(body, ""))
}

// receiptConversationIDs reads the JSON value body starts with and ignores the sentence Antigravity adds after it.
func receiptConversationIDs(body string) (ids []string, ok bool) {
	var value json.RawMessage
	if json.NewDecoder(strings.NewReader(body)).Decode(&value) != nil {
		return nil, false
	}
	var items []json.RawMessage
	if json.Unmarshal(value, &items) != nil {
		items = []json.RawMessage{value}
	}
	for _, item := range items {
		var receipt struct {
			ConversationID string `json:"conversationId"`
		}
		if json.Unmarshal(item, &receipt) == nil && receipt.ConversationID != "" {
			ids = append(ids, receipt.ConversationID)
		}
	}
	return ids, true
}

// conversationIDFields returns the conversationId fields of JSON that does not parse, without the ones inside a string.
func conversationIDFields(body string) []string {
	var ids []string
	for _, m := range convIDFieldRe.FindAllStringSubmatchIndex(body, -1) {
		bs := 0
		for i := m[0] - 1; i >= 0 && body[i] == '\\'; i-- {
			bs++
		}
		if bs%2 == 1 {
			continue
		}
		ids = append(ids, body[m[2]:m[3]])
	}
	return ids
}

func firstGroups(re *lazyre.Regexp, text string) []string {
	var ids []string
	for _, m := range re.FindAllStringSubmatch(text, -1) {
		ids = append(ids, m[1])
	}
	return ids
}
