package agentutil

import (
	"fmt"
	"strconv"
	"strings"
)

// YAMLStripComment removes a trailing `# ...` comment from a YAML value while preserving `#` inside single- or
// double-quoted scalars.
func YAMLStripComment(s string) string {
	s = strings.Trim(s, " \t\r")
	if s == "" || s[0] == '#' {
		return ""
	}
	switch s[0] {
	case '"':
		for i := 1; i < len(s); i++ {
			if s[i] == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if s[i] == '"' {
				rest := strings.TrimLeft(s[i+1:], " \t")
				if rest == "" || rest[0] == '#' {
					return s[:i+1]
				}
				return s
			}
		}
		return s
	case '\'':
		for i := 1; i < len(s); i++ {
			if s[i] == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
					continue
				}
				rest := strings.TrimLeft(s[i+1:], " \t")
				if rest == "" || rest[0] == '#' {
					return s[:i+1]
				}
				return s
			}
		}
		return s
	default:
		for i := 1; i < len(s); i++ {
			if s[i] == '#' && (s[i-1] == ' ' || s[i-1] == '\t') {
				return strings.TrimRight(s[:i], " \t")
			}
		}
		return s
	}
}

// YAMLUnquoteDouble reads raw, a double-quoted YAML scalar with its quotes.
func YAMLUnquoteDouble(raw string) (string, bool) {
	inner := raw[1 : len(raw)-1]
	var b strings.Builder
	b.Grow(len(inner))
	for i := 0; i < len(inner); i++ {
		if inner[i] != '\\' || i+1 >= len(inner) {
			b.WriteByte(inner[i])
			continue
		}
		i++
		switch inner[i] {
		case '\\':
			b.WriteByte('\\')
		case '"':
			b.WriteByte('"')
		case '/':
			b.WriteByte('/')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'a':
			b.WriteByte('\a')
		case 'v':
			b.WriteByte('\v')
		case '0':
			b.WriteByte(0)
		case 'e':
			b.WriteByte(0x1b)
		case ' ':
			b.WriteByte(' ')
		case 'x', 'u', 'U':
			n := 2
			if inner[i] == 'u' {
				n = 4
			} else if inner[i] == 'U' {
				n = 8
			}
			if i+n < len(inner) {
				if cp, err := strconv.ParseUint(inner[i+1:i+1+n], 16, 32); err == nil {
					if inner[i] == 'x' {
						b.WriteByte(byte(cp))
					} else {
						b.WriteRune(rune(cp))
					}
					i += n
					continue
				}
			}
			b.WriteByte('\\')
			b.WriteByte(inner[i])
		default:
			b.WriteByte('\\')
			b.WriteByte(inner[i])
		}
	}
	return b.String(), true
}

// YAMLFormatScalar writes v as a YAML scalar.
func YAMLFormatScalar(v any) string {
	switch x := v.(type) {
	case bool:
		if x {
			return "true"
		}
		return "false"
	case string:
		lower := strings.ToLower(x)
		if x == "" || lower == "true" || lower == "false" || lower == "null" || x == "~" ||
			strings.ContainsAny(x, ":#{}[]&*!|>'\"%@`\\\n\r\t") || strings.TrimSpace(x) != x {
			return fmt.Sprintf("%q", x)
		}
		return x
	default:
		return fmt.Sprint(v)
	}
}

// YAMLLine splits a `key: value` line into its indent, key and value, with a trailing comment removed from the value
// (`computer: # desktop` is a section header). ok is false for blank lines, comments, tab-indented lines, and lines
// without a mapping key.
func YAMLLine(line string) (indent int, k, v string, ok bool) {
	line = strings.TrimSuffix(line, "\r")
	indent = len(line) - len(strings.TrimLeft(line, " "))
	rest := line[indent:]
	if strings.HasPrefix(rest, "\t") {
		return 0, "", "", false
	}
	trimmed := strings.TrimSpace(rest)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return 0, "", "", false
	}
	k, v, ok = strings.Cut(trimmed, ":")
	if !ok {
		return 0, "", "", false
	}
	if v != "" && v[0] != ' ' && v[0] != '\t' {
		return 0, "", "", false
	}
	k = strings.TrimSpace(k)
	if k == "" {
		return 0, "", "", false
	}
	return indent, k, YAMLStripComment(v), true
}

// YAMLScalar reads a YAML scalar.
func YAMLScalar(raw string) (any, bool) {
	raw = YAMLStripComment(raw)
	switch raw {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		return YAMLUnquoteDouble(raw)
	}
	if len(raw) >= 2 && raw[0] == '\'' && raw[len(raw)-1] == '\'' {
		return strings.ReplaceAll(raw[1:len(raw)-1], "''", "'"), true
	}
	return raw, raw != ""
}

// YAMLSimpleSet sets key (dotted) in a simple two-level YAML file, or removes it (nil value).
func YAMLSimpleSet(text, key string, value any) string {
	eol := "\n"
	if strings.Contains(text, "\r\n") {
		eol = "\r\n"
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	joinLines := func(ls []string) string {
		return strings.Join(ls, eol) + eol
	}
	remove := value == nil || value == ""
	parent, child, nested := strings.Cut(key, ".")
	if !nested {
		for i, line := range lines {
			if indent, k, _, ok := YAMLLine(line); ok && indent == 0 && k == key {
				if remove {
					lines = append(lines[:i], lines[i+1:]...)
				} else {
					lines[i] = key + ": " + YAMLFormatScalar(value)
				}
				return joinLines(lines)
			}
		}
		if !remove {
			lines = append(lines, key+": "+YAMLFormatScalar(value))
		}
		return joinLines(lines)
	}

	secIdx := -1
	secFlowEmpty := false
	for i, line := range lines {
		if indent, k, v, ok := YAMLLine(line); ok && indent == 0 && k == parent && (v == "" || v == "{}") {
			secIdx = i
			secFlowEmpty = v == "{}"
			break
		}
	}
	if secIdx >= 0 {
		if secFlowEmpty {
			if remove {
				return joinLines(lines)
			}
			lines[secIdx] = parent + ":"
			next := append([]string{}, lines[:secIdx+1]...)
			next = append(next, "  "+child+": "+YAMLFormatScalar(value))
			next = append(next, lines[secIdx+1:]...)
			return joinLines(next)
		}
		endIdx := len(lines)
		childIndent := 0 // the section's own indent, so a 4-space block stays 4-space
		for j := secIdx + 1; j < len(lines); j++ {
			indent, k, _, ok := YAMLLine(lines[j])
			if !ok {
				continue
			}
			if indent == 0 {
				endIdx = j
				break
			}
			if childIndent == 0 {
				childIndent = indent
			}
			if indent == childIndent && k == child {
				if remove {
					lines = append(lines[:j], lines[j+1:]...)
				} else {
					lines[j] = strings.Repeat(" ", indent) + child + ": " + YAMLFormatScalar(value)
				}
				return joinLines(lines)
			}
		}
		if childIndent == 0 {
			childIndent = 2
		}
		if !remove {
			next := append([]string{}, lines[:endIdx]...)
			next = append(next, strings.Repeat(" ", childIndent)+child+": "+YAMLFormatScalar(value))
			next = append(next, lines[endIdx:]...)
			lines = next
		}
		return joinLines(lines)
	}
	if !remove {
		lines = append(lines, parent+":", "  "+child+": "+YAMLFormatScalar(value))
	}
	return joinLines(lines)
}
