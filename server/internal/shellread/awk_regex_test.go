package shellread

import (
	"fmt"
	"testing"

	"pgregory.net/rapid"
)

func TestAwkPosixBracketRegexFalsePositives(t *testing.T) {
	allowed := [][]string{
		{"awk", `/[[:alnum:]_/-]+/ {print}`},
		{"awk", `$1 ~ /[[:space:]/]+/ {print $2}`},
		{"awk", `{gsub(/[[:punct:]/]+/, "_"); print}`},
		{"awk", `{split($0, a, /[[:space:]/]+/); print a[1]}`},
		{"awk", `/[^]/]+/ {print}`},
		{"awk", `/[][a-z/]+/ {print}`},
		{"awk", `/[[:alpha:]][[:digit:]/]+/ {print $0}`},
		{"awk", `/[[.ch.]/]+/ {print}`},
		{"awk", `/[[=a=]/]+/ {print}`},
		{"awk", `/[[:alnum:]_/-]+|foo/ {print}`},
	}
	for _, w := range allowed {
		if !StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = false, want true", w)
		}
		if !AwkReads(append(append([]string{}, w[1:]...), "input.txt")) {
			t.Errorf("AwkReads(%q + input.txt) = false, want true", w[1:])
		}
	}

	denied := [][]string{
		{"awk", `/[[:alnum:]_/-]+/ {system("id")}`},
		{"awk", `/[^]/]+/ {print $1 > "out.txt"}`},
		{"awk", `/[[:space:]/]+/ {print $1 | "sh"}`},
		{"awk", `/[[:alnum:/ {print}`},
		{"awk", `/[[:alnum:] / {print}`},
		{"awk", `/[[:alnum:]_/-]+/ {print ENVIRON["SECRET"]}`},
		{"awk", "/[[:alnum:]\n]/ {print}"},
	}
	for _, w := range denied {
		if StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = true, want false", w)
		}
		if AwkReads(append(append([]string{}, w[1:]...), "input.txt")) {
			t.Errorf("AwkReads(%q + input.txt) = true, want false", w[1:])
		}
	}
}

func TestAwkRegexBracketRapid(t *testing.T) {
	classes := []string{"alnum", "alpha", "blank", "digit", "graph", "lower", "print", "punct", "space", "upper", "xdigit"}

	t.Run("safe posix classes with slash accepted", func(t *testing.T) {
		rapid.Check(t, func(t *rapid.T) {
			cls := rapid.SampledFrom(classes).Draw(t, "class")
			neg := ""
			if rapid.Bool().Draw(t, "neg") {
				neg = "^"
			}
			leadClose := ""
			if rapid.Bool().Draw(t, "lead_close") {
				leadClose = "]"
			}
			suffix := rapid.SampledFrom([]string{"/", "_/-", "/|", "a-z/"}).Draw(t, "suffix")
			prog := fmt.Sprintf(`$1 ~ /[%s%s[:%s:]%s]+/ {print $1}`, neg, leadClose, cls, suffix)
			if !isSafeAwkProgram(prog) {
				t.Fatalf("isSafeAwkProgram rejected valid POSIX bracket regex %q", prog)
			}
		})
	})

	t.Run("dangerous actions after bracket regex always rejected", func(t *testing.T) {
		rapid.Check(t, func(t *rapid.T) {
			cls := rapid.SampledFrom(classes).Draw(t, "class")
			action := rapid.SampledFrom([]string{
				`{system("id")}`,
				`{print $1 > "out.txt"}`,
				`{print $1 >> "out.txt"}`,
				`{print $1 | "sh"}`,
				`{getline x < "/etc/passwd"; print x}`,
				`{print ENVIRON["HOME"]}`,
			}).Draw(t, "action")
			prog := fmt.Sprintf(`/[[:%s:]/]+/ %s`, cls, action)
			if isSafeAwkProgram(prog) {
				t.Fatalf("isSafeAwkProgram accepted dangerous program %q", prog)
			}
		})
	})
}
