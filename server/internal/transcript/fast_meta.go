package transcript

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

var (
	sdkFastKeyType        = []byte("type")
	sdkFastKeyTimestamp   = []byte("timestamp")
	sdkFastKeyVersion     = []byte("version")
	sdkFastKeyMessage     = []byte("message")
	sdkFastKeyContent     = []byte("content")
	sdkFastKeyToolUseID   = []byte("tool_use_id")
	sdkFastKeyText        = []byte("text")
	sdkFastKeyIsSidechain = []byte("isSidechain")
	sdkFastKeyIsMeta      = []byte("isMeta")
	sdkFastKeyIsCompact   = []byte("isCompactSummary")
	sdkFastKeyOrigin      = []byte("origin")
	sdkFastKeyEntrypoint  = []byte("entrypoint")
	sdkFastValUser        = []byte("user")
	sdkFastValToolResult  = []byte("tool_result")
	sdkFastValText        = []byte("text")
	sdkFastValTrue        = []byte("true")
	sdkFastValNull        = []byte("null")
)

// isPureRequestMetaType reports whether a top-level Claude transcript "type" is a pure
// request/trailing metadata record that is an sdkMetaLine, produces no proto.Item, and
// mutates no conversation/title/mode/branch fields beyond optional top-level envelope
// metadata (timestamp, version).
func isPureRequestMetaType(typ []byte) bool {
	switch string(typ) {
	case "api-request-blob", "api-request-shape", "api-request", "api-request-route",
		"atis-latch", "cost-state", "tools-used":
		return true
	}
	return false
}

// isPureRequestMetaFallbackKey reports whether a top-level JSON key inside a pure request
// metadata record requires falling back to full unmarshalLine so parseLine's envelope/tree
// side effects stay 100% identical.
func isPureRequestMetaFallbackKey(key []byte) bool {
	switch string(key) {
	case "uuid", "parentUuid", "isSidechain", "cwd", "gitBranch", "entrypoint", "permissionMode":
		return true
	}
	return false
}

// IsPureRequestMetaLine reports whether line is a valid top-level JSON object whose
// top-level "type" is one of the pure request/trailing metadata types (api-request-blob,
// api-request-shape, api-request, api-request-route, atis-latch, cost-state, tools-used).
// Nested strings/objects cannot spoof the top-level "type".
func IsPureRequestMetaLine(line []byte) bool {
	return isPureRequestMetaLine(line)
}

// isPureRequestMetaLine reports whether line is a valid top-level JSON object whose
// top-level "type" is one of the pure request/trailing metadata types. It rejects
// non-matching lines whose first key is "type" in O(1) without scanning the payload,
// and skips nested values via bytes.IndexByte so large api-request-blob payloads are
// never fully JSON-decoded.
func isPureRequestMetaLine(line []byte) bool {
	i := skipJSONSpace(line, 0)
	if i >= len(line) || line[i] != '{' {
		return false
	}
	i++
	var typ []byte
	expectCommaOrEnd := false
	for {
		i = skipJSONSpace(line, i)
		if i >= len(line) {
			return false
		}
		if line[i] == '}' {
			i = skipJSONSpace(line, i+1)
			return i == len(line) && isPureRequestMetaType(typ)
		}
		if expectCommaOrEnd {
			if line[i] != ',' {
				return false
			}
			i = skipJSONSpace(line, i+1)
			if i >= len(line) {
				return false
			}
		}
		if line[i] != '"' {
			return false
		}
		keyEnd := fastJSONStringEnd(line, i)
		if keyEnd < 0 {
			return false
		}
		key := line[i+1 : keyEnd]
		if bytes.IndexByte(key, '\\') >= 0 {
			return false
		}
		i = skipJSONSpace(line, keyEnd+1)
		if i >= len(line) || line[i] != ':' {
			return false
		}
		i = skipJSONSpace(line, i+1)
		if i >= len(line) {
			return false
		}
		switch line[i] {
		case '"':
			valEnd := fastJSONStringEnd(line, i)
			if valEnd < 0 {
				return false
			}
			if bytes.Equal(key, sdkFastKeyType) {
				val := line[i+1 : valEnd]
				if bytes.IndexByte(val, '\\') >= 0 || !isPureRequestMetaType(val) {
					return false
				}
				typ = val
			}
			i = valEnd + 1
		case '{', '[':
			if bytes.Equal(key, sdkFastKeyType) {
				return false
			}
			next := skipJSONComposite(line, i)
			if next < 0 {
				return false
			}
			i = next
		default:
			start := i
			for i < len(line) && line[i] != ',' && line[i] != '}' && line[i] != ' ' && line[i] != '\t' && line[i] != '\n' && line[i] != '\r' {
				i++
			}
			if i == start {
				return false
			}
			if bytes.Equal(key, sdkFastKeyType) {
				return false
			}
		}
		expectCommaOrEnd = true
	}
}

// tryParsePureRequestMeta handles pure request/trailing metadata lines (api-request-blob,
// api-request-shape, api-request, api-request-route, atis-latch, cost-state, tools-used)
// without full JSON decoding of large nested payloads. It returns true when handled with
// exact equivalence to parseLine; any non-matching top-level type, fallback envelope key
// (uuid/parentUuid/isSidechain/cwd/gitBranch/entrypoint/permissionMode), escaped key, or
// malformed JSON returns false immediately (O(1) on standard user/assistant/system lines)
// so parseLine falls back to full unmarshalLine.
func tryParsePureRequestMeta(seq int, line []byte, meta *Meta) bool {
	i := skipJSONSpace(line, 0)
	if i >= len(line) || line[i] != '{' {
		return false
	}
	i++
	var typ []byte
	var tsRaw []byte
	var tsSet bool
	var versionRaw []byte
	var versionInner []byte
	var versionSet bool
	expectCommaOrEnd := false

	for {
		i = skipJSONSpace(line, i)
		if i >= len(line) {
			return false
		}
		if line[i] == '}' {
			i = skipJSONSpace(line, i+1)
			if i != len(line) {
				return false
			}
			break
		}
		if expectCommaOrEnd {
			if line[i] != ',' {
				return false
			}
			i = skipJSONSpace(line, i+1)
			if i >= len(line) {
				return false
			}
		}
		if line[i] != '"' {
			return false
		}
		keyEnd := fastJSONStringEnd(line, i)
		if keyEnd < 0 {
			return false
		}
		key := line[i+1 : keyEnd]
		if bytes.IndexByte(key, '\\') >= 0 {
			return false
		}
		if isPureRequestMetaFallbackKey(key) {
			return false
		}
		i = skipJSONSpace(line, keyEnd+1)
		if i >= len(line) || line[i] != ':' {
			return false
		}
		i = skipJSONSpace(line, i+1)
		if i >= len(line) {
			return false
		}
		switch line[i] {
		case '"':
			valEnd := fastJSONStringEnd(line, i)
			if valEnd < 0 {
				return false
			}
			val := line[i+1 : valEnd]
			switch {
			case bytes.Equal(key, sdkFastKeyType):
				if bytes.IndexByte(val, '\\') >= 0 || !isPureRequestMetaType(val) {
					return false
				}
				typ = val
			case bytes.Equal(key, sdkFastKeyTimestamp):
				if bytes.IndexByte(val, '\\') >= 0 {
					return false
				}
				tsRaw = val
				tsSet = true
			case bytes.Equal(key, sdkFastKeyVersion):
				versionRaw = line[i : valEnd+1]
				versionInner = val
				versionSet = true
			}
			i = valEnd + 1
		case '{', '[':
			// If type or timestamp or version is non-string (e.g. object/array), fall back so
			// unmarshalLine rejects it with identical error behavior (clearing sdkReply).
			if bytes.Equal(key, sdkFastKeyType) || bytes.Equal(key, sdkFastKeyTimestamp) || bytes.Equal(key, sdkFastKeyVersion) {
				return false
			}
			next := skipJSONComposite(line, i)
			if next < 0 {
				return false
			}
			i = next
		default:
			start := i
			for i < len(line) && line[i] != ',' && line[i] != '}' && line[i] != ' ' && line[i] != '\t' && line[i] != '\n' && line[i] != '\r' {
				i++
			}
			if i == start {
				return false
			}
			tok := line[start:i]
			// Non-null non-string values for type/timestamp/version must fall back to unmarshalLine.
			if (bytes.Equal(key, sdkFastKeyType) || bytes.Equal(key, sdkFastKeyTimestamp) || bytes.Equal(key, sdkFastKeyVersion)) && !bytes.Equal(tok, sdkFastValNull) {
				return false
			}
			if bytes.Equal(key, sdkFastKeyType) {
				return false
			} else if bytes.Equal(key, sdkFastKeyTimestamp) {
				tsRaw = nil
				tsSet = false
			} else if bytes.Equal(key, sdkFastKeyVersion) {
				versionRaw, versionInner, versionSet = nil, nil, false
			}
		}
		expectCommaOrEnd = true
	}

	if !isPureRequestMetaType(typ) {
		return false
	}

	var ts time.Time
	if tsSet {
		if err := ts.UnmarshalText(tsRaw); err != nil {
			// Match unmarshalLine's error path (which clears sdkReply/sdkSession).
			return false
		}
	}
	var version string
	if versionSet {
		if bytes.IndexByte(versionInner, '\\') < 0 {
			if len(versionInner) > 0 {
				if meta.Version == string(versionInner) {
					version = meta.Version
				} else {
					version = string(versionInner)
				}
			}
		} else if json.Unmarshal(versionRaw, &version) != nil {
			return false
		}
	}

	// Preserve sdkReply/sdkSession (all pure request meta types are sdkMetaLine).
	meta.tree = treeLine{seq: seq, ts: ts, raw: line}
	if !ts.IsZero() {
		meta.Updated = ts
		if meta.StartedAt.IsZero() {
			meta.StartedAt = ts
		}
	}
	if version != "" {
		meta.Version, meta.VersionAt = version, ts
	}
	return true
}

// ObserveSkippedUserSDK updates SDK headless turn-close tracking (sdkReply, sdkSession, and
// sdkPending) for a large (>8 KiB) user line skipped by transcripttail.Line without full JSON
// decoding. Non-sidechain user lines are never sdkMetaLine, so they clear sdkReply/sdkSession.
// When Entrypoint is "sdk-cli" and sdkPending is non-empty, real tool_result blocks in
// message.content remove their matching tool_use_id entries from sdkPending, while non-meta
// large user text clears sdkPending only when full user-text parsing (paseoInput/userText)
// would emit a Role=="user" && Kind==proto.KindText item (matching trackSDKTools).
func (m *Meta) ObserveSkippedUserSDK(line []byte) {
	if len(line) == 0 || m.Codex {
		return
	}
	typ, sidechain, isMeta, isCompact, entrypoint, originStart, originEnd, msgStart, msgEnd, ok := scanSkippedUserTopLevel(line)
	if !ok {
		return
	}
	// Preserve sdkReply/sdkSession if a non-user sdkMetaLine somehow passed the caller's substring check.
	if !bytes.Equal(typ, sdkFastValUser) {
		if !sdkMetaLine(entry{Type: string(typ)}) {
			m.sdkReply, m.sdkSession = "", ""
		}
		return
	}
	// User lines are never sdkMetaLine in parseLine (line 810 runs before the sidechain check).
	m.sdkReply, m.sdkSession = "", ""
	if entrypoint == "" {
		entrypoint = m.Entrypoint
	}
	if (sidechain && !m.Sidechain) || entrypoint != "sdk-cli" || len(m.sdkPending) == 0 {
		return
	}
	if msgStart < 0 || msgEnd <= msgStart || line[msgStart] != '{' {
		return
	}
	contentStart, contentEnd, hasContent := findTopLevelJSONField(line, msgStart, msgEnd, sdkFastKeyContent)
	if !hasContent || contentStart >= contentEnd {
		return
	}
	if originStart >= 0 && originEnd > originStart && len(m.agentCalls) > 0 {
		// Probe agentPeer on a shallow copy so ObserveSkippedUserSDK only updates SDK tracking
		// and does not mutate agentCalls/background/handback state.
		if it, ok := m.cloneForSDKProbe().agentPeer(func(int, string, string) proto.Item { return proto.Item{} }, line[originStart:originEnd], line[contentStart:contentEnd]); ok {
			if it.ToolUseID != "" {
				delete(m.sdkPending, it.ToolUseID)
			}
			return
		}
	}
	if isCompact {
		return
	}
	if isMeta {
		if originStart >= 0 && originEnd > originStart {
			if _, ok := peerMessage(func(int, string, string) proto.Item { return proto.Item{} }, line[originStart:originEnd], line[contentStart:contentEnd]); ok {
				clear(m.sdkPending)
				return
			}
		}
		if line[contentStart] == '[' {
			clearSDKPendingFromContentArray(line, contentStart, contentEnd, entrypoint, sidechain, true, m.handbackCalls, m.sdkPending)
		}
		return
	}
	switch line[contentStart] {
	case '[':
		clearSDKPendingFromContentArray(line, contentStart, contentEnd, entrypoint, sidechain, false, m.handbackCalls, m.sdkPending)
	case '"':
		if rawUserTextClearsSDKPending(line[contentStart:contentEnd], entrypoint, sidechain) {
			clear(m.sdkPending)
		}
	}
}

func (m *Meta) cloneForSDKProbe() *Meta {
	cp := &Meta{
		taskCalls: m.taskCalls,
	}
	if len(m.agentCalls) > 0 {
		cp.agentCalls = make(map[string]agentCall, len(m.agentCalls))
		for k, v := range m.agentCalls {
			cp.agentCalls[k] = v
		}
	}
	return cp
}

// rawUserTextClearsSDKPending decodes one JSON string value (message.content or a content[]
// text block) and reports whether full user-line parsing (paseoInput / userText) would emit a
// Role=="user" && Kind==proto.KindText item, which is the exact condition under which
// trackSDKTools clears sdkPending.
func rawUserTextClearsSDKPending(raw []byte, entrypoint string, sidechain bool) bool {
	if len(raw) <= 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return false
	}
	inner := raw[1 : len(raw)-1]
	if len(bytes.TrimSpace(inner)) == 0 {
		return false
	}
	var s string
	if bytes.IndexByte(inner, '\\') < 0 {
		s = string(inner)
	} else if unmarshalLine(raw, &s) != nil {
		return false
	}
	return userTextProducesUserTextItem(s, entrypoint, sidechain)
}

// userTextProducesUserTextItem mirrors parseLine's non-meta user text dispatch
// (paseoInput -> userText) without mutating Meta, returning true iff at least one
// Role=="user" && Kind==proto.KindText item would be emitted.
func userTextProducesUserTextItem(s, entrypoint string, sidechain bool) bool {
	if envelopes := paseoEnvelopes(s); envelopes != nil {
		for _, e := range envelopes {
			if (e.kind == "agent-message" || e.kind == "user-message") && strings.TrimSpace(e.body) != "" {
				return true
			}
		}
		return false
	}
	s = StripInterject(withoutT3CodeNote(s, entrypoint))
	s = dropTagged(caveatRe, "<local-command-caveat>", dropTagged(pastedRe, "pasted_content", StripSnapshot(dropTagged(ViewErrorsRe, "<persona-view-errors", s))))
	trimmed := legacyLarkAgent(strings.TrimSpace(s))
	if trimmed == "" {
		return false
	}
	if _, _, ok := CrossSession(trimmed); ok {
		return true
	}
	if teammateRe.FindStringSubmatch(trimmed) != nil {
		return true
	}
	if strings.HasPrefix(trimmed, "<bash-input>") {
		return true
	}
	if strings.HasPrefix(trimmed, "<bash-stdout>") || strings.HasPrefix(trimmed, "<bash-stderr>") {
		return false
	}
	if strings.HasPrefix(trimmed, "<command-name>") || strings.HasPrefix(trimmed, "<command-message>") {
		name := firstTag(trimmed, "command-name")
		args := firstTag(trimmed, "command-args")
		if name == "/effort" && isUltracodeCommand(args) && !sidechain {
			return false
		}
		if strings.TrimSpace(name) == "/compact" {
			return false
		}
		return true
	}
	if strings.HasPrefix(trimmed, "<local-command-stdout>") || strings.HasPrefix(trimmed, "<local-command-stderr>") {
		return false
	}
	if strings.HasPrefix(trimmed, "<task-notification>") {
		return false
	}
	if trimmed == "[Request interrupted by user]" || trimmed == "[Request interrupted by user for tool use]" {
		return false
	}
	text := tagRe.ReplaceAllStringFunc(trimmed, func(m string) string {
		if strings.HasPrefix(m, "<system-reminder>") {
			return ""
		}
		return m
	})
	return strings.TrimSpace(StripAutomaticPromptContext(text)) != ""
}

// scanSkippedUserTopLevel scans the top-level object of a skipped large user line for
// type, isSidechain, isMeta, isCompactSummary, entrypoint, and the raw byte spans of
// "origin" and "message".
func scanSkippedUserTopLevel(line []byte) (typ []byte, sidechain, isMeta, isCompact bool, entrypoint string, originStart, originEnd, msgStart, msgEnd int, ok bool) {
	originStart, originEnd = -1, -1
	msgStart, msgEnd = -1, -1
	i := skipJSONSpace(line, 0)
	if i >= len(line) || line[i] != '{' {
		return nil, false, false, false, "", -1, -1, -1, -1, false
	}
	i++
	for {
		i = skipJSONSpace(line, i)
		if i >= len(line) {
			return nil, false, false, false, "", -1, -1, -1, -1, false
		}
		if line[i] == '}' {
			return typ, sidechain, isMeta, isCompact, entrypoint, originStart, originEnd, msgStart, msgEnd, true
		}
		if line[i] == ',' {
			i++
			continue
		}
		if line[i] != '"' {
			return nil, false, false, false, "", -1, -1, -1, -1, false
		}
		keyEnd := fastJSONStringEnd(line, i)
		if keyEnd < 0 {
			return nil, false, false, false, "", -1, -1, -1, -1, false
		}
		key := line[i+1 : keyEnd]
		i = skipJSONSpace(line, keyEnd+1)
		if i >= len(line) || line[i] != ':' {
			return nil, false, false, false, "", -1, -1, -1, -1, false
		}
		i = skipJSONSpace(line, i+1)
		if i >= len(line) {
			return nil, false, false, false, "", -1, -1, -1, -1, false
		}
		switch line[i] {
		case '"':
			valEnd := fastJSONStringEnd(line, i)
			if valEnd < 0 {
				return nil, false, false, false, "", -1, -1, -1, -1, false
			}
			switch {
			case bytes.Equal(key, sdkFastKeyType):
				typ = line[i+1 : valEnd]
			case bytes.Equal(key, sdkFastKeyEntrypoint):
				entrypoint = decodeJSONSimpleString(line[i:valEnd+1], line[i+1:valEnd])
			}
			i = valEnd + 1
		case '{', '[':
			valEnd := skipJSONComposite(line, i)
			if valEnd < 0 {
				return nil, false, false, false, "", -1, -1, -1, -1, false
			}
			switch {
			case bytes.Equal(key, sdkFastKeyMessage):
				msgStart, msgEnd = i, valEnd
			case bytes.Equal(key, sdkFastKeyOrigin):
				originStart, originEnd = i, valEnd
			}
			i = valEnd
		default:
			start := i
			for i < len(line) && line[i] != ',' && line[i] != '}' && line[i] != ' ' && line[i] != '\t' && line[i] != '\n' && line[i] != '\r' {
				i++
			}
			val := line[start:i]
			switch {
			case bytes.Equal(key, sdkFastKeyIsSidechain):
				sidechain = bytes.Equal(val, sdkFastValTrue)
			case bytes.Equal(key, sdkFastKeyIsMeta):
				isMeta = bytes.Equal(val, sdkFastValTrue)
			case bytes.Equal(key, sdkFastKeyIsCompact):
				isCompact = bytes.Equal(val, sdkFastValTrue)
			}
		}
	}
}

// findTopLevelJSONField finds the last value span [valStart, valEnd) for an unescaped key
// inside the JSON object at line[objStart:objEnd].
func findTopLevelJSONField(line []byte, objStart, objEnd int, target []byte) (int, int, bool) {
	i := skipJSONSpaceRange(line, objStart, objEnd)
	if i >= objEnd || line[i] != '{' {
		return 0, 0, false
	}
	i++
	var foundStart, foundEnd int
	found := false
	for {
		i = skipJSONSpaceRange(line, i, objEnd)
		if i >= objEnd {
			return 0, 0, false
		}
		if line[i] == '}' {
			return foundStart, foundEnd, found
		}
		if line[i] == ',' {
			i++
			continue
		}
		if line[i] != '"' {
			return 0, 0, false
		}
		keyEnd := fastJSONStringEnd(line, i)
		if keyEnd < 0 || keyEnd >= objEnd {
			return 0, 0, false
		}
		key := line[i+1 : keyEnd]
		i = skipJSONSpaceRange(line, keyEnd+1, objEnd)
		if i >= objEnd || line[i] != ':' {
			return 0, 0, false
		}
		i = skipJSONSpaceRange(line, i+1, objEnd)
		if i >= objEnd {
			return 0, 0, false
		}
		valStart := i
		var valEnd int
		switch line[i] {
		case '"':
			end := fastJSONStringEnd(line, i)
			if end < 0 || end >= objEnd {
				return 0, 0, false
			}
			valEnd = end + 1
		case '{', '[':
			end := skipJSONComposite(line, i)
			if end < 0 || end > objEnd {
				return 0, 0, false
			}
			valEnd = end
		default:
			for i < objEnd && line[i] != ',' && line[i] != '}' && line[i] != ' ' && line[i] != '\t' && line[i] != '\n' && line[i] != '\r' {
				i++
			}
			valEnd = i
		}
		if bytes.Equal(key, target) {
			foundStart, foundEnd, found = valStart, valEnd, true
		}
		i = valEnd
	}
}

func skipJSONSpaceRange(line []byte, i, limit int) int {
	for i < limit && (line[i] == ' ' || line[i] == '\t' || line[i] == '\r' || line[i] == '\n') {
		i++
	}
	return i
}

// scanContentBlockObject scans a single JSON object element inside message.content in one
// pass, extracting only its direct "type", "tool_use_id", and raw JSON "text" span while
// skipping nested "content" / "source" payloads without decoding them.
func scanContentBlockObject(line []byte, objStart, limit int) (typRaw, typInner, idRaw, idInner, textRaw []byte, next int) {
	i := objStart + 1 // caller verified line[objStart] == '{'
	for {
		i = skipJSONSpaceRange(line, i, limit)
		if i >= limit {
			return nil, nil, nil, nil, nil, -1
		}
		if line[i] == '}' {
			return typRaw, typInner, idRaw, idInner, textRaw, i + 1
		}
		if line[i] == ',' {
			i++
			continue
		}
		if line[i] != '"' {
			return nil, nil, nil, nil, nil, -1
		}
		keyEnd := fastJSONStringEnd(line, i)
		if keyEnd < 0 || keyEnd >= limit {
			return nil, nil, nil, nil, nil, -1
		}
		key := line[i+1 : keyEnd]
		i = skipJSONSpaceRange(line, keyEnd+1, limit)
		if i >= limit || line[i] != ':' {
			return nil, nil, nil, nil, nil, -1
		}
		i = skipJSONSpaceRange(line, i+1, limit)
		if i >= limit {
			return nil, nil, nil, nil, nil, -1
		}
		switch line[i] {
		case '"':
			end := fastJSONStringEnd(line, i)
			if end < 0 || end >= limit {
				return nil, nil, nil, nil, nil, -1
			}
			switch {
			case bytes.Equal(key, sdkFastKeyType):
				typRaw, typInner = line[i:end+1], line[i+1:end]
			case bytes.Equal(key, sdkFastKeyToolUseID):
				idRaw, idInner = line[i:end+1], line[i+1:end]
			case bytes.Equal(key, sdkFastKeyText):
				textRaw = line[i : end+1]
			}
			i = end + 1
		case '{', '[':
			end := skipJSONComposite(line, i)
			if end < 0 || end > limit {
				return nil, nil, nil, nil, nil, -1
			}
			i = end
		default:
			for i < limit && line[i] != ',' && line[i] != '}' && line[i] != ' ' && line[i] != '\t' && line[i] != '\n' && line[i] != '\r' {
				i++
			}
			switch {
			case bytes.Equal(key, sdkFastKeyType):
				typRaw, typInner = nil, nil
			case bytes.Equal(key, sdkFastKeyToolUseID):
				idRaw, idInner = nil, nil
			case bytes.Equal(key, sdkFastKeyText):
				textRaw = nil
			}
		}
	}
}

// clearSDKPendingFromContentArray scans the JSON array at line[arrStart:arrEnd] (message.content)
// in a single pass, deleting each returned tool_result's tool_use_id from pending and clearing
// pending whenever a non-meta direct "text" block would emit a Role=="user" && Kind==proto.KindText
// item. Large tool_result content strings are skipped without decoding.
func clearSDKPendingFromContentArray(line []byte, arrStart, arrEnd int, entrypoint string, sidechain, isMeta bool, handbackCalls, pending map[string]bool) {
	i := skipJSONSpaceRange(line, arrStart+1, arrEnd)
	if i >= arrEnd || line[i] == ']' {
		return
	}
	for {
		if i >= arrEnd || len(pending) == 0 {
			return
		}
		switch line[i] {
		case '{':
			typRaw, typInner, idRaw, idInner, textRaw, elemEnd := scanContentBlockObject(line, i, arrEnd)
			if elemEnd < 0 {
				return
			}
			if len(typInner) > 0 {
				isToolResult := bytes.Equal(typInner, sdkFastValToolResult)
				isText := !isMeta && bytes.Equal(typInner, sdkFastValText)
				if !isToolResult && !isText && bytes.IndexByte(typInner, '\\') >= 0 {
					decoded := decodeJSONSimpleString(typRaw, typInner)
					isToolResult = decoded == "tool_result"
					isText = !isMeta && decoded == "text"
				}
				if isToolResult {
					if len(idInner) > 0 {
						id := decodeJSONSimpleString(idRaw, idInner)
						if id != "" {
							if handbackCalls[id] {
								delete(handbackCalls, id)
							} else {
								delete(pending, id)
							}
						}
					}
				} else if isText && len(textRaw) > 2 && rawUserTextClearsSDKPending(textRaw, entrypoint, sidechain) {
					clear(pending)
					return
				}
			}
			i = elemEnd
		case '"':
			end := fastJSONStringEnd(line, i)
			if end < 0 || end >= arrEnd {
				return
			}
			i = end + 1
		case '[':
			end := skipJSONComposite(line, i)
			if end < 0 || end > arrEnd {
				return
			}
			i = end
		default:
			for i < arrEnd && line[i] != ',' && line[i] != ']' {
				i++
			}
		}
		i = skipJSONSpaceRange(line, i, arrEnd)
		if i >= arrEnd || line[i] == ']' {
			return
		}
		if line[i] != ',' {
			return
		}
		i = skipJSONSpaceRange(line, i+1, arrEnd)
	}
}
