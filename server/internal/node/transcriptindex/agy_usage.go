package transcriptindex

import (
	"math"
	"strconv"
	"strings"
)

const agyMinCatalogWindow = 1024

// ParseAgyModelWindow parses an optional context window token count from `agy models` output.
func ParseAgyModelWindow(raw string) int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	lower := strings.ToLower(s)
	for _, prefix := range []string{"context_window=", "context_window:", "context=", "context:", "window=", "window:", "ctx=", "ctx:"} {
		if after, ok := strings.CutPrefix(lower, prefix); ok {
			lower = strings.TrimSpace(after)
			break
		}
	}
	lower = strings.TrimSuffix(lower, "tokens")
	lower = strings.TrimSpace(lower)
	lower = strings.ReplaceAll(lower, ",", "")
	lower = strings.ReplaceAll(lower, "_", "")
	if lower == "" {
		return 0
	}
	mult := 1
	switch lower[len(lower)-1] {
	case 'k':
		mult = 1_000
		lower = lower[:len(lower)-1]
	case 'm':
		mult = 1_000_000
		lower = lower[:len(lower)-1]
	}
	if lower == "" {
		return 0
	}
	for _, r := range lower {
		if r < '0' || r > '9' {
			return 0
		}
	}
	n, err := strconv.Atoi(lower)
	if err != nil || n <= 0 || n > math.MaxInt/mult {
		return 0
	}
	w := n * mult
	if w < agyMinCatalogWindow {
		return 0
	}
	return w
}
