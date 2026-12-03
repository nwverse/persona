package ai

import (
	"encoding/json"
	"strings"
	"sync"
	"time"
)

const (
	messagesEffortCompatTTL   = time.Hour
	messagesEffortCompatLimit = 128
)

// MessagesClaudeModel reports whether model identifies a Claude-family model whose Messages API accepts
// Anthropic thinking controls (thinking.disabled, or the model-specific sonnet-5-5 / low-effort fallback).
// Non-Claude models behind an Anthropic-compatible gateway return false so they never receive an unsupported
// thinking.disabled object.
func MessagesClaudeModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return false
	}
	if strings.Contains(m, "sonnet-5-5") || messagesThinkingDisabledUnsupported(m) {
		return true
	}
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	return m == "claude" || strings.HasPrefix(m, "claude-") || strings.HasPrefix(m, "claude_") ||
		strings.Contains(m, ".claude-") || strings.Contains(m, ".claude_")
}

// MessagesLowestEffort returns the weakest valid Messages output_config.effort level present in efforts,
// or "" when none of low/medium/high/xhigh/max is listed.
func MessagesLowestEffort(efforts []string) string {
	for _, level := range []string{"low", "medium", "high", "xhigh", "max"} {
		for _, candidate := range efforts {
			if strings.EqualFold(strings.TrimSpace(candidate), level) {
				return level
			}
		}
	}
	return ""
}

func containsEffortFold(efforts []string, target string) bool {
	target = strings.TrimSpace(target)
	for _, candidate := range efforts {
		if strings.EqualFold(strings.TrimSpace(candidate), target) {
			return true
		}
	}
	return false
}

// messagesEffortForRequest resolves the Messages effort for one call, combining Request.DisableThinking with
// the model's declared capabilities (ModelNoEffort / ModelEfforts) and Claude vs non-Claude support.
func messagesEffortForRequest(cfg Config, r Request) string {
	effort := effortForRequest(cfg.ReasoningEffort, r)
	if effort == "" || cfg.ModelNoEffort {
		return ""
	}
	if ChatNoThinking(effort) {
		if MessagesClaudeModel(cfg.Model) {
			return "off"
		}
		return MessagesLowestEffort(cfg.ModelEfforts)
	}
	if len(cfg.ModelEfforts) > 0 && !containsEffortFold(cfg.ModelEfforts, effort) {
		return ""
	}
	return effort
}

// normalizeMessagesEffortKey collapses off/none/disabled to one key so all spellings of "off" share a cache entry.
func normalizeMessagesEffortKey(effort string) string {
	normalized := strings.ToLower(strings.TrimSpace(effort))
	if ChatNoThinking(normalized) {
		return "off"
	}
	return normalized
}

// messagesEffortCompatibility separates a gateway that rejects thinking/output_config as a whole field from one
// that rejects only a specific effort value (such as "off" / "none").
type messagesEffortCompatibility struct {
	allUntil time.Time
	efforts  map[string]time.Time
}

func (e *messagesEffortCompatibility) latestUntil() time.Time {
	latest := e.allUntil
	for _, until := range e.efforts {
		if until.After(latest) {
			latest = until
		}
	}
	return latest
}

func (e *messagesEffortCompatibility) prune(current time.Time) bool {
	for k, until := range e.efforts {
		if !until.After(current) {
			delete(e.efforts, k)
		}
	}
	return e.allUntil.After(current) || len(e.efforts) > 0
}

type messagesEffortCache struct {
	mu      sync.Mutex
	entries map[string]*messagesEffortCompatibility
}

var processMessagesEffortCache messagesEffortCache

func messagesEffortCacheKey(baseURL, key, model, viaMachine string) string {
	return gateKeyFor("messages", baseURL, key) + "\x00" + viaMachine + "\x00" + model
}

func (c *messagesEffortCache) omitMessagesEffort(key, effort string) bool {
	effortKey := normalizeMessagesEffortKey(effort)
	if effortKey == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return false
	}
	current := now()
	if !entry.prune(current) {
		delete(c.entries, key)
		return false
	}
	if entry.allUntil.After(current) {
		return true
	}
	if until, ok := entry.efforts[effortKey]; ok && until.After(current) {
		return true
	}
	return false
}

func (c *messagesEffortCache) rememberMessagesEffortRejection(key, effort string, allEfforts bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]*messagesEffortCompatibility{}
	}
	current := now()
	for id, entry := range c.entries {
		if !entry.prune(current) {
			delete(c.entries, id)
		}
	}
	if _, exists := c.entries[key]; !exists && len(c.entries) >= messagesEffortCompatLimit {
		oldestID, oldest := "", current
		for id, entry := range c.entries {
			latest := entry.latestUntil()
			if oldestID == "" || latest.Before(oldest) {
				oldestID, oldest = id, latest
			}
		}
		delete(c.entries, oldestID)
	}
	entry := c.entries[key]
	if entry == nil {
		entry = &messagesEffortCompatibility{}
		c.entries[key] = entry
	}
	until := current.Add(messagesEffortCompatTTL)
	if allEfforts {
		entry.allUntil = until
		return
	}
	effortKey := normalizeMessagesEffortKey(effort)
	if effortKey == "" {
		entry.allUntil = until
		return
	}
	if entry.efforts == nil {
		entry.efforts = map[string]time.Time{}
	}
	entry.efforts[effortKey] = until
}

// OmitMessagesEffort reports whether this Messages connection/model already rejected thinking or output_config
// for the requested effort recently.
func OmitMessagesEffort(baseURL, key, model, viaMachine, effort string) bool {
	return processMessagesEffortCache.omitMessagesEffort(messagesEffortCacheKey(baseURL, key, model, viaMachine), effort)
}

// RememberMessagesEffortRejection caches a Messages gateway's explicit rejection of thinking or output_config
// for subsequent calls and probes. When allEfforts is false, only the rejected effort (e.g. "off") is suppressed.
func RememberMessagesEffortRejection(baseURL, key, model, viaMachine, effort string, allEfforts bool) {
	processMessagesEffortCache.rememberMessagesEffortRejection(messagesEffortCacheKey(baseURL, key, model, viaMachine), effort, allEfforts)
}

// MessagesRejectsEffort inspects an HTTP 400 body from a Messages request carrying thinking or output_config and
// reports whether the gateway rejected thinking/output_config/reasoning/effort (and whether the whole field was
// rejected, as opposed to a single unsupported effort value). Recognized error codes, policy ceilings, and
// unrelated 400s (such as prompt-too-long or other fields) always return (false, false).
func MessagesRejectsEffort(raw []byte) (rejected, allEfforts bool) {
	if HasRecognizedErrorCode(raw) {
		return false, false
	}
	var envelope struct {
		Error   json.RawMessage `json:"error"`
		Code    json.RawMessage `json:"code"`
		Param   json.RawMessage `json:"param"`
		Message json.RawMessage `json:"message"`
		Detail  []struct {
			Loc []any  `json:"loc"`
			Msg string `json:"msg"`
		} `json:"detail"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		text := string(raw)
		if messagesEffortFieldError(text, "") {
			return true, true
		}
		if messagesEffortValueError(text, "") {
			return true, false
		}
		return false, false
	}

	code := decodeErrorCode(envelope.Code)
	param := decodeErrorString(envelope.Param)
	message := decodeErrorString(envelope.Message)

	if len(envelope.Error) > 0 && string(envelope.Error) != "null" {
		var errorText string
		if json.Unmarshal(envelope.Error, &errorText) == nil && errorText != "" {
			message = errorText
		} else {
			current := envelope.Error
			for depth := 0; depth < 2 && len(current) > 0; depth++ {
				var nested struct {
					Error   json.RawMessage `json:"error"`
					Code    json.RawMessage `json:"code"`
					Param   json.RawMessage `json:"param"`
					Message json.RawMessage `json:"message"`
				}
				if json.Unmarshal(current, &nested) != nil {
					break
				}
				if c := decodeErrorCode(nested.Code); c != "" {
					code = c
				}
				if p := decodeErrorString(nested.Param); p != "" {
					param = p
				}
				if m := decodeErrorString(nested.Message); m != "" {
					message = m
				}
				if nestedText := decodeErrorString(nested.Error); nestedText != "" {
					message = nestedText
				}
				current = nested.Error
			}
		}
	}

	if chatReasoningCeilingCode(code) || strings.Contains(strings.ToLower(message), "reasoning_effort_above_ceiling") {
		return false, false
	}

	for _, detail := range envelope.Detail {
		for _, part := range detail.Loc {
			name, ok := part.(string)
			if !ok || !isMessagesEffortParam(name) {
				continue
			}
			if messagesEffortFieldError(detail.Msg, name) {
				return true, true
			}
			if messagesEffortValueError(detail.Msg, name) {
				return true, false
			}
		}
	}

	if param != "" && !isMessagesEffortParam(param) {
		return false, false
	}
	if !chatReasoningValueCode(code) && messagesEffortFieldError(message, param) {
		return true, true
	}
	if chatReasoningValueCode(code) {
		if isMessagesEffortParam(param) || messagesEffortValueError(message, param) {
			return true, false
		}
		return false, false
	}
	if messagesEffortValueError(message, param) {
		return true, false
	}
	return false, false
}

func isMessagesEffortParam(param string) bool {
	p := strings.ToLower(strings.TrimSpace(param))
	switch p {
	case "thinking", "output_config", "reasoning", "reasoning_effort", "effort":
		return true
	}
	return strings.HasPrefix(p, "thinking.") || strings.HasPrefix(p, "output_config.") || strings.HasPrefix(p, "reasoning.")
}

func isIdentByte(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_'
}

func splitLowerIdentTokens(lower string) []string {
	return strings.FieldsFunc(lower, func(r rune) bool { return !isIdentByte(r) })
}

func hasMessagesEffortWord(lower string) bool {
	for _, tok := range splitLowerIdentTokens(lower) {
		switch tok {
		case "thinking", "output_config", "reasoning_effort", "reasoning", "effort":
			return true
		}
	}
	return false
}

func messagesEffortFieldError(message, param string) bool {
	lower := strings.ToLower(message)
	if param != "" && !isMessagesEffortParam(param) {
		return false
	}
	if !isMessagesEffortParam(param) && !hasMessagesEffortWord(lower) {
		return false
	}
	for _, valueMarker := range []string{
		"unsupported value", "invalid value", "supported values", "allowed values", "valid values",
		"input should be", "not one of", "must be one of", "not a valid enum", "not a valid enumeration",
		"cannot be disabled", "cannot disable", "must be enabled", "reasoning_effort_above_ceiling",
	} {
		if strings.Contains(lower, valueMarker) {
			return false
		}
	}
	for _, fieldMarker := range []string{
		"unsupported parameter", "not supported parameter", "unknown parameter", "unrecognized parameter",
		"unrecognized request argument", "unknown field", "unrecognized field", "unexpected field",
		"extra inputs are not permitted", "additional properties are not allowed",
	} {
		if strings.Contains(lower, fieldMarker) {
			return true
		}
	}
	compact := strings.NewReplacer(`\`, "", `"`, "", `'`, "", " ", "", "\t", "", "\r", "", "\n", "").Replace(lower)
	for _, field := range []string{"thinking", "output_config", "reasoning_effort", "reasoning", "effort"} {
		if strings.Contains(compact, field+"isnotsupported") ||
			strings.Contains(compact, field+"isnotallowed") ||
			strings.Contains(compact, "doesnotsupport"+field) ||
			strings.Contains(compact, "doesntsupport"+field) {
			return true
		}
	}
	return false
}

func messagesEffortValueError(message, param string) bool {
	lower := strings.ToLower(message)
	if strings.Contains(lower, "reasoning_effort_above_ceiling") {
		return false
	}
	if param != "" && !isMessagesEffortParam(param) {
		return false
	}
	// Anchor A: error explicitly names thinking, output_config, reasoning, reasoning_effort, or effort.
	if isMessagesEffortParam(param) || hasMessagesEffortWord(lower) {
		for _, marker := range []string{
			"unsupported value", "invalid value", "supported values", "allowed values", "valid values",
			"not supported", "unsupported", "invalid", "cannot be disabled", "cannot disable", "must be enabled",
			"input should be", "not one of", "must be one of", "not a valid enum", "not a valid enumeration",
			"is not allowed", "not allowed",
		} {
			if strings.Contains(lower, marker) {
				return true
			}
		}
		return false
	}
	// Anchor B: gateways translating thinking/output_config to OpenAI reasoning_effort often omit the field name
	// in an Anthropic error envelope (e.g. "Unsupported value: 'none' is not supported with the 'gpt-6-astra' model.
	// Supported values are: 'low', 'medium', 'high', 'xhigh', and 'max'."). Match only when an explicit value/enum
	// error names at least two distinct effort vocabulary tokens including at least one concrete thinking level.
	hasValuePhrase := false
	for _, marker := range []string{
		"unsupported value", "invalid value", "supported values", "allowed values", "valid values",
		"input should be", "not one of", "must be one of", "not a valid enum", "not a valid enumeration",
	} {
		if strings.Contains(lower, marker) {
			hasValuePhrase = true
			break
		}
	}
	if !hasValuePhrase {
		return false
	}
	concreteSeen := map[string]bool{}
	offSeen := map[string]bool{}
	for _, tok := range splitLowerIdentTokens(lower) {
		switch tok {
		case "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "between_tools", "adaptive":
			concreteSeen[tok] = true
		case "none", "disabled", "enabled":
			offSeen[tok] = true
		}
	}
	return len(concreteSeen) >= 1 && len(concreteSeen)+len(offSeen) >= 2
}
