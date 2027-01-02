package compat

import (
	"encoding/json"
	"strings"
)

// StripSystemEnvelope removes host-generated prompt structure before topic or entity matching.
// It strips context blocks anywhere in the message, including attachment and channel-meta
// suffixes, and recognizes legacy plain-text channel suffixes and A2A delivery headers that
// predate structured provenance. A non-owner delivery envelope is not owner-authored prose and
// yields an empty query. An author=user ProtectUserMessage marker is removed with its envelope,
// but the owner's pasted text is returned unchanged.
func StripSystemEnvelope(raw string) string {
	return stripSystemEnvelope(raw, false)
}

// StripSystemEnvelopePreservingOwner is StripSystemEnvelope for a caller that forwards the
// cleaned query to another classifier. It keeps the author=user marker and everything after it,
// while removing channel context blocks that preceded that marker.
func StripSystemEnvelopePreservingOwner(raw string) string {
	return stripSystemEnvelope(raw, true)
}

func stripSystemEnvelope(raw string, preserveOwner bool) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if protected, delivered, body, marked := leadingMessageSource(s); delivered {
		return ""
	} else if protected {
		// The owner marker only decides provenance; it must not let generated quote/context
		// blocks that follow it survive into the query. In the forwarding variant keep
		// workspace mention shells so the hub can still bind the KB project; the body and all
		// other scaffolding are dropped. Never classify the body as A2A here: an owner may have
		// pasted an A2A-shaped question.
		var cleaned string
		if preserveOwner {
			cleaned = stripBlocksForForwarding(body, true)
		} else {
			cleaned = StripContextBlocks(body, "\n", true)
		}
		cleaned = strings.TrimSpace(stripLegacyChannelSuffix(strings.TrimSpace(cleaned)))
		if preserveOwner {
			if blocks, _ := FindLeadingContextBlocks(marked); len(blocks) > 0 {
				marker := strings.TrimSpace(marked[blocks[0].Start():blocks[0].End()])
				return strings.TrimSpace(marker + "\n" + cleaned)
			}
			return strings.TrimSpace(cleaned)
		}
		return cleaned
	}
	if hasCanonicalRelayBlock(s) {
		return ""
	}

	s = stripBlocksForForwarding(s, preserveOwner)
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if IsA2ASystemEnvelope(s) || hasUnclosedLeadingContext(s) {
		return ""
	}
	return strings.TrimSpace(stripLegacyChannelSuffix(s))
}

// stripBlocksForForwarding removes context blocks from a query forwarded to the hub. The
// owner-preserving variant keeps leading workspace mention blocks as minimal attribute shells:
// the hub's nonLeaderProjectContext reads machine/cwd from the shell to bind the workspace KB
// project, while the rendered workspace body (and every other block) is dropped. The hub's entity
// recall strips the shell again with StripSystemEnvelope, so it never reaches entity matching.
func stripBlocksForForwarding(s string, preserveOwner bool) string {
	if !preserveOwner {
		return StripContextBlocks(s, "\n", true)
	}
	blocks := FindContextBlocks(s)
	if len(blocks) == 0 {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	prev := 0
	for _, b := range blocks {
		if b.start < prev {
			continue
		}
		out.WriteString(s[prev:b.start])
		if contextKindIs(b.Attrs(), "workspace") {
			if shell := workspaceShell(b.Attrs()); shell != "" {
				out.WriteString(shell)
				out.WriteString("\n")
			}
		}
		end := b.end
		for end < len(s) && isASCIISpace(s[end]) {
			end++
		}
		prev = end
	}
	out.WriteString(s[prev:])
	return out.String()
}

// workspaceShell is the closed, body-free tag the hub needs to bind a workspace mention. It keeps
// only the attributes nonLeaderProjectContext reads; the raw attribute values are preserved (and
// unescaped by the hub's contextAttrs).
func workspaceShell(attrs string) string {
	machine := quotedAttr(attrs, "machine")
	cwd := quotedAttr(attrs, "cwd")
	if machine == "" || cwd == "" {
		return ""
	}
	return `<persona-context kind="workspace" machine="` + machine + `" cwd="` + cwd + `"></persona-context>`
}

// quotedAttr returns the raw value of a tag attribute `name="value"`, requiring the name to start a
// real attribute (preceded by whitespace or the tag start), so data-kind and the like do not match.
func quotedAttr(attrs, name string) string {
	marker := name + "="
	for i := 0; i < len(attrs); {
		j := strings.Index(attrs[i:], marker)
		if j < 0 {
			return ""
		}
		j += i
		if j == 0 || isASCIISpace(attrs[j-1]) {
			v := j + len(marker)
			if v < len(attrs) && attrs[v] == '"' {
				if end := strings.IndexByte(attrs[v+1:], '"'); end >= 0 {
					return attrs[v+1 : v+1+end]
				}
			}
		}
		i = j + len(marker)
	}
	return ""
}

// IsA2ASystemEnvelope reports whether s starts with an A2A task envelope or one of the plain
// final-answer markers used by older runtimes. The whole delivery is inter-agent content, not an
// owner query.
func IsA2ASystemEnvelope(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	if line, rest, ok := strings.Cut(s, "\n"); ok && isA2AUrgentLine(strings.TrimSpace(line)) {
		s = strings.TrimSpace(rest)
	}
	line, _, _ := strings.Cut(s, "\n")
	line = strings.TrimSpace(line)
	if line == "" {
		return false
	}

	fields := strings.Fields(line)
	if len(fields) == 3 && fields[0] == "A2A" && knownA2AResultState(fields[2]) {
		return true
	}
	if len(fields) == 4 && fields[0] == "A2A" && fields[1] == "task" && knownA2AResultState(fields[3]) {
		return true
	}

	const enPrefix = "Persona A2A task "
	if strings.HasPrefix(line, enPrefix) {
		if i := strings.LastIndex(line, " is "); i > len(enPrefix) && knownA2ATaskState(line[i+4:]) {
			return true
		}
	}
	const zhPrefix = "Persona A2A 任务 " // i18n-ignore: exact legacy A2A template data
	if strings.HasPrefix(line, zhPrefix) {
		if i := strings.LastIndex(line, "，状态为 "); i > len(zhPrefix) && knownA2ATaskState(line[i+len("，状态为 "):]) {
			return true
		}
	}
	const jaMarker = " からの Persona A2A タスク " // i18n-ignore: exact legacy A2A template data
	const jaState = "。現在の状態は "               // i18n-ignore: exact legacy A2A template data
	if strings.Contains(line, jaMarker) {
		if i := strings.LastIndex(line, jaState); i > 0 {
			state := line[i+len(jaState):]
			return strings.HasSuffix(state, " です。") && knownA2ATaskState(strings.TrimSuffix(state, " です。")) // i18n-ignore: exact Japanese suffix
		}
	}
	return false
}

func isA2AUrgentLine(line string) bool {
	return strings.HasPrefix(line, "[URGENT] ") ||
		strings.HasPrefix(line, "[紧急] ") || // i18n-ignore: exact legacy A2A template data
		strings.HasPrefix(line, "[緊急] ") // i18n-ignore: exact legacy A2A template data
}

func knownA2AResultState(state string) bool {
	switch state {
	case "answer", "result", "completed", "input_required", "failed", "canceled", "cancelled":
		return true
	default:
		return false
	}
}

func knownA2ATaskState(state string) bool {
	state = strings.TrimSpace(state)
	state = strings.TrimSuffix(state, ".")
	state = strings.TrimSuffix(state, "。")
	switch state {
	case "submitted", "progress", "working", "input_required", "auth_required", "completed", "failed", "canceled", "cancelled":
		return true
	default:
		return false
	}
}

// leadingMessageSource inspects only the contiguous provenance blocks before the message body.
// prompts.readSourceMetadata gives an empty Kind the same owner-protected meaning as Author=user;
// keep that behavior here without making compat depend on prompts (which already depends on compat).
func leadingMessageSource(raw string) (protected, delivered bool, body, marked string) {
	blocks, _ := FindLeadingContextBlocks(raw)
	for _, b := range blocks {
		if !contextKindIs(b.Attrs(), "message-source") {
			continue
		}
		var meta struct {
			Author string `json:"author"`
			Kind   string `json:"kind"`
		}
		envelopeBody := strings.TrimSpace(raw[b.OpenEnd():b.CloseAt()])
		if json.Unmarshal([]byte(envelopeBody), &meta) != nil {
			return true, false, strings.TrimSpace(raw[b.End():]), strings.TrimSpace(raw[b.Start():])
		}
		if meta.Kind != "" && meta.Author != "user" {
			return false, true, "", ""
		}
		return true, false, strings.TrimSpace(raw[b.End():]), strings.TrimSpace(raw[b.Start():])
	}
	return false, false, "", ""
}

// canonicalRelayTitlePrefix is the title of the relay block rendered by prompts/assistant/relay.md.
const canonicalRelayTitlePrefix = `title="来自对话「` // i18n-ignore: exact canonical relay template

func hasCanonicalRelayBlock(raw string) bool {
	blocks, _ := FindLeadingContextBlocks(raw)
	for _, b := range blocks {
		attrs := b.Attrs()
		if !contextKindIs(attrs, "context") || !strings.Contains(attrs, canonicalRelayTitlePrefix) {
			continue
		}
		body := strings.TrimSpace(raw[b.OpenEnd():b.CloseAt()])
		if strings.HasPrefix(body, "这条消息不是用户本人发的，是 ") && strings.Contains(body, "跳（最多") { // i18n-ignore: exact canonical relay template
			return true
		}
	}
	return false
}

// contextKindIs reports whether the tag's own kind attribute equals kind. The host templates
// always emit double-quoted attributes (matching prompts.sourceKindRe); single-quoted forgeries
// are not recognized as canonical provenance.
func contextKindIs(attrs, kind string) bool {
	marker := `kind="` + kind + `"`
	for start := 0; ; {
		i := strings.Index(attrs[start:], marker)
		if i < 0 {
			break
		}
		i += start
		if i == 0 || isASCIISpace(attrs[i-1]) {
			return true
		}
		start = i + len(marker)
	}
	return false
}

func hasUnclosedLeadingContext(s string) bool {
	// A closed leading block that survived forwarding cleaning (the workspace shell) is not
	// unclosed; inspect only what follows it.
	if blocks, end := FindLeadingContextBlocks(s); len(blocks) > 0 {
		s = strings.TrimSpace(s[end:])
	}
	for _, name := range ContextNames() {
		prefix := "<" + name
		if !strings.HasPrefix(s, prefix) || len(s) == len(prefix) {
			continue
		}
		switch s[len(prefix)] {
		case '>', ' ', '\t', '\n', '\r':
			return true
		}
	}
	return false
}

var legacyAttachmentHeadings = []string{
	"附件（已存到这台电脑上）：",                         // i18n-ignore: exact legacy channel template data
	"Attachments (saved on this computer):", // i18n-ignore: exact legacy channel template data
	"添付ファイル（このコンピューターに保存済み）：",               // i18n-ignore: exact legacy channel template data
}

var legacyUnsupportedFragments = []string{
	"里还发来了这些，机器人还不能转交：",                                      // i18n-ignore: exact legacy channel template data
	" also sent these items, which the bot cannot forward: ", // i18n-ignore: exact legacy channel template data
	" から次の項目も届きましたが、ボットは転送できません：",                            // i18n-ignore: exact legacy channel template data
	" also sent these, which the channel cannot forward: ",   // i18n-ignore: exact legacy mention template data
	" でも以下が送信されましたが、チャンネル経由では渡せません：",                         // i18n-ignore: exact legacy mention template data
}

// stripLegacyChannelSuffix removes the pre-structured form of the attachment and unsupported-item
// suffixes. Both were always rendered after the owner's text and at the start of their own line.
func stripLegacyChannelSuffix(s string) string {
	offset := 0
	for _, line := range strings.SplitAfter(s, "\n") {
		trimmed := strings.TrimSpace(line)
		matched := false
		for _, heading := range legacyAttachmentHeadings {
			if trimmed == heading {
				matched = true
				break
			}
		}
		if !matched && isLegacyUnsupportedLine(trimmed) {
			matched = true
		}
		if !matched && isUnclosedChannelMetaLine(trimmed) {
			matched = true
		}
		if matched {
			return strings.TrimSpace(s[:offset])
		}
		offset += len(line)
	}
	return s
}

func isLegacyUnsupportedLine(line string) bool {
	if !strings.HasPrefix(line, "（") && !strings.HasPrefix(line, "(") {
		return false
	}
	for _, fragment := range legacyUnsupportedFragments {
		if strings.Contains(line, fragment) {
			return true
		}
	}
	return false
}

func isUnclosedChannelMetaLine(line string) bool {
	if !strings.HasPrefix(line, "<persona-context") || strings.Contains(line, "</persona-context>") {
		return false
	}
	return strings.Contains(line, `kind="attachments"`) || strings.Contains(line, `kind="channel-meta"`) ||
		strings.Contains(line, `kind='attachments'`) || strings.Contains(line, `kind='channel-meta'`)
}
