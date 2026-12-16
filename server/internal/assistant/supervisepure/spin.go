package supervisepure

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// spinLines bounds the activity lines a stretch remembers; a line past it counts as a new one.
const spinLines = 64

// SpinWatch is what the hub saw of one agent since its last progress.
type SpinWatch struct {
	Since      time.Time // the stretch began: when the agent was first seen, or its last progress
	ProgressAt time.Time // the last real progress or message, unlike since, never merely the first observation
	LastCall   time.Time // the latest tool call's ActivityAt
	Seen       time.Time // when the agent was last observed
	Calls      int       // tool calls seen in the stretch
	Waits      int       // of them, waits or repeats
	lines      map[string]int
	plan       bool // a plan was seen: planDone and planCur hold
	planDone   int
	planCur    string
	PostPR     bool   // an open delivery PR was created or is associated with the task
	PostPRTask string // the task whose open PR postPR describes; empty until a task binds it
	bgSeen     bool   // background work was observed at least once
	bg         BgProgressSnap
	Step       int // the latest step its reports named
}

func (w *SpinWatch) Restart(now time.Time) {
	w.Since, w.ProgressAt, w.Calls, w.Waits, w.lines = now, now, 0, 0, nil
}

// Observe is observeProgress for a watch whose caller already holds progressBook.mu.
func (w *SpinWatch) Observe(c proto.Session, now time.Time, running func(proto.Workflow) bool) {
	if p := c.Plan; p != nil {
		if w.plan && (p.Done > w.planDone || p.Current != w.planCur) {
			w.Restart(now)
		}
		w.plan, w.planDone, w.planCur = true, p.Done, p.Current
	}
	curBG := BackgroundProgressSnapshot(c, running)
	if w.bgSeen && BackgroundProgressed(w.bg, curBG) {
		w.Restart(now)
	}
	w.bgSeen, w.bg = true, curBG
	if c.ActivityAt == nil || c.Activity == "" || !c.ActivityAt.After(w.LastCall) {
		return
	}
	w.LastCall = *c.ActivityAt
	line := strings.TrimSpace(c.Activity)
	switch kind := ActivityCall(line); {
	case kind == CallProgress:
		w.Restart(now)
	default:
		key := ActivityKey(line)
		if key == "act_github_read" && (w.PostPR || w.lines[line] > 0) || kind == CallNeutral && w.PostPR {
			kind = CallWait
		}
		if kind == CallNeutral && w.lines[line] == 0 {
			w.noteLine(line)
			return
		}
		w.Calls++
		if kind == CallWait || w.lines[line] > 0 {
			w.Waits++
		}
		w.noteLine(line)
	}
}

func (w *SpinWatch) noteLine(line string) {
	if w.lines == nil {
		w.lines = map[string]int{}
	}
	if _, ok := w.lines[line]; ok || len(w.lines) < spinLines {
		w.lines[line]++
	}
}

// TopLines are the n activity lines seen most in the stretch, the most first: what it keeps doing.
func (w *SpinWatch) TopLines(n int) string {
	type seen struct {
		line  string
		count int
	}
	list := make([]seen, 0, len(w.lines))
	for l, c := range w.lines {
		list = append(list, seen{l, c})
	}
	slices.SortFunc(list, func(a, b seen) int { return cmp.Or(b.count-a.count, strings.Compare(a.line, b.line)) })
	out := make([]string, 0, n)
	for i := 0; i < len(list) && i < n; i++ {
		out = append(out, list[i].line)
	}
	return strings.Join(out, "; ")
}
