package promisecheck

import (
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

var listMarker = lazyre.New(`^(?:[0-9]+[.)、]\s*|[-*]\s+)(.+)$`)                                                                                                                                                                                   // i18n-ignore: list punctuation
var listOwner = lazyre.New(`(?i)我(?:们)?(?:接下来|将|会|来|负责|待办|要|的待办|的下一步|补做|继续|计划|还需|再)|待我|\b(?:i|we)(?:['’]ll| will| need to| plan to)\b|\b(?:my|our) (?:next steps|to-do)\b|私(?:たち)?が|こちらで`)                                                        // i18n-ignore: first-person commitments
var listExcluded = lazyre.New(`(?i)你|您|用户|出行前待办|主管|对方|他人|方案|选项|对比|备选|已完成|已处理|今日完成|做完|\b(?:you|your|supervisor|agent|options?|alternatives?|comparison|completed|done|finished|example|not)\b|あなた|ユーザー|上司|報告|提案|選択肢|比較|案[A-ZＡ-Ｚ]|完了|済み|しません|[?？]`) // i18n-ignore: non-commitment headings

func reminderTurn(items []proto.Item) bool {
	for _, it := range items {
		if it.From == "promise_check" || it.Source != nil && it.Source.ConversationID == "promise_check" {
			return true
		}
	}
	return false
}

// Only an adjacent, unquoted lead-in can own a block. Never carry ownership
// across a different heading, a quotation or a code fence.
func listPromises(reply string) []string {
	var result, block []string
	unique := make(map[string]bool)
	flush := func() {
		if len(block) >= 2 {
			for _, item := range block {
				if !unique[item] {
					unique[item] = true
					result = append(result, item)
				}
			}
		}
		block = nil
	}
	owned, fenced := false, false
	for _, raw := range strings.Split(reply, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			fenced = !fenced
			owned = false
			flush()
			continue
		}
		if fenced || strings.HasPrefix(line, ">") || strings.HasPrefix(raw, "    ") || strings.HasPrefix(raw, "\t") {
			flush()
			owned = false
			continue
		}
		if match := listMarker.FindStringSubmatch(line); match != nil {
			if owned {
				item := strings.ToLower(strings.Join(strings.Fields(match[1]), " "))
				block = append(block, item)
			}
			continue
		}
		flush()
		lead := strings.ToLower(promiseUnquoted(line))
		owned = listOwner.MatchString(lead) && !listExcluded.MatchString(line) &&
			!conditionalPromisePattern.MatchString(lead) && !promiseNegated(lead)
	}
	flush()
	return result
}
