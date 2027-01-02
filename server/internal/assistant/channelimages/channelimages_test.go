package channelimages

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/channel"
)

// takeAll is Take with every picture sent as its address, recording what was asked, and named "[alt address]".
func takeAll(text string) (string, []channel.Blob, []string) {
	var asked []string
	out, blobs := Take(text, func(_, address string) (channel.Blob, bool) {
		asked = append(asked, address)
		return channel.Blob{MIME: "image/png", Data: []byte(address)}, true
	}, func(alt, address string) string { return "[" + alt + " " + address + "]" })
	return out, blobs, asked
}

// blockImages takes a line of nothing but pictures, and no other.
func TestBlockImages(t *testing.T) {
	for _, c := range []struct {
		line string
		want []string
	}{
		{"![a](https://x.example/a.png)", []string{"https://x.example/a.png"}},
		{`![a](https://x.example/a.png "title")  ![](<https://x.example/b.png>)`, []string{"https://x.example/a.png", "https://x.example/b.png"}},
		{"![a](/home/me/.persona/assistant/a.png)", []string{"/home/me/.persona/assistant/a.png"}},
		{"see ![a](https://x.example/a.png)", nil},
		{"![a](https://x.example/a.png) and more", nil},
		{"[a](https://x.example/a.png)", nil},
		{"", nil},
	} {
		pics, ok := blockImages(c.line)
		var got []string
		for _, p := range pics {
			got = append(got, p.address)
		}
		if ok != (c.want != nil) || strings.Join(got, " ") != strings.Join(c.want, " ") {
			t.Errorf("%q: %v %v", c.line, got, ok)
		}
	}
}

func TestListItemContentColumn(t *testing.T) {
	for _, c := range []struct {
		line    string
		content int
		ok      bool
	}{
		{"- a", 2, true}, {"* a", 2, true}, {"+ a", 2, true}, {"1. a", 3, true}, {"10) a", 4, true},
		{"  - a", 4, true}, {"-   a", 4, true}, {"-      a", 2, true}, {"-", 2, true}, {"1.", 3, true},
		{"-a", 0, false}, {"1.a", 0, false}, {"1234567890. a", 0, false}, {"text", 0, false},
		{"- - -", 0, false}, {"***", 0, false}, {"![x](https://pics.example/x.png)", 0, false},
	} {
		content, ok := listItem(c.line)
		if ok != c.ok || (ok && content != c.content) {
			t.Errorf("listItem(%q) = %d, %v; want %d, %v", c.line, content, ok, c.content, c.ok)
		}
	}
}

// Pictures in an indented code block (four spaces or a tab) stay text and are never asked for; a picture indented up
// to three spaces is still a block image (#11986, review of #12158).
func TestTakeLeavesIndentedCodeAlone(t *testing.T) {
	text, blobs, asked := takeAll(strings.Join([]string{
		"这样写：",
		"",
		"    ![示意](https://pics.example/code.png)",
		"",
		"\t![制表符](https://pics.example/tab.png)",
		"",
		"   ![图](https://pics.example/chart.png)",
	}, "\n"))
	if len(blobs) != 1 || len(asked) != 1 || !strings.Contains(asked[0], "chart.png") {
		t.Fatalf("sent %d, asked %v", len(blobs), asked)
	}
	for _, want := range []string{"    ![示意](https://pics.example/code.png)", "\t![制表符](https://pics.example/tab.png)"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lost %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "chart.png") {
		t.Errorf("text:\n%s", text)
	}
}

// A picture indented under a list item, after a blank line, is a paragraph of that item, not code (CommonMark: an
// item's code needs four columns past its content), so it is sent; four columns past the item's content it is code
// and stays text.
func TestTakeSendsPicturesUnderListItems(t *testing.T) {
	text, blobs, asked := takeAll(strings.Join([]string{
		"Steps:",
		"",
		"10. Open the page",
		"",
		"    ![shot](https://pics.example/list.png)",
		"",
		"- Then the menu",
		"",
		"  ![menu](https://pics.example/bullet.png)",
		"",
		"      ![code](https://pics.example/item-code.png)",
		"",
		"  1. A nested step",
		"",
		"     ![nested](https://pics.example/nested.png)",
		"",
		"  ```",
		"  ![fenced](https://pics.example/item-fence.png)",
		"  ```",
		"",
		"Done.",
		"",
		"    ![after](https://pics.example/after.png)",
	}, "\n"))
	if len(blobs) != 3 || len(asked) != 3 {
		t.Fatalf("sent %d, asked %v", len(blobs), asked)
	}
	for _, want := range []string{"      ![code](https://pics.example/item-code.png)", "  ![fenced](https://pics.example/item-fence.png)",
		"    ![after](https://pics.example/after.png)"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lost %q:\n%s", want, text)
		}
	}
	for _, gone := range []string{"list.png", "bullet.png", "nested.png"} {
		if strings.Contains(text, gone) {
			t.Errorf("text still has %s:\n%s", gone, text)
		}
	}
}

// Three backticks four columns in, continuing a paragraph, are text of that paragraph (CommonMark), not a fence, so
// the picture after them is still sent.
func TestTakeFenceNeedsLessThanFourColumns(t *testing.T) {
	text, blobs, _ := takeAll("Run this:\n    ```\n\n![shot](https://pics.example/after-fence.png)")
	if len(blobs) != 1 || strings.Contains(text, "after-fence.png") {
		t.Fatalf("sent %d, text:\n%s", len(blobs), text)
	}
}

// Text with no block image comes back as it is, with no pictures and nothing asked.
func TestTakeLeavesTextWithoutBlockImages(t *testing.T) {
	in := "行内 ![内联](https://pics.example/inline.png) 留着\n\n```\n![代码](/home/me/a.png)\n```"
	text, blobs, asked := takeAll(in)
	if text != in || blobs != nil || asked != nil {
		t.Fatalf("got %q %v %v", text, blobs, asked)
	}
}

func TestTakeCapsCountAndReplacesFailedSends(t *testing.T) {
	var lines []string
	for i := range channel.ImagesMost + 2 {
		lines = append(lines, "![img "+string(rune('0'+i))+"](https://pics.example/"+string(rune('0'+i))+".png)")
	}
	in := strings.Join(lines, "\n\n")
	var asked []string
	out, blobs := Take(in, func(alt, address string) (channel.Blob, bool) {
		asked = append(asked, address)
		if strings.HasSuffix(address, "/1.png") {
			return channel.Blob{}, false
		}
		return channel.Blob{MIME: "image/png", Data: []byte(alt)}, true
	}, func(alt, address string) string {
		return "[" + alt + " " + address + "]"
	})
	if len(blobs) != channel.ImagesMost {
		t.Fatalf("got %d blobs, want %d", len(blobs), channel.ImagesMost)
	}
	// Failed send (1.png) does not count toward ImagesMost, so one more picture is attempted.
	if len(asked) != channel.ImagesMost+1 {
		t.Fatalf("asked %d pictures (%v), want %d", len(asked), asked, channel.ImagesMost+1)
	}
	wantFailed := "[img 1 https://pics.example/1.png]"
	wantOverflow := "[img " + string(rune('0'+channel.ImagesMost+1)) + " https://pics.example/" + string(rune('0'+channel.ImagesMost+1)) + ".png]"
	for _, want := range []string{wantFailed, wantOverflow} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestTakeFencesThematicBreaksAndBlankCollapse(t *testing.T) {
	in := strings.Join([]string{
		"![lead](https://pics.example/lead.png)",
		"",
		"~~~md",
		"```",
		"![in-tilde](https://pics.example/in-tilde.png)",
		"~~",
		"![still-in-tilde](https://pics.example/still-in-tilde.png)",
		"~~~",
		"",
		"- - -",
		"",
		"    ![after-hr](https://pics.example/after-hr.png)",
		"",
		"Before.",
		"",
		"![mid](https://pics.example/mid.png)",
		"",
		"After.",
	}, "\n")
	out, blobs, asked := takeAll(in)
	if len(blobs) != 2 || len(asked) != 2 ||
		asked[0] != "https://pics.example/lead.png" ||
		asked[1] != "https://pics.example/mid.png" {
		t.Fatalf("blobs=%d asked=%v", len(blobs), asked)
	}
	for _, keep := range []string{
		"![in-tilde](https://pics.example/in-tilde.png)",
		"![still-in-tilde](https://pics.example/still-in-tilde.png)",
		"    ![after-hr](https://pics.example/after-hr.png)",
	} {
		if !strings.Contains(out, keep) {
			t.Errorf("output lost %q:\n%s", keep, out)
		}
	}
	if strings.HasPrefix(out, "\n") || strings.Contains(out, "Before.\n\n\nAfter.") {
		t.Errorf("blank lines were not collapsed:\n%q", out)
	}
}

func benchmarkFixtures(token func(i int) string) map[string]string {
	var plain, sparse, many []string
	for i := range 40 {
		plain = append(plain, "Paragraph line explaining a normal reply without any standalone attachment.")
		if i%10 == 0 {
			plain = append(plain, "", "```go", "func example() {}", "```", "")
		}
	}
	for i := range 40 {
		if i == 10 || i == 30 {
			sparse = append(sparse, "", token(i), "")
		} else {
			sparse = append(sparse, "Paragraph line with ordinary prose and context for the reply.")
		}
	}
	for i := range 12 {
		many = append(many, token(i), "")
	}
	return map[string]string{
		"plain":  strings.Join(plain, "\n"),
		"sparse": strings.Join(sparse, "\n"),
		"many":   strings.Join(many, "\n"),
	}
}

func BenchmarkTake(b *testing.B) {
	cases := benchmarkFixtures(func(i int) string {
		return "![pic](https://pics.example/" + string(rune('a'+i%26)) + ".png)"
	})
	for _, name := range []string{"plain", "sparse", "many"} {
		in := cases[name]
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				Take(in, func(_, address string) (channel.Blob, bool) {
					return channel.Blob{MIME: "image/png", Data: []byte(address)}, true
				}, func(alt, address string) string {
					return "[" + alt + " " + address + "]"
				})
			}
		})
	}
}
