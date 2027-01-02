package botcard

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func countCardTables(els []map[string]any) (nativeTables, markdownTables int) {
	for _, el := range els {
		switch el["tag"] {
		case "table":
			nativeTables++
		case "markdown":
			if content, ok := el["content"].(string); ok {
				markdownTables += CountMarkdownTables(content)
			}
		}
	}
	return nativeTables, markdownTables
}

func TestAnswerInlineTripleBacktickDoesNotSwallowFollowingSectionsLinksOrTables(t *testing.T) {
	var b strings.Builder
	b.WriteString("```json``` describes the payload format.\n\n")
	b.WriteString("## Follow-up Section\n\n")
	b.WriteString("See [Spec](https://docs.example.invalid/spec) for details.\n\n")
	for i := 1; i <= 6; i++ {
		fmt.Fprintf(&b, "Table %d:\n| ColA | ColB |\n|---|---|\n| r%d | v%d |\n\n", i, i, i)
	}
	md := b.String()

	if got := CountMarkdownTables(md); got != 6 {
		t.Fatalf("CountMarkdownTables = %d, want 6", got)
	}
	limited, kept := LimitMarkdownTables(md, MaxCardTables)
	if kept != MaxCardTables || CountMarkdownTables(limited) != MaxCardTables {
		t.Fatalf("LimitMarkdownTables kept=%d count=%d, want %d/%d", kept, CountMarkdownTables(limited), MaxCardTables, MaxCardTables)
	}
	limited2, kept2 := LimitMarkdownTables(limited, MaxCardTables)
	if limited2 != limited || kept2 != kept {
		t.Fatalf("LimitMarkdownTables not idempotent: kept %d -> %d", kept, kept2)
	}

	a := RenderAnswerWithImages(context.Background(), md, 1_000_000, 5, nil, nil)
	if len(a.Parts) < 2 {
		t.Fatalf("parts = %d, want >= 2 (split at MaxCardTables=%d)", len(a.Parts), MaxCardTables)
	}
	var (
		foundHeading bool
		allURLs      []string
		totalNative  int
	)
	for i, part := range a.Parts {
		card := part.Fill(part.Card("summary"))
		raw := card.JSON()
		if err := ValidateCardNesting(raw); err != nil {
			t.Fatalf("part %d ValidateCardNesting: %v", i, err)
		}
		m := decode(t, card)
		els := m.elements()
		native, mdTables := countCardTables(els)
		if native > MaxCardTables {
			t.Fatalf("part %d has %d native tables, exceeds MaxCardTables=%d", i, native, MaxCardTables)
		}
		if mdTables != 0 {
			t.Fatalf("part %d leaked %d unparsed markdown tables into prose", i, mdTables)
		}
		totalNative += native
		for _, el := range els {
			if el["text_size"] == "heading" && strings.Contains(el["content"].(string), "Follow-up Section") {
				foundHeading = true
			}
		}
		urls, _ := buttonURLs(els)
		allURLs = append(allURLs, urls...)
	}
	if !foundHeading {
		t.Fatal("expected Follow-up Section heading to render normally")
	}
	if len(allURLs) != 1 || allURLs[0] != "https://docs.example.invalid/spec" {
		t.Fatalf("button URLs = %v, want [https://docs.example.invalid/spec]", allURLs)
	}
	if totalNative != 6 {
		t.Fatalf("total native tables across parts = %d, want 6", totalNative)
	}
}

func TestAnswerIndentedCodeBlockIsNotSplitIntoCardElements(t *testing.T) {
	md := strings.Join([]string{
		"Intro paragraph before indented code.",
		"",
		"    # python comment",
		"    ## sub heading inside code",
		"    ---",
		"    Note: plain note line",
		"    PS: should stay code not notation",
		"    备注：should stay code not notation",
		"    状态：无变动",
		"    https://code.example.invalid/secret",
		"    | key | value |",
		"    |---|---|",
		"    | a | b |",
		"",
		"Trailing prose with https://prose.example.invalid/ok",
	}, "\n")

	if got := CountMarkdownTables(md); got != 0 {
		t.Fatalf("CountMarkdownTables = %d, want 0 for indented code block", got)
	}
	if out, kept := LimitMarkdownTables(md, 0); kept != 0 || out != md {
		t.Fatalf("LimitMarkdownTables touched indented code block: kept=%d changed=%v", kept, out != md)
	}

	a, cards := renderCards(t, md, 6000, 5)
	if len(cards) != 1 || a.Clipped {
		t.Fatalf("parts=%d clipped=%v, want 1/false", len(cards), a.Clipped)
	}
	c := cards[0]
	if c.header() != nil {
		t.Fatalf("indented code created unexpected card header/status: %v", c.header())
	}
	els := c.elements()
	if len(byTag(els, "hr")) != 0 {
		t.Fatalf("indented code emitted unexpected hr: %v", els)
	}
	if len(byTag(els, "table")) != 0 {
		t.Fatalf("indented code emitted unexpected table: %v", els)
	}
	for _, el := range els {
		if ts := el["text_size"]; ts == "heading" || ts == "notation" {
			t.Fatalf("indented code emitted styled element %v", el)
		}
	}
	urls, _ := buttonURLs(els)
	if len(urls) != 1 || urls[0] != "https://prose.example.invalid/ok" {
		t.Fatalf("button URLs = %v, want only prose URL", urls)
	}
	body := allContent(els)
	for _, want := range []string{
		"    # python comment",
		"    ## sub heading inside code",
		"    ---",
		"    PS: should stay code not notation",
		"    | key | value |",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("indented code line %q missing from rendered content:\n%s", want, body)
		}
	}
}

func TestAnswerLeadingIndentedCodeSuppressesLaterTitle(t *testing.T) {
	md := "    # not a title\n\n# Also not title"
	_, cards := renderCards(t, md, 6000, 5)
	if cards[0].header() != nil {
		t.Fatalf("expected no header after leading indented code, got %v", cards[0].header())
	}
}

func TestAnswerTildeFencesLongerFencesAndListIndentedFences(t *testing.T) {
	t.Run("tilde_fence_and_longer_backtick_fence", func(t *testing.T) {
		md := strings.Join([]string{
			"~~~~sh",
			"## not a heading",
			"---",
			"~~~",
			"https://tilde.example.invalid/hidden",
			"| a | b |",
			"|---|---|",
			"| 1 | 2 |",
			"~~~~",
			"",
			"````md",
			"```",
			"## still inside 4-backtick fence",
			"https://fourtick.example.invalid/hidden",
			"| c | d |",
			"|---|---|",
			"| 3 | 4 |",
			"````",
			"",
			"## Real Heading",
			"https://real.example.invalid/ok",
		}, "\n")

		if got := CountMarkdownTables(md); got != 0 {
			t.Fatalf("CountMarkdownTables = %d, want 0", got)
		}
		_, cards := renderCards(t, md, 6000, 5)
		els := cards[0].elements()
		if len(byTag(els, "table")) != 0 {
			t.Fatalf("fenced tables leaked into card: %v", els)
		}
		var headings []string
		for _, el := range els {
			if el["text_size"] == "heading" {
				headings = append(headings, el["content"].(string))
			}
		}
		if len(headings) != 1 || headings[0] != "**Real Heading**" {
			t.Fatalf("headings = %v, want [**Real Heading**]", headings)
		}
		urls, _ := buttonURLs(els)
		if len(urls) != 1 || urls[0] != "https://real.example.invalid/ok" {
			t.Fatalf("button URLs = %v, want [https://real.example.invalid/ok]", urls)
		}
	})

	t.Run("list_indented_fence_and_outdent_close", func(t *testing.T) {
		md := strings.Join([]string{
			"- First item",
			"  ```go",
			"  ## not a heading in list fence",
			"  https://listcode.example.invalid/hidden",
			"  | a | b |",
			"  |---|---|",
			"  | 1 | 2 |",
			"  ```",
			"- Second item with unclosed fence",
			"  ```txt",
			"  https://unclosed.example.invalid/hidden",
			"## Outdented Real Heading",
			"https://after-list.example.invalid/ok",
		}, "\n")

		if got := CountMarkdownTables(md); got != 0 {
			t.Fatalf("CountMarkdownTables = %d, want 0", got)
		}
		_, cards := renderCards(t, md, 6000, 5)
		els := cards[0].elements()
		if len(byTag(els, "table")) != 0 {
			t.Fatalf("list-indented fenced table leaked: %v", els)
		}
		var headings []string
		for _, el := range els {
			if el["text_size"] == "heading" {
				headings = append(headings, el["content"].(string))
			}
		}
		if len(headings) != 1 || headings[0] != "**Outdented Real Heading**" {
			t.Fatalf("headings = %v, want [**Outdented Real Heading**]", headings)
		}
		urls, _ := buttonURLs(els)
		if len(urls) != 1 || urls[0] != "https://after-list.example.invalid/ok" {
			t.Fatalf("button URLs = %v, want [https://after-list.example.invalid/ok]", urls)
		}
	})
}

func TestAnswerTableFollowedByPipeInfoFenceAndInlineCodeRow(t *testing.T) {
	md := strings.Join([]string{
		"| cmd | note |",
		"|---|---|",
		"```a|b``` | inline code row",
		"```bash | https://fence-info.example.invalid/no",
		"## inside fence after table",
		"| x | y |",
		"|---|---|",
		"| 1 | 2 |",
		"```",
		"## Real After Fence",
	}, "\n")

	if got := CountMarkdownTables(md); got != 1 {
		t.Fatalf("CountMarkdownTables = %d, want 1", got)
	}
	_, cards := renderCards(t, md, 6000, 5)
	els := cards[0].elements()
	tables := byTag(els, "table")
	if len(tables) != 1 {
		t.Fatalf("native tables = %d, want 1", len(tables))
	}
	rows := tables[0]["rows"].([]any)
	if len(rows) != 1 {
		t.Fatalf("table rows = %d, want 1: %v", len(rows), rows)
	}
	urls, _ := buttonURLs(els)
	if len(urls) != 0 {
		t.Fatalf("fence info URL leaked into buttons: %v", urls)
	}
	var headings []string
	for _, el := range els {
		if el["text_size"] == "heading" {
			headings = append(headings, el["content"].(string))
		}
	}
	if len(headings) != 1 || headings[0] != "**Real After Fence**" {
		t.Fatalf("headings = %v, want [**Real After Fence**]", headings)
	}
}

func TestLimitMarkdownTablesPreservesFollowingIndentedCodeBlock(t *testing.T) {
	md := strings.Join([]string{
		"| a | b |",
		"|---|---|",
		"| 1 | 2 |",
		"",
		"    | c | d |",
		"    |---|---|",
		"    | 3 | 4 |",
	}, "\n")

	if got := CountMarkdownTables(md); got != 1 {
		t.Fatalf("CountMarkdownTables = %d, want 1", got)
	}
	out1, kept1 := LimitMarkdownTables(md, 0)
	if kept1 != 0 {
		t.Fatalf("kept1 = %d, want 0", kept1)
	}
	if got := CountMarkdownTables(out1); got != 0 {
		t.Fatalf("CountMarkdownTables(out1) = %d, want 0:\n%s", got, out1)
	}
	if !strings.Contains(out1, "    | c | d |") {
		t.Fatalf("indented code block was unexpectedly altered:\n%s", out1)
	}
	out2, kept2 := LimitMarkdownTables(out1, 0)
	if out2 != out1 || kept2 != kept1 {
		t.Fatalf("LimitMarkdownTables not idempotent:\nout1:\n%s\nout2:\n%s", out1, out2)
	}
}

func TestAnswerCodeBlockAndTableInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nBlocks := rapid.IntRange(1, 14).Draw(rt, "nBlocks")
		var (
			parts        []string
			sentinelURLs = map[string]bool{}
			tableCount   int
			sentinelIdx  int
		)

		for b := 0; b < nBlocks; b++ {
			kind := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("kind_%d", b))
			switch kind {
			case 0: // plain paragraph with optional prose link
				if rapid.Bool().Draw(rt, fmt.Sprintf("para_link_%d", b)) {
					parts = append(parts, fmt.Sprintf("Paragraph %d see https://prose.example.invalid/p%d", b, b))
				} else {
					parts = append(parts, fmt.Sprintf("Paragraph %d plain text.", b))
				}
			case 1: // start-of-line inline triple-backtick span
				tok := rapid.SampledFrom([]string{"json", "yaml", "a|b", "go"}).Draw(rt, fmt.Sprintf("tok_%d", b))
				tail := rapid.SampledFrom([]string{
					"description",
					"see https://inline-prose.example.invalid/ok",
					"token summary",
				}).Draw(rt, fmt.Sprintf("tail_%d", b))
				parts = append(parts, "```"+tok+"``` "+tail)
			case 2: // 4-space indented code block (guaranteed preceded by blank line via \n\n join)
				sentinelIdx++
				u := fmt.Sprintf("https://sentinel-indent.example.invalid/s%d", sentinelIdx)
				sentinelURLs[u] = true
				indentedLines := []string{
					"    # indented comment",
					"    ## indented subheading",
					"    ---",
					"    PS: indented note",
					"    " + u,
				}
				if rapid.Bool().Draw(rt, fmt.Sprintf("indent_table_%d", b)) {
					indentedLines = append(indentedLines,
						"    | ic1 | ic2 |",
						"    |---|---|",
						"    | v1 | v2 |",
					)
				}
				parts = append(parts, strings.Join(indentedLines, "\n"))
			case 3: // fenced code block (backtick or tilde, optionally inside list)
				sentinelIdx++
				u := fmt.Sprintf("https://sentinel-fence.example.invalid/f%d", sentinelIdx)
				sentinelURLs[u] = true
				ch := rapid.SampledFrom([]string{"`", "~"}).Draw(rt, fmt.Sprintf("fch_%d", b))
				flen := rapid.IntRange(3, 5).Draw(rt, fmt.Sprintf("flen_%d", b))
				fence := strings.Repeat(ch, flen)
				info := rapid.SampledFrom([]string{"", "go", "sh", "txt | pipe"}).Draw(rt, fmt.Sprintf("finfo_%d", b))
				inList := rapid.Bool().Draw(rt, fmt.Sprintf("flist_%d", b))
				prefix := ""
				var flines []string
				if inList {
					flines = append(flines, "- Code item")
					prefix = "  "
				}
				flines = append(flines,
					prefix+fence+info,
					prefix+"## fenced heading",
					prefix+"---",
					prefix+"备注：fenced note",
					prefix+u,
					prefix+"| fc1 | fc2 |",
					prefix+"|---|---|",
					prefix+"| 1 | 2 |",
					prefix+fence,
				)
				if inList {
					// End the list container with a top-level line so a following 4-space block
					// is a CommonMark indented code block rather than a list continuation paragraph.
					flines = append(flines, "", "After list.")
				}
				parts = append(parts, strings.Join(flines, "\n"))
			case 4: // GFM pipe table (capped at 10 per generated document)
				if tableCount >= 10 {
					parts = append(parts, "Filler text.")
					continue
				}
				tableCount++
				rows := rapid.IntRange(1, 3).Draw(rt, fmt.Sprintf("trows_%d", b))
				var tl []string
				tl = append(tl, fmt.Sprintf("| H%dA | H%dB |", tableCount, tableCount), "|---|---|")
				for r := 0; r < rows; r++ {
					tl = append(tl, fmt.Sprintf("| cell-%d-%d | val-%d |", tableCount, r, r))
				}
				if rapid.Bool().Draw(rt, fmt.Sprintf("tpipefence_%d", b)) {
					sentinelIdx++
					u := fmt.Sprintf("https://sentinel-after-table.example.invalid/t%d", sentinelIdx)
					sentinelURLs[u] = true
					tl = append(tl,
						"```bash | "+u,
						"| fake | table |",
						"|---|---|",
						"| 9 | 9 |",
						"```",
					)
				}
				parts = append(parts, strings.Join(tl, "\n"))
			case 5: // section heading + divider
				parts = append(parts, fmt.Sprintf("## Section %d\n\nBody %d.", b, b))
			}
		}

		md := strings.Join(parts, "\n\n")

		// Property 1 & 2: RenderAnswerWithImages never extracts sentinel URLs from code blocks,
		// keeps every card within MaxCardTables, and satisfies ValidateCardNesting.
		ans := RenderAnswerWithImages(context.Background(), md, 6000, 10, nil, nil)
		for i, part := range ans.Parts {
			card := part.Fill(part.Card("summary"))
			raw := card.JSON()
			if err := ValidateCardNesting(raw); err != nil {
				rt.Fatalf("part %d ValidateCardNesting failed: %v\nmd:\n%s\njson:\n%s", i, err, md, raw)
			}
			var m decoded
			if err := json.Unmarshal([]byte(raw), &m); err != nil {
				rt.Fatalf("part %d bad JSON: %v", i, err)
			}
			els := m.elements()
			native, mdTables := countCardTables(els)
			if native+mdTables > MaxCardTables {
				rt.Fatalf("part %d total tables = %d (native=%d markdown=%d), exceeds MaxCardTables=%d\nmd:\n%s",
					i, native+mdTables, native, mdTables, MaxCardTables, md)
			}
			urls, _ := buttonURLs(els)
			for _, u := range urls {
				if sentinelURLs[u] {
					rt.Fatalf("part %d leaked code-block sentinel URL %q into open_url buttons\nmd:\n%s", i, u, md)
				}
			}
		}

		// Property 3: LimitMarkdownTables bounds table count and is strictly idempotent.
		limit := rapid.IntRange(-1, 7).Draw(rt, "limit")
		out1, kept1 := LimitMarkdownTables(md, limit)
		gotCount := CountMarkdownTables(out1)
		if limit >= 0 && gotCount > limit {
			rt.Fatalf("LimitMarkdownTables(limit=%d) left %d tables\nmd:\n%s\nout:\n%s", limit, gotCount, md, out1)
		}
		if kept1 != gotCount {
			rt.Fatalf("LimitMarkdownTables(limit=%d) reported kept=%d but CountMarkdownTables(out)=%d\nmd:\n%s\nout:\n%s",
				limit, kept1, gotCount, md, out1)
		}
		out2, kept2 := LimitMarkdownTables(out1, limit)
		if out2 != out1 || kept2 != kept1 {
			rt.Fatalf("LimitMarkdownTables(limit=%d) not idempotent: kept %d -> %d\nmd:\n%s\nout1:\n%s\nout2:\n%s",
				limit, kept1, kept2, md, out1, out2)
		}
	})
}

func TestAnswerListNestedIndentedCodeBlocks(t *testing.T) {
	cases := []struct {
		name           string
		md             string
		wantProseURL   string
		wantHeading    string
		wantCodeSubstr []string
	}{
		{
			name: "unordered list item baseCol=2 indented code block",
			md: strings.Join([]string{
				"- Item intro",
				"",
				"      # fake title inside list code",
				"      ## fake section inside list code",
				"      ---",
				"      PS: fake notation inside list code",
				"      https://sentinel-list-code.example.invalid/u1",
				"      | lc1 | lc2 |",
				"      |---|---|",
				"      | a | b |",
				"",
				"      | lc3 | lc4 |",
				"      |---|---|",
				"      | c | d |",
				"",
				"## Real Section",
				"See https://prose.example.invalid/u1",
			}, "\n"),
			wantProseURL: "https://prose.example.invalid/u1",
			wantHeading:  "**Real Section**",
			wantCodeSubstr: []string{
				"      # fake title inside list code",
				"      | lc1 | lc2 |",
				"      | lc3 | lc4 |",
			},
		},
		{
			name: "ordered list items baseCol=3 and baseCol=4 indented code blocks",
			md: strings.Join([]string{
				"1. Ordered three",
				"",
				"       ## fake ordered3 heading",
				"       ---",
				"       https://sentinel-ord3.example.invalid/x",
				"       | o1 | o2 |",
				"       |---|---|",
				"       | 1 | 2 |",
				"",
				"10. Ordered four",
				"",
				"        ## fake ordered4 heading",
				"        https://sentinel-ord4.example.invalid/y",
				"        | o3 | o4 |",
				"        |---|---|",
				"        | 3 | 4 |",
				"",
				"## After Ordered",
				"See https://prose.example.invalid/ord",
			}, "\n"),
			wantProseURL: "https://prose.example.invalid/ord",
			wantHeading:  "**After Ordered**",
			wantCodeSubstr: []string{
				"       | o1 | o2 |",
				"        | o3 | o4 |",
			},
		},
		{
			name: "two-level nested list indented code block including fake fence",
			md: strings.Join([]string{
				"- Outer",
				"  - Inner",
				"",
				"        ```md",
				"        ## fake nested heading",
				"        ---",
				"        https://sentinel-nested.example.invalid/z",
				"        | n1 | n2 |",
				"        |---|---|",
				"        | 1 | 2 |",
				"",
				"  - Sibling item with https://prose.example.invalid/nested",
				"## Real After Nested",
			}, "\n"),
			wantProseURL: "https://prose.example.invalid/nested",
			wantHeading:  "**Real After Nested**",
			wantCodeSubstr: []string{
				"          ```md",
				"          | n1 | n2 |",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CountMarkdownTables(tc.md); got != 0 {
				t.Fatalf("CountMarkdownTables = %d, want 0", got)
			}
			if out, kept := LimitMarkdownTables(tc.md, 0); kept != 0 || out != tc.md {
				t.Fatalf("LimitMarkdownTables touched list-nested indented code: kept=%d changed=%v", kept, out != tc.md)
			}

			a, cards := renderCards(t, tc.md, 6000, 5)
			if len(cards) != 1 || a.Clipped {
				t.Fatalf("parts=%d clipped=%v, want 1/false", len(cards), a.Clipped)
			}
			c := cards[0]
			if c.header() != nil {
				t.Fatalf("list-nested indented code created unexpected header: %v", c.header())
			}
			els := c.elements()
			native, mdTables := countCardTables(els)
			if native != 0 || mdTables != 0 {
				t.Fatalf("list-nested indented code leaked tables: native=%d markdown=%d", native, mdTables)
			}
			var headings []string
			for _, el := range els {
				if el["text_size"] == "heading" {
					headings = append(headings, el["content"].(string))
				}
				if el["text_size"] == "notation" {
					t.Fatalf("list-nested indented code emitted unexpected notation: %v", el)
				}
			}
			if len(headings) != 1 || headings[0] != tc.wantHeading {
				t.Fatalf("headings = %v, want [%s]", headings, tc.wantHeading)
			}
			urls, _ := buttonURLs(els)
			if len(urls) != 1 || urls[0] != tc.wantProseURL {
				t.Fatalf("button URLs = %v, want [%s]", urls, tc.wantProseURL)
			}
			body := allContent(els)
			for _, sub := range tc.wantCodeSubstr {
				if !strings.Contains(body, sub) {
					t.Fatalf("missing code substring %q in rendered body:\n%s", sub, body)
				}
			}
		})
	}
}

func TestAnswerListNestedIndentedCodeInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nBlocks := rapid.IntRange(2, 12).Draw(rt, "nBlocks")
		var (
			parts        []string
			sentinelURLs = map[string]bool{}
			codeTokens   []string
			tableCount   int
			sentinelIdx  int
		)

		for b := 0; b < nBlocks; b++ {
			kind := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("kind_%d", b))
			switch kind {
			case 0: // 1-level or 2-level list item with baseCol+4 indented code block
				sentinelIdx++
				u := fmt.Sprintf("https://sentinel-list-indent.example.invalid/s%d", sentinelIdx)
				sentinelURLs[u] = true
				outerMarker := rapid.SampledFrom([]string{"- ", "1. ", "10. "}).Draw(rt, fmt.Sprintf("om_%d", b))
				nested := rapid.Bool().Draw(rt, fmt.Sprintf("nested_%d", b))
				extra := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("extra_%d", b))
				fakeFence := rapid.Bool().Draw(rt, fmt.Sprintf("ff_%d", b))
				innerBlank := rapid.Bool().Draw(rt, fmt.Sprintf("ib_%d", b))

				var bl []string
				bl = append(bl, outerMarker+fmt.Sprintf("Item %d", b))
				baseCol := len(outerMarker)
				if nested {
					innerMarker := rapid.SampledFrom([]string{"- ", "1. "}).Draw(rt, fmt.Sprintf("im_%d", b))
					bl = append(bl, strings.Repeat(" ", baseCol)+innerMarker+fmt.Sprintf("Sub %d", b))
					baseCol += len(innerMarker)
				}
				codeIndent := strings.Repeat(" ", baseCol+4+extra)
				tok := fmt.Sprintf("code_tok_%d", sentinelIdx)
				codeTokens = append(codeTokens, tok)
				bl = append(bl, "")
				if fakeFence {
					bl = append(bl, codeIndent+"```md")
				}
				bl = append(bl,
					codeIndent+"# "+tok,
					codeIndent+"---",
					codeIndent+u,
					codeIndent+"| k1 | k2 |",
					codeIndent+"|---|---|",
					codeIndent+"| "+tok+" | v |",
				)
				if innerBlank {
					bl = append(bl, "", codeIndent+"**keep:**"+tok)
				}
				// Optionally add a baseCol..baseCol+3 continuation or nested list item after exiting code.
				if rapid.Bool().Draw(rt, fmt.Sprintf("cont_%d", b)) {
					contIndent := strings.Repeat(" ", baseCol+rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("ci_%d", b)))
					bl = append(bl, "", contIndent+"- Follow-up sub-item")
				}
				bl = append(bl, "", fmt.Sprintf("End list %d.", b))
				parts = append(parts, strings.Join(bl, "\n"))
			case 1: // real GFM pipe table (up to 10)
				if tableCount >= 10 {
					parts = append(parts, fmt.Sprintf("Plain paragraph %d.", b))
					continue
				}
				tableCount++
				var tl []string
				tl = append(tl, fmt.Sprintf("| T%dA | T%dB |", tableCount, tableCount), "|---|---|")
				rows := rapid.IntRange(1, 2).Draw(rt, fmt.Sprintf("tr_%d", b))
				for r := 0; r < rows; r++ {
					tl = append(tl, fmt.Sprintf("| r%d | v%d |", r, r))
				}
				parts = append(parts, strings.Join(tl, "\n"))
			case 2: // normal nested list with blank line (must NOT become code)
				parts = append(parts, strings.Join([]string{
					fmt.Sprintf("- Normal list %d", b),
					"",
					fmt.Sprintf("    - Nested item %d with **bold:**ok", b),
				}, "\n"))
			case 3: // list item with baseCol+3 real fenced code block
				sentinelIdx++
				u := fmt.Sprintf("https://sentinel-list-fence.example.invalid/f%d", sentinelIdx)
				sentinelURLs[u] = true
				parts = append(parts, strings.Join([]string{
					fmt.Sprintf("- Fenced list %d", b),
					"",
					"     ```go",
					"     ## fenced heading",
					"     " + u,
					"     | fa | fb |",
					"     |---|---|",
					"     | 1 | 2 |",
					"     ```",
					"",
					"After fence list.",
				}, "\n"))
			case 4: // prose with live link
				parts = append(parts, fmt.Sprintf("## Heading %d\n\nSee https://prose.example.invalid/p%d", b, b))
			}
		}

		md := strings.Join(parts, "\n\n")

		// 1. CardMarkdown must be strictly idempotent.
		c1 := CardMarkdown(md)
		if c2 := CardMarkdown(c1); c2 != c1 {
			rt.Fatalf("CardMarkdown not idempotent:\nmd:\n%s\nc1:\n%s\nc2:\n%s", md, c1, c2)
		}

		// 2. LimitMarkdownTables must bound tables, keep idempotence, and never touch list-nested code tokens.
		limit := rapid.IntRange(0, 7).Draw(rt, "limit")
		out1, kept1 := LimitMarkdownTables(md, limit)
		gotCount := CountMarkdownTables(out1)
		if gotCount > limit || kept1 != gotCount {
			rt.Fatalf("LimitMarkdownTables(limit=%d): kept=%d count=%d\nmd:\n%s\nout:\n%s", limit, kept1, gotCount, md, out1)
		}
		out2, kept2 := LimitMarkdownTables(out1, limit)
		if out2 != out1 || kept2 != kept1 {
			rt.Fatalf("LimitMarkdownTables(limit=%d) not idempotent: kept %d -> %d\nout1:\n%s\nout2:\n%s", limit, kept1, kept2, out1, out2)
		}
		for _, tok := range codeTokens {
			if !strings.Contains(out1, "| "+tok+" | v |") {
				rt.Fatalf("LimitMarkdownTables rewrote list-nested indented code table token %q:\nout:\n%s", tok, out1)
			}
		}

		// 3. RenderAnswerWithImages must pass ValidateCardNesting, stay within MaxCardTables, and never leak sentinel URLs.
		ans := RenderAnswerWithImages(context.Background(), md, 6000, 10, nil, nil)
		for i, part := range ans.Parts {
			card := part.Fill(part.Card("summary"))
			raw := card.JSON()
			if err := ValidateCardNesting(raw); err != nil {
				rt.Fatalf("part %d ValidateCardNesting failed: %v\nmd:\n%s\njson:\n%s", i, err, md, raw)
			}
			var m decoded
			if err := json.Unmarshal([]byte(raw), &m); err != nil {
				rt.Fatalf("part %d bad JSON: %v", i, err)
			}
			els := m.elements()
			native, mdTables := countCardTables(els)
			if native+mdTables > MaxCardTables {
				rt.Fatalf("part %d total tables = %d (native=%d markdown=%d), exceeds MaxCardTables=%d\nmd:\n%s",
					i, native+mdTables, native, mdTables, MaxCardTables, md)
			}
			urls, _ := buttonURLs(els)
			for _, u := range urls {
				if sentinelURLs[u] {
					rt.Fatalf("part %d leaked list-nested code sentinel URL %q\nmd:\n%s", i, u, md)
				}
			}
		}
	})
}
