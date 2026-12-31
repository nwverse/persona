package entry

import (
	"strconv"
	"strings"
)

// DailyPromptAtLeast reports whether a daily prompt version ("daily/9") is n or later.
func DailyPromptAtLeast(prompt string, n int) bool {
	v, ok := strings.CutPrefix(prompt, "daily/")
	if !ok {
		return false
	}
	i, err := strconv.Atoi(v)
	return err == nil && i >= n
}

// OriginVersionDailyAtLeast strips a ruleset suffix before comparing the daily version.
func OriginVersionDailyAtLeast(originVersion string, n int) bool {
	prompt, _, _ := strings.Cut(strings.TrimSpace(originVersion), "@")
	return DailyPromptAtLeast(prompt, n)
}
