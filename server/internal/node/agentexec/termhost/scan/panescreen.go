package scan

import (
	"context"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/screen"
)

func ScreenRange(source string, lines int) (string, int) {
	if source != "recent" {
		source = "visible"
	}
	if limit := map[string]int{"visible": 400, "recent": 20000}[source]; lines <= 0 || lines > limit {
		lines = min(max(lines, 60), limit)
	}
	return source, lines
}

// Recent returns output above a separate screen when the host supplies scrollback.
func (n Inventory) Recent(ctx context.Context, pane string, lines int, ansi bool) (string, bool) {
	if all, _, ok := n.scrollback(ctx, pane, lines); ok {
		all = all[max(0, len(all)-lines):]
		eol := "\n"
		if ansi {
			eol = "\r\n" // plain rows, ended as colored ones are
		}
		return strings.Join(all, eol) + eol, true
	}
	return "", false
}

// herdr keeps about 1000 lines per pane readable (pane read caps there whatever --lines asks); older output is only
// in Claude's transcript.
const herdrScrollbackLines = 1000

type screenPage struct {
	Text    string `json:"text"`
	HasMore bool   `json:"has_more"`
	AtLimit bool   `json:"at_limit"`
	Dropped *bool  `json:"dropped,omitempty"`
}

// Before returns up to `lines` lines of the pane's scrollback right before the anchor (the first lines the phone
// already shows). Located by content, not by offset from the end, so output arriving meanwhile shifts nothing.
// loaded is how many lines the phone already has (from the end): Claude's redraws push the same screens into the
// scrollback again and again, so the anchor can match in several places — the one nearest len-loaded is ours.
// With ansi the page keeps its colors; the anchor is still matched on the plain text.
func (n Inventory) Before(ctx context.Context, pane string, anchor []string, lines, loaded int, ansi bool, readANSI func(context.Context, string, string, int) (string, error)) (*screenPage, error) {
	if lines <= 0 || lines > 500 {
		lines = 200
	}
	if all, dropped, ok := n.scrollback(ctx, pane, 0); ok {
		text, hasMore, atLimit, outDropped := termhost.PageBefore(all, anchor, lines, loaded, dropped)
		return &screenPage{Text: text, HasMore: hasMore, AtLimit: atLimit, Dropped: &outDropped}, nil
	}
	text, err := n.readPane(ctx, pane, "recent", herdrScrollbackLines)
	if err != nil {
		return nil, err
	}
	all := strings.Split(strings.TrimRight(text, "\n"), "\n")
	at := termhost.NearestBlock(all, anchor, len(all)-loaded)
	if at < 0 { // the anchor scrolled out of the kept window: nothing older can be placed before it
		return &screenPage{AtLimit: len(all) >= herdrScrollbackLines-20}, nil
	}
	start := max(at-lines, 0)
	page := all[start:at]
	if ansi {
		// The same rows with their colors: herdr reads both from one grid, so row i is row i — unless output arrived
		// between the two reads (a full scrollback then keeps its row count but shifts), so the colored rows are used
		// only when they show the plain page's text; otherwise the plain page is still right.
		if colored, err := readANSI(ctx, pane, "recent", herdrScrollbackLines); err == nil {
			rows := strings.Split(strings.TrimRight(strings.ReplaceAll(colored, "\r\n", "\n"), "\n"), "\n")
			if len(rows) == len(all) && SameRows(page, rows[start:at]) {
				page = rows[start:at]
			}
		}
	}
	return &screenPage{
		Text:    strings.Join(page, "\n"),
		HasMore: start > 0,
		// The start of what herdr keeps: older output was dropped (long panes) or never existed (short ones).
		AtLimit: start == 0 && len(all) >= herdrScrollbackLines-20,
	}, nil
}

// scrollback is what a client shows of a pane whose host keeps the output apart from the screen (host.Scrollbacker,
// Orca): the host's earlier output down to where the screen begins, then the screen as the plain read gives it — what
// the client polling it shows, so its anchor is found there. lines (0: all the host has) is how many lines from the
// end the caller wants. dropped: the host has no output older than the first line any more. ok false: the host has
// nothing to give (another kind of host, nothing above the screen, a failed read), and the caller reads as before.
func (n Inventory) scrollback(ctx context.Context, pane string, lines int) (all []string, dropped, ok bool) {
	sb, ref, err := PaneCap[host.Scrollbacker](n.hosts, pane)
	if err != nil {
		return nil, false, false
	}
	want := 0
	if lines > 0 {
		// The output's last lines are the screen's again (with blank lines the screen read leaves out): room for them.
		want = lines + scrollbackScreenRoom
	}
	out, dropped, err := sb.Scrollback(ctx, ref, want)
	if err != nil || len(out) == 0 {
		return nil, false, false
	}
	text, err := n.readPane(ctx, pane, "visible", 400)
	if err != nil {
		return nil, false, false
	}
	var shown []string
	if strings.TrimSpace(text) != "" {
		shown = strings.Split(strings.TrimRight(text, "\n"), "\n")
	}
	return termhost.AboveScreen(out, shown), dropped, true
}

// scrollbackScreenRoom: the lines of output a screen may take, asked for on top of what a caller wants (Orca's screen
// read sends at most 120 rows, and leaves blank ones out).
const scrollbackScreenRoom = 250

// SameRows: colored rows show the plain ones, trailing white space aside (herdr's plain read drops it all: the
// no-break space after an empty box's ❯, an ideographic space).
func SameRows(plain, colored []string) bool {
	for i := range colored {
		if strings.TrimRightFunc(screen.Plain(colored[i]), unicode.IsSpace) != strings.TrimRightFunc(plain[i], unicode.IsSpace) {
			return false
		}
	}
	return true
}

func (n Inventory) readPane(ctx context.Context, pane, source string, lines int) (string, error) {
	h, ref, err := PaneCap[host.Host](n.hosts, pane)
	if err != nil {
		return "", err
	}
	return h.Read(ctx, ref, host.ReadOpts{Source: source, Lines: lines})
}

func (n Inventory) ScreenRefresh(pane string) int64 {
	if pane == "" {
		return 0
	}
	h, _, err := PaneCap[host.Host](n.hosts, pane)
	if err != nil {
		return 0
	}
	if q, ok := h.(host.QuickScreen); ok {
		return q.ScreenRefresh().Milliseconds()
	}
	return 0
}
