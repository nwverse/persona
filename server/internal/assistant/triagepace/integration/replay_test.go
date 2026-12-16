package integration_test

import (
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A synthetic day of an owner's Inbox, replayed twice through the assistant's own Inbox (InboxCollected: triage,
// admission of a plugin's new items, the recheck of open "Needs you" items) with a model that counts its calls and the
// pacing's fake clock: once with the pacing off for triage (inbox.triage_cooldown_minutes 0, which asks about every
// change as the Inbox did before) and the recheck every 20 minutes as before, once with the defaults. What is aimed at
// the owner is decided by the day's generator (a direct message, an @ of the owner with or without a position, the
// owner's name or an alias in any width, a reply to or in the topic of the owner's own message, a review request), not
// by the rules under test; each must reach the model in the round it arrives. The old recheck and admission are
// counted from the same rounds and reads (the recheck asked about any newer message, the admission asked every held
// item every round). The model is down from 13:00 to 14:00.

// replayConvo is one conversation of the day and how it talks.
type replayConvo struct {
	name, source, kind string
	group              bool
	perHour            float64
	from, to           int // hours
	atMe, named, reply float64
	mine, atAll        float64
	review             float64 // the connector's rule aims the move at the owner (a review request)
	start              int     // hour it first appears (a plugin's new thread)
}

var day = []replayConvo{
	{name: "team", source: "lark", kind: "group", group: true, perHour: 10, from: 9, to: 20, atMe: 0.03, named: 0.03, reply: 0.04, mine: 0.04, atAll: 0.01},
	{name: "project", source: "lark", kind: "group", group: true, perHour: 7, from: 9, to: 19, atMe: 0.03, named: 0.03, reply: 0.04, mine: 0.04},
	{name: "oncall", source: "lark", kind: "group", group: true, perHour: 4, from: 0, to: 24, atMe: 0.03, named: 0.02, atAll: 0.02},
	{name: "social", source: "lark", kind: "group", group: true, perHour: 8, from: 11, to: 23},
	{name: "dm-a", source: "lark", kind: "dm", perHour: 2, from: 9, to: 19, mine: 0.3},
	{name: "dm-b", source: "lark", kind: "dm", perHour: 1, from: 10, to: 20, mine: 0.3},
	{name: "alerts", source: "lark", kind: "bot", perHour: 3, from: 0, to: 24},
	{name: "pr-1", source: "gh", kind: "comment", perHour: 0.8, from: 9, to: 19, review: 0.1, named: 0.1},
	{name: "pr-2", source: "gh", kind: "comment", perHour: 0.6, from: 9, to: 19, review: 0.1},
	{name: "issue-3", source: "gh", kind: "comment", perHour: 0.5, from: 9, to: 21, named: 0.1},
	{name: "plugin-1", source: "plugin", kind: "comment", perHour: 0.5, from: 13, to: 17, start: 13},
	{name: "plugin-2", source: "plugin", kind: "comment", perHour: 0.5, from: 13, to: 17, start: 13},
	{name: "plugin-3", source: "plugin", kind: "comment", perHour: 0.5, from: 9, to: 12, start: 9},
}

// replayMsg is one message of the day; aimed says the generator made it aimed at the owner.
type replayMsg struct {
	at    time.Duration
	convo int
	text  string
	opt   msgOpt
	reply bool // a reply to the owner's own last message
	topic bool // in the topic of the owner's own last message
	rule  bool // the connector's rule aims it at the owner
	aimed bool
}

func replayMessages() []replayMsg {
	rng := rand.New(rand.NewPCG(2026, 12))
	var out []replayMsg
	for i, c := range day {
		for minute := c.from * 60; minute < c.to*60; minute++ {
			if rng.Float64() >= c.perHour/60 && minute != c.start*60+5 { // a plugin's thread starts at its hour's :05
				continue
			}
			m := replayMsg{at: time.Duration(minute)*time.Minute + time.Duration(rng.IntN(50))*time.Second, convo: i, text: "an update"}
			switch r := rng.Float64(); {
			case r < c.atMe:
				m.opt.atMe, m.aimed, m.text = true, true, "please have a look"
				m.opt.noPosition = rng.IntN(3) == 0
			case r < c.atMe+c.named:
				m.aimed = true
				m.text = []string{"Lex might know", "ask Alex Example", "Abc owns this", "LEX, ping"}[rng.IntN(4)]
			case r < c.atMe+c.named+c.reply:
				m.aimed, m.text = true, "done, see above"
				if rng.IntN(2) == 0 {
					m.reply = true
				} else {
					m.topic = true
				}
			case r < c.atMe+c.named+c.reply+c.mine:
				m.opt.mine, m.text = true, "noted"
			case r < c.atMe+c.named+c.reply+c.mine+c.atAll:
				m.opt.atAll, m.text = true, "@all heads up: maintenance tonight"
			case r < c.atMe+c.named+c.reply+c.mine+c.atAll+c.review:
				m.rule, m.aimed, m.text = true, true, "review requested"
			}
			if c.kind == "dm" && !m.opt.mine {
				m.aimed = true
			}
			out = append(out, m)
		}
	}
	slices.SortStableFunc(out, func(a, b replayMsg) int { return int(a.at - b.at) })
	return out
}

// replayCount is what one replay counted.
type replayCount struct {
	triage, triageOutage, admission, recheck, oldRecheck, oldAdmission, aimed, late, reads int
	lateWhy                                                                                []string
}

func replay(t *testing.T, s settings) replayCount {
	e := newEnv(t, s)
	msgs := replayMessages()
	dayStart := e.clock.Now()
	outageFrom, outageTo := dayStart.Add(13*time.Hour), dayStart.Add(14*time.Hour)
	var convs []*convo
	for _, c := range day {
		if c.source == "lark" {
			convs = append(convs, e.larkChat(c.name, c.kind, c.group))
		} else {
			convs = append(convs, e.thread(c.source, c.name, c.kind, ""))
		}
	}
	aimed := map[string]bool{}
	tokenConvo := map[string]int{}
	ownLast := map[int]string{}
	e.model.set(func(m *model) {
		m.tier = func(user string) string {
			for _, tok := range tokenRe.FindAllString(user, -1) {
				if aimed[tok] {
					return "action"
				}
			}
			return "fyi"
		}
	})
	// The old recheck asked about any message newer than the last one it asked about.
	var count replayCount
	oldSeen := map[*convo]string{}
	e.hub.onRead = func(c *convo, anchor string) {
		newest, after := "", false
		for _, m := range c.around() {
			if after {
				newest = m.Pos
			}
			after = after || m.ID == anchor
		}
		if newest != "" && newest != oldSeen[c] {
			oldSeen[c] = newest
			count.oldRecheck++
		}
	}
	var rounds []time.Duration
	for _, m := range msgs {
		rounds = append(rounds, m.at+3*time.Second)
	}
	for at := time.Duration(0); at < 24*time.Hour; at += 2 * time.Minute {
		rounds = append(rounds, at)
	}
	slices.Sort(rounds)
	rounds = slices.Compact(rounds)
	next := 0
	held := map[time.Time][]int{} // by round: the plugin threads held back, not admitted yet
	for _, at := range rounds {
		e.clock.Set(dayStart.Add(at))
		now := e.clock.Now()
		var urgent []string
		for ; next < len(msgs) && msgs[next].at <= at; next++ {
			m := msgs[next]
			c := convs[m.convo]
			if m.reply {
				m.opt.replyTo = ownLast[m.convo]
			}
			if m.topic {
				m.opt.topic = ownLast[m.convo]
			}
			if (m.reply || m.topic) && ownLast[m.convo] == "" {
				m.aimed = false // the owner has not written there yet: a plain message
			}
			c.rule = map[bool]string{true: "action", false: ""}[m.rule]
			tok, id := c.say(dayStart.Add(m.at), "Person "+strconv.Itoa(next%7), m.text, m.opt)
			tokenConvo[tok] = m.convo
			if m.opt.mine {
				ownLast[m.convo] = id
			}
			if m.aimed {
				aimed[tok] = true
				urgent = append(urgent, tok)
			}
		}
		e.model.set(func(m *model) { m.down = !now.Before(outageFrom) && now.Before(outageTo) })
		for i, c := range convs {
			if day[i].source == "plugin" && c.last > 0 && !e.stored(c) {
				count.oldAdmission++ // the old admission asked every held item every round
				held[now] = append(held[now], i)
			}
		}
		e.round()
		for _, tok := range urgent {
			count.aimed++
			if seen, ok := e.model.seenAt(tok); !ok || seen.After(now) {
				count.late++
				count.lateWhy = append(count.lateWhy, tok+" in "+day[tokenConvo[tok]].name+" at "+now.Sub(dayStart).String())
			}
		}
	}
	e.model.mu.Lock()
	for _, c := range e.model.calls {
		admitting := slices.ContainsFunc(c.tokens, func(tok string) bool { return slices.Contains(held[c.at], tokenConvo[tok]) })
		switch {
		case admitting:
			count.admission++
		case !c.at.Before(outageFrom) && c.at.Before(outageTo):
			count.triageOutage++
		default:
			count.triage++
		}
	}
	count.recheck = e.model.recheck
	e.model.mu.Unlock()
	count.reads = int(e.hub.reads.Load())
	return count
}

func TestReplayDayThroughTheInbox(t *testing.T) {
	before := replay(t, settings{"inbox_triage_cooldown_minutes": 0, "inbox_recheck_minutes": 20})
	after := replay(t, nil)
	for _, r := range []replayCount{before, after} {
		if r.aimed == 0 || r.late != 0 {
			t.Errorf("%d messages aimed at the owner, %d not sorted in the round they arrived: %s", r.aimed, r.late,
				strings.Join(r.lateWhy, "; "))
		}
	}
	type line struct {
		name          string
		before, after int
	}
	lines := []line{
		{"triage, model up", before.triage, after.triage},
		{"triage, model down 13-14h", before.triageOutage, after.triageOutage},
		{"admission of new plugin items", before.oldAdmission, after.admission},
		{"recheck", before.oldRecheck, after.recheck},
	}
	total := line{name: "total"}
	for _, l := range lines {
		total.before += l.before
		total.after += l.after
		t.Logf("%-32s before %4d  after %4d  (%+.0f%%)", l.name, l.before, l.after, pct(l.before, l.after))
	}
	t.Logf("%-32s before %4d  after %4d  (%+.0f%%); %d messages aimed at the owner, none late; recheck reads %d → %d; "+
		"production admission asks before (with backoff already on) %d", total.name, total.before, total.after,
		pct(total.before, total.after), after.aimed, before.reads, after.reads, before.admission)
	if after.triage >= before.triage || total.after >= total.before {
		t.Errorf("no drop: triage %d → %d, total %d → %d", before.triage, after.triage, total.before, total.after)
	}
}

func pct(before, after int) float64 {
	if before == 0 {
		return 0
	}
	return 100 * float64(after-before) / float64(before)
}
