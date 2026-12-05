package readonlycmd

import (
	"path"
	"slices"
	"strings"
	"unicode"
)

// Plan reports whether plan, the text an agent leaves plan mode with (ExitPlanMode), only reads, for the capability
// step of a plan card's route: it names at least one command, every command it names is one Safe lets run in cwd, and
// nothing else it says asks to change anything. Its commands are the lines of its fenced code blocks and its inline
// code spans; a span that only names a file or a directory inside cwd is an argument, not a command. Outside its code,
// a word that writes (create, edit, delete, push, 修改, 删除...) makes it a writing plan unless a negation comes
// before it in its clause ("no file is created", "不修改任何文件"). It fails closed: a plan it cannot tell is read-only
// is not, and its card goes to its route.
func Plan(plan, cwd string) bool {
	commands, prose, ok := planParts(plan, cwd)
	if !ok || len(commands) == 0 {
		return false
	}
	for _, c := range commands {
		if !safeCommand(c, cwd) {
			return false
		}
	}
	for _, clause := range planClauses(prose) {
		if writesIn(clause) {
			return false
		}
	}
	return true
}

// planParts splits plan into the commands it names and the prose around them (code replaced by a space); false when a
// code block or span is never closed.
func planParts(plan, cwd string) (commands []string, prose string, ok bool) {
	var text strings.Builder
	lines := strings.Split(strings.ReplaceAll(plan, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		if !strings.HasPrefix(strings.TrimSpace(lines[i]), "```") {
			text.WriteString(lines[i] + "\n")
			continue
		}
		closed := false
		for i++; i < len(lines); i++ {
			line := strings.TrimSpace(lines[i])
			if strings.HasPrefix(line, "```") {
				closed = true
				break
			}
			if line = strings.TrimSpace(strings.TrimPrefix(line, "$ ")); line != "" && !strings.HasPrefix(line, "#") {
				commands = append(commands, line)
			}
		}
		if !closed {
			return nil, "", false
		}
		text.WriteString("\n")
	}
	var out strings.Builder
	rest := text.String()
	for {
		before, after, found := strings.Cut(rest, "`")
		out.WriteString(before)
		if !found {
			break
		}
		span, tail, closed := strings.Cut(after, "`")
		if !closed {
			return nil, "", false
		}
		if span = strings.TrimSpace(span); span != "" && !namesAFile(span, cwd) {
			commands = append(commands, span)
		}
		out.WriteString(" ")
		rest = tail
	}
	return commands, out.String(), true
}

// scriptExtensions name files a plan runs rather than reads.
var scriptExtensions = []string{".sh", ".bash", ".zsh", ".py", ".js", ".ts", ".rb", ".pl", ".php", ".ps1", ".bat", ".cmd", ".exe"}

// namesAFile says whether span only names a file or a directory: one word with a slash or a dot, not a relative
// command (./run), not a script, and a path Safe would read.
func namesAFile(span, cwd string) bool {
	if strings.ContainsFunc(span, unicode.IsSpace) || !strings.ContainsAny(span, "/.") || strings.HasPrefix(span, ".") {
		return false
	}
	for _, ext := range scriptExtensions {
		if strings.EqualFold(path.Ext(span), ext) {
			return false
		}
	}
	return safeReadonlyPath(span, cwd)
}

// clauseBreaks end a clause: a negation reaches only to the end of its own.
var clauseBreaks = []string{"\n", ". ", "! ", "? ", ";", "。", "！", "？", "；", " then ", " but ", " however ", " afterwards ",
	"然后", "接着", "随后", "之后", "但是", "但", "而是"}

// planClauses are prose's clauses, lower-cased.
func planClauses(prose string) []string {
	clauses := []string{strings.ToLower(prose) + " "}
	for _, sep := range clauseBreaks {
		var next []string
		for _, c := range clauses {
			next = append(next, strings.Split(c, sep)...)
		}
		clauses = next
	}
	return clauses
}

// writeStems are the English words that write, matched at a word's start (create, created, creating...); writeWords
// are short ones matched whole, with their usual endings.
var (
	writeStems = []string{"creat", "writ", "edit", "modif", "updat", "delet", "remov", "renam", "overwrit", "install",
		"uninstall", "commit", "push", "merg", "deploy", "patch", "refactor", "implement", "replac", "append", "insert",
		"migrat", "publish", "upload", "chang", "generat", "rebas", "revert", "restor", "reset", "truncat", "build",
		"compil", "send", "chmod", "chown", "mkdir", "touch", "restart", "apply", "configur", "enabl", "disabl", "purg",
		"drop", "move", "moving", "kill", "stop"}
	writeWords = []string{"add", "fix", "set", "rm", "mv", "cp", "ln", "tee", "sed", "put", "post", "save"}
	// writeHan are the Chinese words that write, matched anywhere.
	writeHan = []string{"创建", "新建", "写入", "写", "修改", "改动", "编辑", "更新", "删除", "删", "移除", "清除", "清理", // i18n-ignore: matched against plan text
		"重命名", "移动", "安装", "卸载", "提交", "推送", "合并", "部署", "修复", "实现", "替换", "覆盖", "改", "增加", "添加", // i18n-ignore: matched against plan text
		"新增", "发送", "发布", "上传", "迁移", "生成", "构建", "编译", "重置", "回滚", "重启", "停止", "设置", "配置", "保存"} // i18n-ignore: matched against plan text
	negationWords = []string{"not", "no", "never", "without", "nor", "neither", "none", "nothing", "nobody"}
	negationHan   = []string{"不", "无", "没", "未", "别", "勿", "禁止"} // i18n-ignore: matched against plan text
)

// writesIn says whether clause asks to change something: a write word with no negation before it in the clause.
func writesIn(clause string) bool {
	negatedAt := len(clause) + 1
	for _, n := range negationHan {
		if i := strings.Index(clause, n); i >= 0 && i < negatedAt {
			negatedAt = i
		}
	}
	at := 0
	for _, word := range strings.FieldsFunc(clause, func(r rune) bool { return !unicode.IsLetter(r) && r != '\'' }) {
		i := strings.Index(clause[at:], word) + at
		at = i + len(word)
		if slices.Contains(negationWords, word) || strings.HasSuffix(word, "n't") {
			negatedAt = min(negatedAt, i)
			continue
		}
		if writeWord(word) && i < negatedAt {
			return true
		}
	}
	for _, w := range writeHan {
		if i := strings.Index(clause, w); i >= 0 && i < negatedAt {
			return true
		}
	}
	return false
}

// writeWord says whether the English word writes.
func writeWord(word string) bool {
	for _, stem := range writeStems {
		if strings.HasPrefix(word, stem) {
			return true
		}
	}
	for _, w := range writeWords {
		if word == w || word == w+"s" || word == w+"es" || word == w+"ed" || word == w+"ing" || word == w+w[len(w)-1:]+"ing" ||
			word == w+w[len(w)-1:]+"ed" {
			return true
		}
	}
	return false
}
