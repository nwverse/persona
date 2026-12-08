package assistant

import (
	"strings"
	"testing"
)

// UX review G16: the user's own leading bracket prefix (e.g. "[体验测试]") must survive the automatic title.
func TestTitleLeadingTag(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"ascii square", "[Test] render the markdown page", "[Test]"},
		{"cjk square", "[体验测试] 渲染测试：全元素页面", "[体验测试]"},
		{"cjk lenticular", "【项目A】季度报告", "【项目A】"},
		{"leading whitespace", "  [标签] 开头", "[标签]"},
		{"after context blocks were stripped to spaces", " \n [体验测试] 渲染", "[体验测试]"},
		{"no tag", "搜索的时候搜索框和顶栏叠在一起", ""},
		{"mid-message bracket is not a leading tag", "请运行 uptime，结果见 [附录] 表格", ""},
		{"media placeholder", "[图片] 看看这两张截图", ""},
		{"english media placeholder", "[Image] fix the contrast", ""},
		{"too long", "[" + strings.Repeat("修", 25) + "] x", ""},
		{"empty brackets", "[] hello", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := titleLeadingTag(tc.in); got != tc.want {
				t.Fatalf("titleLeadingTag(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestWithTitleTag(t *testing.T) {
	if got := withTitleTag("1209 | 探索 | Markdown 渲染测试", "[体验测试]"); got != "1209 | 探索 | [体验测试] Markdown 渲染测试" {
		t.Fatalf("got %q", got)
	}
	if got := withTitleTag("1102 | 修复 | 搜索框重叠", ""); got != "1102 | 修复 | 搜索框重叠" {
		t.Fatalf("empty tag changed title: %q", got)
	}
	if got := withTitleTag("plain title", "[标签]"); got != "[标签] plain title" {
		t.Fatalf("title without separators: %q", got)
	}
}
