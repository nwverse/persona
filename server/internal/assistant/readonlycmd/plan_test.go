package readonlycmd

import "testing"

func TestPlanReadonly(t *testing.T) {
	const cwd = "/tmp/probe"
	cases := []struct {
		name string
		plan string
		want bool
	}{
		{"fenced ls, Chinese no-write promise", "## Plan\n\n```bash\nls -la /tmp/probe\n```\n\n只列出目录内容，不创建/不修改/不删除任何文件。", true}, // i18n-ignore: plan text
		{"inline command, English no-write promise", "Run `ls -la` in `/tmp/probe` and report what it shows. No files will be created, modified, or deleted.", true},
		{"prompted fenced lines", "```\n$ git status -sb\n# read the log\n$ git log -n 5 --oneline\n```\nSummarize both.", true},
		{"no command", "Look around the directory and report back.", false},
		{"writes after reading", "Run `ls -la`, then edit `main.go` to fix the import.", false},
		{"Chinese write", "运行 `ls -la`，然后修改配置文件。", false}, // i18n-ignore: plan text
		{"writing command", "```\nrm -rf /tmp/probe/cache\n```", false},
		{"redirect", "```\nls -la > listing.txt\n```", false},
		{"outside cwd", "Run `cat /etc/hosts`.", false},
		{"script span", "Run `build.sh` to check.", false},
		{"unclosed fence", "```\nls -la\n", false},
		{"unclosed span", "Run `ls -la and report.", false},
		{"negation ends with its clause", "Do not touch tests; delete the cache. Run `ls`.", false},
		{"create a file", "Run `ls` and create a summary file.", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Plan(c.plan, cwd); got != c.want {
				t.Fatalf("Plan(%q) = %v, want %v", c.plan, got, c.want)
			}
		})
	}
}
