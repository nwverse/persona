package ai

import (
	"cmp"
	"math"
	"strings"
)

// outputBreakdown tracks how an upstream reply spent its output budget between
// thinking/reasoning and answer text. It stores only token and rune counts—never
// any prompt, thinking, or answer text—so truncation logs remain content-free.
type outputBreakdown struct {
	reportedThinking int  // exact thinking/reasoning tokens from provider usage metadata
	reportedAnswer   int  // exact answer tokens when reported separately (e.g. Gemini)
	hasAnswerTokens  bool // true when reportedAnswer is authoritative rather than derived by subtraction
	thinkingRunes    int  // rune count across thinking/reasoning blocks or deltas
	answerRunes      int  // rune count across answer text blocks or deltas
}

// truncationBreakdown resolves thinking vs. answer tokens and how they were obtained:
//   - "usage": provider usage metadata reported reasoning/thinking tokens directly
//   - "blocks": output_tokens split proportionally from observed thinking/text rune counts
//   - "unknown": neither usage breakdown nor block lengths were available
func truncationBreakdown(outputTokens int, b outputBreakdown) (thinking, answer int, source string) {
	if b.reportedThinking > 0 {
		if b.hasAnswerTokens {
			return b.reportedThinking, max(0, b.reportedAnswer), "usage"
		}
		if outputTokens > 0 {
			return b.reportedThinking, max(0, outputTokens-b.reportedThinking), "usage"
		}
		return b.reportedThinking, 0, "usage"
	}
	totalRunes := b.thinkingRunes + b.answerRunes
	if outputTokens > 0 && totalRunes > 0 {
		if b.thinkingRunes == 0 {
			return 0, outputTokens, "blocks"
		}
		if b.answerRunes == 0 {
			return outputTokens, 0, "blocks"
		}
		t := int(math.Round(float64(outputTokens) * float64(b.thinkingRunes) / float64(totalRunes)))
		if t == 0 {
			t = 1
		} else if t >= outputTokens && outputTokens > 1 {
			t = outputTokens - 1
		}
		return t, max(0, outputTokens-t), "blocks"
	}
	if b.hasAnswerTokens && b.reportedAnswer > 0 {
		return 0, b.reportedAnswer, "usage"
	}
	return 0, 0, "unknown"
}

func logTruncatedReply(api, model string, maxTokens int, disableThinking bool, reply Reply, b outputBreakdown) {
	thinking, answer, source := truncationBreakdown(reply.Usage.OutputTokens, b)
	logf("ai: reply truncated api=%s model=%s max_tokens=%d output_tokens=%d thinking_tokens=%d answer_tokens=%d breakdown=%s disable_thinking=%t",
		cmp.Or(api, "messages"), cmp.Or(model, "unknown"), maxTokens, reply.Usage.OutputTokens, thinking, answer, source, disableThinking)
}

// unterminatedJSONStats summarizes the structural shape of a non-truncated reply
// whose JSON object never closed. It records only counts, byte offsets, and booleans—
// never any reply text, keys, or values—so diagnostic logs remain content-free.
type unterminatedJSONStats struct {
	textBytes        int
	firstBraceOffset int
	maxDepth         int
	endDepth         int
	inString         bool
	quoteCount       int
}

// analyzeUnterminatedJSON mirrors FirstObject's scan from the first '{' to record
// structural depth and string-state metrics without retaining any content.
func analyzeUnterminatedJSON(s string) unterminatedJSONStats {
	stats := unterminatedJSONStats{
		textBytes:        len(s),
		firstBraceOffset: strings.IndexByte(s, '{'),
	}
	if stats.firstBraceOffset < 0 {
		return stats
	}
	depth, inStr, esc := 0, false, false
	for i := stats.firstBraceOffset; i < len(s); i++ {
		ch := s[i]
		switch {
		case esc:
			esc = false
		case ch == '\\' && inStr:
			esc = true
		case ch == '"':
			inStr = !inStr
			stats.quoteCount++
		case inStr:
		case ch == '{':
			depth++
			if depth > stats.maxDepth {
				stats.maxDepth = depth
			}
		case ch == '}':
			depth--
			if depth == 0 {
				stats.endDepth = 0
				stats.inString = inStr
				return stats
			}
		}
	}
	stats.endDepth = depth
	stats.inString = inStr
	return stats
}

func logUnterminatedJSON(api, model string, maxTokens int, disableThinking bool, reply Reply) {
	stats := analyzeUnterminatedJSON(reply.Text)
	logf("ai: unterminated json reply api=%s model=%s max_tokens=%d output_tokens=%d text_bytes=%d first_brace_offset=%d max_depth=%d end_depth=%d in_string=%t quote_count=%d disable_thinking=%t",
		cmp.Or(api, "messages"), cmp.Or(model, "unknown"), maxTokens, reply.Usage.OutputTokens,
		stats.textBytes, stats.firstBraceOffset, stats.maxDepth, stats.endDepth, stats.inString, stats.quoteCount, disableThinking)
}
