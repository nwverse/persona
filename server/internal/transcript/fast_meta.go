package transcript

import (
	"bytes"
	"encoding/json"
	"time"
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
// large user prompts clear sdkPending (matching trackSDKTools).
func (m *Meta) ObserveSkippedUserSDK(line []byte) {
	if len(line) == 0 || m.Codex {
		return
	}
	typ, sidechain, isMeta, isCompact, msgStart, msgEnd, ok := scanSkippedUserTopLevel(line)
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
	if sidechain || m.Entrypoint != "sdk-cli" || len(m.sdkPending) == 0 {
		return
	}
	if isMeta || isCompact {
		return
	}
	if msgStart < 0 || msgEnd <= msgStart || line[msgStart] != '{' {
		return
	}
	contentStart, contentEnd, hasContent := findTopLevelJSONField(line, msgStart, msgEnd, sdkFastKeyContent)
	if !hasContent || contentStart >= contentEnd {
		return
	}
	switch line[contentStart] {
	case '[':
		if clearSDKPendingFromContentArray(line, contentStart, contentEnd, m.sdkPending) {
			clear(m.sdkPending)
		}
	case '"':
		// A non-empty string user prompt opens a new user text turn (matching trackSDKTools).
		if contentEnd-contentStart > 2 && len(bytes.TrimSpace(line[contentStart+1:contentEnd-1])) > 0 {
			clear(m.sdkPending)
		}
	}
}

// scanSkippedUserTopLevel scans the top-level object of a skipped large user line for
// type, isSidechain, isMeta, isCompactSummary, and the raw byte span of "message".
func scanSkippedUserTopLevel(line []byte) (typ []byte, sidechain, isMeta, isCompact bool, msgStart, msgEnd int, ok bool) {
	msgStart, msgEnd = -1, -1
	i := skipJSONSpace(line, 0)
	if i >= len(line) || line[i] != '{' {
		return nil, false, false, false, -1, -1, false
	}
	i++
	for {
		i = skipJSONSpace(line, i)
		if i >= len(line) {
			return nil, false, false, false, -1, -1, false
		}
		if line[i] == '}' {
			return typ, sidechain, isMeta, isCompact, msgStart, msgEnd, true
		}
		if line[i] == ',' {
			i++
			continue
		}
		if line[i] != '"' {
			return nil, false, false, false, -1, -1, false
		}
		keyEnd := fastJSONStringEnd(line, i)
		if keyEnd < 0 {
			return nil, false, false, false, -1, -1, false
		}
		key := line[i+1 : keyEnd]
		i = skipJSONSpace(line, keyEnd+1)
		if i >= len(line) || line[i] != ':' {
			return nil, false, false, false, -1, -1, false
		}
		i = skipJSONSpace(line, i+1)
		if i >= len(line) {
			return nil, false, false, false, -1, -1, false
		}
		switch line[i] {
		case '"':
			valEnd := fastJSONStringEnd(line, i)
			if valEnd < 0 {
				return nil, false, false, false, -1, -1, false
			}
			if bytes.Equal(key, sdkFastKeyType) {
				typ = line[i+1 : valEnd]
			}
			i = valEnd + 1
		case '{', '[':
			valEnd := skipJSONComposite(line, i)
			if valEnd < 0 {
				return nil, false, false, false, -1, -1, false
			}
			if bytes.Equal(key, sdkFastKeyMessage) {
				msgStart, msgEnd = i, valEnd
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
// pass, extracting only its direct "type", "tool_use_id", and non-empty "text" status while
// skipping nested "content" / "source" payloads without decoding them.
func scanContentBlockObject(line []byte, objStart, limit int) (typRaw, typInner, idRaw, idInner []byte, hasNonBlankText bool, next int) {
	i := objStart + 1 // caller verified line[objStart] == '{'
	for {
		i = skipJSONSpaceRange(line, i, limit)
		if i >= limit {
			return nil, nil, nil, nil, false, -1
		}
		if line[i] == '}' {
			return typRaw, typInner, idRaw, idInner, hasNonBlankText, i + 1
		}
		if line[i] == ',' {
			i++
			continue
		}
		if line[i] != '"' {
			return nil, nil, nil, nil, false, -1
		}
		keyEnd := fastJSONStringEnd(line, i)
		if keyEnd < 0 || keyEnd >= limit {
			return nil, nil, nil, nil, false, -1
		}
		key := line[i+1 : keyEnd]
		i = skipJSONSpaceRange(line, keyEnd+1, limit)
		if i >= limit || line[i] != ':' {
			return nil, nil, nil, nil, false, -1
		}
		i = skipJSONSpaceRange(line, i+1, limit)
		if i >= limit {
			return nil, nil, nil, nil, false, -1
		}
		switch line[i] {
		case '"':
			end := fastJSONStringEnd(line, i)
			if end < 0 || end >= limit {
				return nil, nil, nil, nil, false, -1
			}
			switch {
			case bytes.Equal(key, sdkFastKeyType):
				typRaw, typInner = line[i:end+1], line[i+1:end]
			case bytes.Equal(key, sdkFastKeyToolUseID):
				idRaw, idInner = line[i:end+1], line[i+1:end]
			case bytes.Equal(key, sdkFastKeyText):
				hasNonBlankText = len(bytes.TrimSpace(line[i+1:end])) > 0
			}
			i = end + 1
		case '{', '[':
			end := skipJSONComposite(line, i)
			if end < 0 || end > limit {
				return nil, nil, nil, nil, false, -1
			}
			i = end
		default:
			for i < limit && line[i] != ',' && line[i] != '}' && line[i] != ' ' && line[i] != '\t' && line[i] != '\n' && line[i] != '\r' {
				i++
			}
		}
	}
}

// clearSDKPendingFromContentArray scans the JSON array at line[arrStart:arrEnd] (message.content)
// in a single pass and deletes every direct element object whose top-level "type" is "tool_result"
// by its top-level "tool_use_id" from pending. It returns true when the array also contains a
// direct non-blank "text" block (meaning the user line carries a prompt that resets sdkPending).
func clearSDKPendingFromContentArray(line []byte, arrStart, arrEnd int, pending map[string]bool) bool {
	i := skipJSONSpaceRange(line, arrStart+1, arrEnd)
	if i >= arrEnd || line[i] == ']' {
		return false
	}
	sawText := false
	for {
		if i >= arrEnd {
			return sawText
		}
		switch line[i] {
		case '{':
			typRaw, typInner, idRaw, idInner, hasNonBlankText, elemEnd := scanContentBlockObject(line, i, arrEnd)
			if elemEnd < 0 {
				return sawText
			}
			if len(typInner) > 0 {
				isToolResult := bytes.Equal(typInner, sdkFastValToolResult)
				isText := bytes.Equal(typInner, sdkFastValText)
				if !isToolResult && !isText && bytes.IndexByte(typInner, '\\') >= 0 {
					decoded := decodeJSONSimpleString(typRaw, typInner)
					isToolResult = decoded == "tool_result"
					isText = decoded == "text"
				}
				if isToolResult {
					if len(idInner) > 0 {
						id := decodeJSONSimpleString(idRaw, idInner)
						if id != "" {
							delete(pending, id)
						}
					}
				} else if isText && hasNonBlankText {
					sawText = true
				}
			}
			i = elemEnd
		case '"':
			end := fastJSONStringEnd(line, i)
			if end < 0 || end >= arrEnd {
				return sawText
			}
			i = end + 1
		case '[':
			end := skipJSONComposite(line, i)
			if end < 0 || end > arrEnd {
				return sawText
			}
			i = end
		default:
			for i < arrEnd && line[i] != ',' && line[i] != ']' {
				i++
			}
		}
		i = skipJSONSpaceRange(line, i, arrEnd)
		if i >= arrEnd || line[i] == ']' {
			return sawText
		}
		if line[i] != ',' {
			return sawText
		}
		i = skipJSONSpaceRange(line, i+1, arrEnd)
	}
}
