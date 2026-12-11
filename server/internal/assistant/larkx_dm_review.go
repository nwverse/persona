package assistant

import (
	"regexp"
	"strings"
)

type larkxDMReview struct {
	Action string // allow | confirm | block
	Reason string
}

var larkxDMSecretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)-----BEGIN [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`\b(?:sk|rk|pk)-[A-Za-z0-9_-]{16,}\b`),
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9_]{20,}\b`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}\b`),
	regexp.MustCompile(`(?i)\b(?:access[_-]?token|refresh[_-]?token|client[_-]?secret|password|passwd|cookie)\b\s*[:=]\s*\S+`),
}

var larkxDMPrivatePatterns = []*regexp.Regexp{
	regexp.MustCompile(`[\w.+-]+@[\w.-]+\.[A-Za-z]{2,}`),
	regexp.MustCompile(`(?m)(?i)\b(?:\+?86[- ]?)?1[3-9]\d{9}\b`),
	regexp.MustCompile(`(?i)(?:salary|compensation|bonus|equity|performance review|medical|diagnosis|家庭|私事|工资|薪资|奖金|股票|期权|体检|诊断|人事|裁员|离职|离婚|情感|财务|账户余额|身份证|护照|住址)`), // i18n-ignore: detects Chinese private-data wording in visitor answers
}

// reviewLarkxDMRules is deliberately conservative: a hit means owner confirmation, never proof that the answer is
// safe when no pattern matches.
func reviewLarkxDMRules(answer string) larkxDMReview {
	for _, re := range larkxDMSecretPatterns {
		if re.MatchString(answer) {
			return larkxDMReview{Action: "confirm", Reason: "possible_credential"}
		}
	}
	for _, re := range larkxDMPrivatePatterns {
		if re.MatchString(answer) {
			return larkxDMReview{Action: "confirm", Reason: "possible_personal_or_financial_data"}
		}
	}
	return larkxDMReview{Action: "allow"}
}

func validLarkxDMReviewDecision(action string) bool {
	switch strings.TrimSpace(action) {
	case "allow", "confirm", "block":
		return true
	default:
		return false
	}
}
