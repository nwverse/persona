package ai

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	responsesEffortCompatTTL   = time.Hour
	responsesEffortCompatLimit = 128
)

type responsesEffortCompatibility struct {
	noneUntil        time.Time
	offFallback      string
	offFallbackUntil time.Time
	efforts          map[string]time.Time
}

func (e *responsesEffortCompatibility) latestUntil() time.Time {
	latest := e.noneUntil
	if e.offFallbackUntil.After(latest) {
		latest = e.offFallbackUntil
	}
	for _, until := range e.efforts {
		if until.After(latest) {
			latest = until
		}
	}
	return latest
}

func (e *responsesEffortCompatibility) prune(current time.Time) bool {
	for k, until := range e.efforts {
		if !until.After(current) {
			delete(e.efforts, k)
		}
	}
	if !e.offFallbackUntil.After(current) {
		e.offFallback = ""
		e.offFallbackUntil = time.Time{}
	}
	return e.noneUntil.After(current) || len(e.efforts) > 0 || e.offFallbackUntil.After(current)
}

type responsesEffortCache struct {
	mu      sync.Mutex
	entries map[string]*responsesEffortCompatibility
}

var processResponsesEffortCache responsesEffortCache

func responsesEffortCacheKey(baseURL, key, model, viaMachine string) string {
	return gateKeyFor("responses", apiEndpoint(baseURL, "responses"), key) + "\x00" + viaMachine + "\x00" + normalizeGateModel(model)
}

func (c *responsesEffortCache) entryLocked(key string, current time.Time) *responsesEffortCompatibility {
	if c.entries == nil {
		c.entries = map[string]*responsesEffortCompatibility{}
	}
	for id, entry := range c.entries {
		if !entry.prune(current) {
			delete(c.entries, id)
		}
	}
	if _, exists := c.entries[key]; !exists && len(c.entries) >= responsesEffortCompatLimit {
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
		entry = &responsesEffortCompatibility{}
		c.entries[key] = entry
	}
	return entry
}

func (c *responsesEffortCache) omitOff(key string) bool {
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
	return entry.noneUntil.After(current)
}

func (c *responsesEffortCache) omitLevel(key, level string) bool {
	level = strings.ToLower(strings.TrimSpace(level))
	if level == "" {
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
	until, ok := entry.efforts[level]
	return ok && until.After(current)
}

func (c *responsesEffortCache) offFallback(key string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return ""
	}
	current := now()
	if !entry.prune(current) {
		delete(c.entries, key)
		return ""
	}
	if !entry.offFallbackUntil.After(current) {
		return ""
	}
	return entry.offFallback
}

func (c *responsesEffortCache) rememberOffRejection(key, fallback string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	current := now()
	entry := c.entryLocked(key, current)
	until := current.Add(responsesEffortCompatTTL)
	entry.noneUntil = until
	if fb := lowestChatEffort([]string{fallback}); fb != "" {
		entry.offFallback = fb
		entry.offFallbackUntil = until
	}
}

func (c *responsesEffortCache) rememberLevelRejection(key, level string) {
	level = strings.ToLower(strings.TrimSpace(level))
	if level == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	current := now()
	entry := c.entryLocked(key, current)
	if entry.efforts == nil {
		entry.efforts = map[string]time.Time{}
	}
	entry.efforts[level] = current.Add(responsesEffortCompatTTL)
}

func responsesOffFallback(cfg Config) string {
	if cfg.ModelNoEffort {
		return ""
	}
	return lowestChatEffort(cfg.ModelEfforts)
}

func responsesOffFallbackForRejection(cfg Config, raw []byte, streamMsg string, forbiddenOff bool) string {
	if cfg.ModelNoEffort {
		return ""
	}
	if fallback := lowestChatEffort(cfg.ModelEfforts); fallback != "" {
		return fallback
	}
	if len(raw) > 0 {
		if fallback := lowestChatEffort(supportedEffortsFromError(raw)); fallback != "" {
			return fallback
		}
	}
	if streamMsg != "" {
		if fallback := lowestChatEffort(supportedEffortsFromMessage(streamMsg)); fallback != "" {
			return fallback
		}
	}
	if forbiddenOff {
		return "low"
	}
	return ""
}

// KnownConnectionEfforts returns exact effort lists for models whose provider and API are known. A relay with
// the same model ID has its own capabilities. The settings page uses this same list as requests and probes.
func KnownConnectionEfforts(base, api string) map[string][]string {
	path := "responses"
	switch api {
	case "chat":
		path = "chat/completions"
	case "responses":
	default:
		return nil
	}
	u, err := url.Parse(apiEndpoint(base, path))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || !strings.EqualFold(u.Hostname(), "api.openai.com") ||
		(u.Port() != "" && u.Port() != "443") || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		u.Path != "/v1/"+path {
		return nil
	}
	return map[string][]string{"chat-latest": {"medium"}}
}

// ConnectionReasoningEffort leaves an unsupported saved effort to the provider default. Unknown models keep the
// request as configured so a compatible provider can apply it.
func ConnectionReasoningEffort(base, api, model, effort string) string {
	if supported := KnownConnectionEfforts(base, api)[model]; len(supported) > 0 {
		effort = strings.ToLower(strings.TrimSpace(effort))
		if !slices.Contains(supported, effort) {
			return ""
		}
	}
	return effort
}

// ResponsesRejectsOff checks an explicit Responses parameter error. Omitting a rejected Off is safe before a
// stream begins. Other values, unrelated parameter errors and provider policy errors keep their original result.
func ResponsesRejectsOff(raw []byte, effort string) bool {
	if !ChatNoThinking(effort) || HasRecognizedErrorCode(raw) {
		return false
	}
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Param   string `json:"param"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return false
	}
	problem := envelope.Error
	return responsesOffRejectionDetail(problem.Code, problem.Param, problem.Message)
}

// responsesStreamRejectsOff checks a pre-text Responses SSE error/response.failed payload rejecting
// reasoning.effort="none" so callers can fall back to the lowest supported tier or omit reasoning.
func responsesStreamRejectsOff(code, param, message, effort string) bool {
	if !ChatNoThinking(effort) || isRecognizedErrorCode(code) {
		return false
	}
	if isEffortForbiddenCode(code) && (param == "" || isMessagesEffortParam(param)) {
		return true
	}
	return responsesOffRejectionDetail(code, param, message)
}

func responsesRejectsFallbackEffort(raw []byte, effort string) bool {
	effort = strings.ToLower(strings.TrimSpace(effort))
	if effort == "" || ChatNoThinking(effort) || HasRecognizedErrorCode(raw) {
		return false
	}
	var parsed extractedMessagesError
	var probe messagesErrorObject
	if json.Unmarshal(raw, &probe) != nil {
		return false
	}
	parsed.collectObject(raw, 0)
	if parsed.hasRecognizedCode || parsed.hasCeiling {
		return false
	}
	for _, msg := range parsed.candidates() {
		if responsesFallbackRejectionDetail(parsed.code, parsed.param, msg, effort) {
			return true
		}
	}
	for _, detail := range parsed.details {
		for _, part := range detail.Loc {
			if name, ok := part.(string); ok && isMessagesEffortParam(name) {
				if responsesFallbackRejectionDetail(parsed.code, name, detail.Msg, effort) {
					return true
				}
			}
		}
	}
	return false
}

func responsesStreamRejectsFallbackEffort(code, param, message, effort string) bool {
	effort = strings.ToLower(strings.TrimSpace(effort))
	if effort == "" || ChatNoThinking(effort) || isRecognizedErrorCode(code) {
		return false
	}
	return responsesFallbackRejectionDetail(code, param, message, effort)
}

func responsesFallbackRejectionDetail(code, param, message, effort string) bool {
	msg := strings.ToLower(strings.TrimSpace(message))
	if msg == "" || strings.Contains(msg, "ceiling") {
		return false
	}
	c := strings.ToLower(strings.TrimSpace(code))
	if chatReasoningCeilingCode(c) {
		return false
	}
	p := strings.ToLower(strings.TrimSpace(param))
	if p != "" && !isMessagesEffortParam(p) {
		return false
	}
	hasValueMarker := c == "unsupported_value" || c == "invalid_value" || c == "invalid_request_error" ||
		strings.Contains(msg, "unsupported value") || strings.Contains(msg, "invalid value") ||
		strings.Contains(msg, "supported values") || strings.Contains(msg, "not supported") ||
		strings.Contains(msg, "input should be") || strings.Contains(msg, "must be one of") ||
		strings.Contains(msg, "not one of") || strings.Contains(msg, "is invalid")
	if !hasValueMarker {
		return false
	}
	if p != "" {
		return true
	}
	mentionsEffort := strings.Contains(msg, "'"+effort+"'") || strings.Contains(msg, `"`+effort+`"`)
	return mentionsEffort && (strings.Contains(msg, "reasoning") || len(supportedEffortsFromMessage(msg)) > 0)
}

func responsesOffRejectionDetail(code, param, message string) bool {
	msg := strings.ToLower(strings.TrimSpace(message))
	if msg == "" || strings.Contains(msg, "ceiling") {
		return false
	}
	c := strings.ToLower(strings.TrimSpace(code))
	if chatReasoningCeilingCode(c) {
		return false
	}
	p := strings.ToLower(strings.TrimSpace(param))
	if p == "reasoning.effort" {
		return (c == "unsupported_value" || c == "invalid_value" || c == "invalid_request_error") && strings.Contains(msg, "none")
	}
	if p != "" {
		return false
	}
	// Relays and SSE response.failed events often omit param ("reasoning.effort") and send a generic error code.
	// Require an explicit unsupported-value rejection naming "none" alongside supported reasoning tiers or reasoning.
	mentionsNone := strings.Contains(msg, "'none'") || strings.Contains(msg, `"none"`)
	mentionsReasoning := strings.Contains(msg, "reasoning") ||
		strings.Contains(msg, "'low'") || strings.Contains(msg, `"low"`) ||
		strings.Contains(msg, "'medium'") || strings.Contains(msg, `"medium"`)
	return mentionsNone && mentionsReasoning &&
		(strings.Contains(msg, "unsupported value") || strings.Contains(msg, "invalid value") || c == "unsupported_value" || c == "invalid_value") &&
		strings.Contains(msg, "not supported")
}
