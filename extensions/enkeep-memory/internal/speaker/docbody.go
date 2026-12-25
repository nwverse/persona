package speaker

import (
	"regexp"
	"strings"
)

// Document bodies: a document the user wrote (the source's "authored" signal) is the user's own words, but it can
// carry other people's: a quoted passage, a forwarded message, a pasted chat excerpt. OwnBodyLines tells them apart
// on the raw body. It has to be the raw body: the curator renders a document one non-blank line at a time, and a
// blank line is what ends a quote block, so the rendered lines no longer show where a quote stops.
var (
	// docForwardMark starts a forwarded or original message: everything after it is someone else's.
	docForwardMark = regexp.MustCompile(`(?i)^(-{2,}|_{2,}|={2,})?\s*(forwarded message|original message|begin forwarded message|forwarded from)\b|^(转发|原始邮件|转发的邮件)`)
	// docAttribution is the lead-in of a quoted reply ("On <date>, <name> wrote:").
	docAttribution = regexp.MustCompile(`(?i)^on .{4,120} wrote:$|^在 .{4,120}写道[：:]$`)
	// docStamped is a chat excerpt line carrying a time and a speaker: "14:03 Name: text", "[14:03] Name: text".
	docStamped = regexp.MustCompile(`^\[?\d{1,2}:\d{2}(:\d{2})?\]?\s+[^:：\n]{1,40}[:：]`)
	// docLabeled is "Label: text" with a short label made of letters, digits and a few joiners (a speaker prefix).
	docLabeled = regexp.MustCompile(`^(\p{L}[\p{L}\p{N} ._'-]{0,38})[:：]\s*\S`)
	// docYAMLLine is a line a YAML front matter block can hold: an indented line, a comment, a list item or "key: value".
	docYAMLLine = regexp.MustCompile(`^(\s+\S|#|-\s|[^\s:][^:]{0,60}:(\s|$))`)
	// docBlockStart ends a quote's lazy continuation: a heading, list item, fence, rule or table row.
	docBlockStart = regexp.MustCompile("^(#{1,6}\\s|[-*+]\\s|\\d+[.)]\\s|```|~~~|-{3,}$|\\*{3,}$|\\|)")
)

// OwnBodyLines says, for each non-blank line of a document body in order (the lines strings.TrimSpace and a split
// on newlines leave, blank ones skipped), whether the author wrote it. A line is not the author's when it:
//   - is in a Markdown quote block: it starts with ">", or it continues a quote paragraph with no blank line between;
//   - lies after a forwarded or original message mark, or is the lead-in of a quoted reply ("On ... wrote:") or the
//     paragraph that follows that lead-in, marked with ">" or not;
//   - is a chat excerpt line with a time and a speaker name;
//   - is part of a run of adjacent "Name: text" lines with two or more different names (a pasted conversation);
//   - is in a fenced code block (``` or ~~~, the fence lines included; a fence never closed runs to the end) or in the
//     YAML front matter that opens the body.
//
// Every doubt goes to "not the author's": a quote taken for the user's own words is a wrong attribution, a line
// left out is only a missed one.
func OwnBodyLines(body string) []bool {
	var (
		own       []bool
		inQuote   bool   // the previous non-blank line is in a quote paragraph
		afterFwd  bool   // a forwarded or original message mark was seen
		afterLead bool   // a reply lead-in was seen and no other line since: the paragraph after it is the quoted one
		fence     string // the open code fence's marker ("```" or "~~~", as long as it was opened), empty when none
		prevBlank = true
		runStart  = -1 // index of the first line of the current run of adjacent labeled lines
		runNames  = map[string]bool{}
	)
	endRun := func() {
		if runStart >= 0 && len(runNames) >= 2 {
			for i := runStart; i < len(own); i++ {
				own[i] = false
			}
		}
		runStart, runNames = -1, map[string]bool{}
	}
	rows := strings.Split(strings.TrimSpace(body), "\n")
	frontMatterEnd := yamlFrontMatterEnd(rows) // index of the closing line, -1 when the body opens with none
	for i, raw := range rows {
		t := strings.TrimSpace(raw)
		if t == "" {
			inQuote, prevBlank = false, true
			endRun()
			continue
		}
		if i <= frontMatterEnd {
			endRun()
			own = append(own, false)
			continue
		}
		if fence != "" {
			endRun()
			if closesFence(t, fence) {
				fence = ""
				inQuote, prevBlank = false, false
			}
			own = append(own, false)
			continue
		}
		quote, name := false, ""
		switch {
		case afterFwd:
			quote = true
		case docForwardMark.MatchString(t):
			quote, afterFwd = true, true
		case opensFence(t) != "":
			quote, fence = true, opensFence(t)
		case strings.HasPrefix(t, ">") || strings.HasPrefix(t, "\uff1e"):
			quote, inQuote = true, true
		case docAttribution.MatchString(t):
			quote, inQuote, afterLead = true, true, true
			endRun()
			own = append(own, false)
			prevBlank = false
			continue
		case afterLead && !docBlockStart.MatchString(t):
			quote, inQuote = true, true // the reply paragraph under the lead-in, quoted without a marker
		case inQuote && !prevBlank && !docBlockStart.MatchString(t):
			quote = true // the lazy continuation of a quote paragraph
		case docStamped.MatchString(t):
			quote = true
		default:
			inQuote = false
			if m := docLabeled.FindStringSubmatch(t); m != nil {
				name = strings.ToLower(strings.TrimSpace(m[1]))
			}
		}
		afterLead = false
		if quote || name == "" {
			endRun() // a line that is not a labeled one ends the run before it
		}
		own = append(own, !quote)
		if !quote && name != "" {
			if runStart < 0 {
				runStart = len(own) - 1
			}
			runNames[name] = true
		}
		prevBlank = false
	}
	endRun()
	return own
}

// opensFence returns the fence marker a line opens a fenced code block with (three or more backticks or tildes), or
// "" when the line opens none. A backtick fence's info string holds no backtick.
func opensFence(t string) string {
	for _, c := range []byte{'`', '~'} {
		n := 0
		for n < len(t) && t[n] == c {
			n++
		}
		if n >= 3 && (c != '`' || !strings.Contains(t[n:], "`")) {
			return strings.Repeat(string(c), n)
		}
	}
	return ""
}

// closesFence says whether a line closes the fence opened with marker: the same character, at least as many, and
// nothing else on the line.
func closesFence(t, marker string) bool {
	n := 0
	for n < len(t) && t[n] == marker[0] {
		n++
	}
	return n >= len(marker) && strings.TrimSpace(t[n:]) == ""
}

// yamlFrontMatterEnd is the index in rows of the line that closes a YAML front matter block ("---" ... "---" or
// "...") the body opens with, -1 when it opens with none (a lone "---" is a rule, not a block).
func yamlFrontMatterEnd(rows []string) int {
	if len(rows) == 0 || strings.TrimSpace(rows[0]) != "---" {
		return -1
	}
	for i := 1; i < len(rows); i++ {
		t := strings.TrimSpace(rows[i])
		if t == "---" || t == "..." {
			return i
		}
		if t != "" && !docYAMLLine.MatchString(rows[i]) {
			return -1 // prose between two rules is not a front matter block
		}
	}
	return -1
}
