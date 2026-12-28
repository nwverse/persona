package panes

import (
	"cmp"
	"iter"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	agyAgent = "agy"
	// AgyPresenceSource is the session source of a conversation read from the presence lock of a pane's process.
	AgyPresenceSource = "herdr-core:agy-presence"
	agyHerdrSource    = "herdr:antigravity_cli"
	agyToolLanded     = "PostToolUse"
)

// AgyReportGrace is how long a report may wait for its pane to show up in a host's list: the hook can be quicker than the
// refresh that lists the pane.
const AgyReportGrace = 15 * time.Second

var agyConversationRe = lazyre.New(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// AgyConversation is the conversation the host names for an Antigravity row, "" for none. Persona's own hooks report
// too (AgyReport): AgyReported is the two together.
func AgyConversation(a host.Agent) string {
	s := a.AgentSession
	if a.Agent == agyAgent && s != nil && (s.Source == agyHerdrSource || s.Source == AgyPresenceSource) &&
		s.Agent == agyAgent && s.Kind == "id" && agyConversationRe.MatchString(s.Value) {
		return s.Value
	}
	return ""
}

// AgyPair is the conversation the host names for a pane and the one its hook reported last, "" for none.
type AgyPair struct{ herdr, hook string }

// NewAgyPair is the pair of the two reporters.
func NewAgyPair(herdr, hook string) AgyPair { return AgyPair{herdr: herdr, hook: hook} }

// Herdr is the conversation the host names.
func (p AgyPair) Herdr() string { return p.herdr }

// Hook is the conversation the hook reported.
func (p AgyPair) Hook() string { return p.hook }

// AgyBinding is the conversation last accepted for a pane, never a built-in subagent's. The zero value is none.
type AgyBinding struct {
	conversation string
	verified     bool
	verifiedFor  AgyPair // the reports that led to it, so the same pair is not looked up on disk again (#32816)
}

// NewAgyBinding is the binding a look at the pane's reports came to.
func NewAgyBinding(conversation string, verified bool, verifiedFor AgyPair) AgyBinding {
	return AgyBinding{conversation: conversation, verified: verified, verifiedFor: verifiedFor}
}

// Conversation is the accepted conversation, "" for none.
func (b AgyBinding) Conversation() string { return b.conversation }

// Verified says that the conversation's transcript confirmed it.
func (b AgyBinding) Verified() bool { return b.verified }

// VerifiedFor is the pair of reports that led to it.
func (b AgyBinding) VerifiedFor() AgyPair { return b.verifiedFor }

// AgyReport is what a pane's last hook said. It is comparable: an equal one means nothing was reported since. The zero
// value is no report.
type AgyReport struct {
	conversation, path, event string
	at                        time.Time
	promptDigest              string
	invocationSteps           int
	settled                   bool
	// toolReports counts this conversation's PostToolUse reports: each is a step that just landed, and the list is
	// rebuilt so the row's activity follows it without any polling of the node's own (#26900).
	toolReports  int
	loopbackAddr string
	pid          int
}

// NewAgyReport is one hook's report of the conversation in its pane, at the time the node took it.
func NewAgyReport(conversation, path, event string, at time.Time) AgyReport {
	return AgyReport{conversation: conversation, path: path, event: event, at: at}
}

// WithTurn adds which prompt the turn answers, how many steps it had taken and whether it has settled.
func (r AgyReport) WithTurn(promptDigest string, invocationSteps int, settled bool) AgyReport {
	r.promptDigest, r.invocationSteps, r.settled = promptDigest, invocationSteps, settled
	return r
}

// WithProcess adds where the reporting process listens and its pid.
func (r AgyReport) WithProcess(loopbackAddr string, pid int) AgyReport {
	r.loopbackAddr, r.pid = loopbackAddr, pid
	return r
}

// Conversation is the reported conversation.
func (r AgyReport) Conversation() string { return r.conversation }

// Event is the hook event the report stands at.
func (r AgyReport) Event() string { return r.event }

// At is when the node took the report.
func (r AgyReport) At() time.Time { return r.at }

// PromptDigest names the prompt the turn answers.
func (r AgyReport) PromptDigest() string { return r.promptDigest }

// InvocationSteps is how many steps the invocation had taken.
func (r AgyReport) InvocationSteps() int { return r.invocationSteps }

// Settled says that the turn is over.
func (r AgyReport) Settled() bool { return r.settled }

// Process is where the reporting process listens and its pid, "" and 0 when it did not say.
func (r AgyReport) Process() (loopbackAddr string, pid int) { return r.loopbackAddr, r.pid }

// after is what the pane's report becomes when r comes in after prev. A tool that lands keeps the turn as it was.
func (r AgyReport) after(prev AgyReport) AgyReport {
	next, same := r, r.conversation == prev.conversation
	next.invocationSteps, next.settled = 0, false
	if same {
		next.loopbackAddr, next.pid = prev.loopbackAddr, prev.pid
	}
	if r.loopbackAddr != "" {
		next.loopbackAddr = r.loopbackAddr
	}
	if r.pid > 0 {
		next.pid = r.pid
	} else if !same {
		next.pid = 0
	}
	switch {
	case r.event == agyToolLanded && same:
		next.path, next.event, next.promptDigest = prev.path, prev.event, prev.promptDigest
		next.invocationSteps, next.settled = prev.invocationSteps, prev.settled
		next.toolReports = prev.toolReports + 1
	case r.event == "PreInvocation":
		next.invocationSteps = r.invocationSteps
	case same && r.promptDigest != "" && r.promptDigest == prev.promptDigest:
		// Stop carries no step count. Keep the current invocation's position so a later repetition of the same
		// prompt cannot inherit this completion.
		next.invocationSteps, next.settled = prev.invocationSteps, r.settled
		next.toolReports = prev.toolReports
	}
	return next
}

// shows says whether a session list built from next differs from one built from r.
func (r AgyReport) shows(next AgyReport) bool {
	next.path, next.at, next.loopbackAddr, next.pid = r.path, r.at, r.loopbackAddr, r.pid
	return r != next
}

// AgyReport is what the hook of pane said last.
func (b *PaneBook) AgyReport(pane string) AgyReport { return b.agyReports[pane] }

// AgyReports goes through the panes whose hook has reported.
func (b *PaneBook) AgyReports() iter.Seq2[string, AgyReport] { return maps.All(b.agyReports) }

// AgyBound is the conversation last accepted for pane.
func (b *PaneBook) AgyBound(pane string) AgyBinding { return b.agyBound[pane] }

// AgyJudged is what a hook's report was judged against, on disk and without the lock.
type AgyJudged struct {
	seen    string
	checked map[string]bool
}

// NewAgyJudged is a judgement against the pane's report of the conversation seen, once the report was found to be of none
// of checked, the conversations left behind in the pane, nor of a subagent of theirs.
func NewAgyJudged(seen string, checked map[string]bool) AgyJudged {
	return AgyJudged{seen: seen, checked: checked}
}

// agyHolds says whether nothing the judgement rests on has changed.
func (b *PaneBook) agyHolds(pane string, judged AgyJudged) bool {
	for conversation := range b.agyCleared[pane] {
		if !judged.checked[conversation] {
			return false
		}
	}
	return b.agyReports[pane].conversation == judged.seen
}

// NoteAgyReport takes the report r of pane's hook. When the judgement does not hold any more nothing changes and ok is
// false: it has to be made again. changed says whether a session list would show the difference.
func (b *PaneBook) NoteAgyReport(pane string, judged AgyJudged, r AgyReport) (changed, ok bool) {
	if !b.agyHolds(pane, judged) {
		return false, false
	}
	prev := b.agyReports[pane]
	next := r.after(prev)
	b.putAgyReport(pane, next)
	return prev.shows(next), true
}

// SeedAgyParent puts pane in parent, the conversation whose subagent r came from. ok is as NoteAgyReport has it.
func (b *PaneBook) SeedAgyParent(pane string, judged AgyJudged, parent string, r AgyReport) (ok bool) {
	if !b.agyHolds(pane, judged) {
		return false
	}
	prev := b.agyReports[pane]
	next := AgyReport{conversation: parent, event: agyToolLanded, at: r.at, loopbackAddr: cmp.Or(r.loopbackAddr, prev.loopbackAddr), pid: prev.pid}
	if r.pid > 0 {
		next.pid = r.pid
	}
	b.putAgyReport(pane, next)
	return true
}

func (b *PaneBook) putAgyReport(pane string, r AgyReport) {
	if b.agyReports == nil {
		b.agyReports = map[string]AgyReport{}
	}
	b.agyReports[pane] = r
}

// AgyCleared says whether a clear of the session in pane left conversation behind.
func (b *PaneBook) AgyCleared(pane, conversation string) bool {
	return conversation != "" && b.agyCleared[pane][conversation]
}

// AgyClearedSet is a copy of the conversations left behind in pane, nil for none.
func (b *PaneBook) AgyClearedSet(pane string) map[string]bool {
	if len(b.agyCleared[pane]) == 0 {
		return nil
	}
	return maps.Clone(b.agyCleared[pane])
}

// AgyClearedIn goes through the panes where conversation was left behind.
func (b *PaneBook) AgyClearedIn(conversation string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for pane, set := range b.agyCleared {
			if set[conversation] && !yield(pane) {
				return
			}
		}
	}
}

func (b *PaneBook) clearAgy(pane, conversation string) bool {
	if pane == "" || conversation == "" || b.agyCleared[pane][conversation] {
		return false
	}
	if b.agyCleared == nil {
		b.agyCleared = map[string]map[string]bool{}
	}
	if b.agyCleared[pane] == nil {
		b.agyCleared[pane] = map[string]bool{}
	}
	b.agyCleared[pane][conversation] = true
	return true
}

// UnclearAgy lets pane run conversations again: a resume of them there is meant.
func (b *PaneBook) UnclearAgy(pane string, conversations ...string) {
	for _, conversation := range conversations {
		b.unclearAgy(pane, conversation)
	}
}

func (b *PaneBook) unclearAgy(pane, conversation string) {
	set := b.agyCleared[pane]
	delete(set, conversation)
	if len(set) == 0 {
		delete(b.agyCleared, pane)
	}
}

// ClearAgyPane leaves behind every conversation known of pane, whose agent has quit for a fresh one: those in known, the
// hook's and what hosts still report. It returns the ones that were not left behind before, for a clear that fails to
// take back (UnclearAgy).
func (b *PaneBook) ClearAgyPane(hosts *HostBook, pane string, known ...string) (added []string) {
	clear := func(conversation string) {
		if b.clearAgy(pane, conversation) {
			added = append(added, conversation)
		}
	}
	for _, conversation := range known {
		clear(conversation)
	}
	clear(b.agyReports[pane].conversation)
	for raw := range hosts.AgyRawForPane(pane) {
		clear(raw)
	}
	for _, rows := range hosts.AllAgents() {
		for _, a := range rows {
			if a.PaneID == pane {
				clear(AgyConversation(a))
			}
		}
	}
	delete(b.agyReports, pane)
	delete(b.agyBound, pane)
	return added
}

// AgyReported is the pair of conversations reported for the row a, without those its pane left behind.
func (b *PaneBook) AgyReported(a host.Agent) AgyPair {
	return AgyPair{herdr: b.agyKept(a.PaneID, AgyConversation(a)), hook: b.agyKept(a.PaneID, b.agyReports[a.PaneID].conversation)}
}

func (b *PaneBook) agyKept(pane, conversation string) string {
	if b.AgyCleared(pane, conversation) {
		return ""
	}
	return conversation
}

// Agreed is the conversation of the pair, "" when both speak and differ: nothing is known then.
func (p AgyPair) Agreed() string {
	if p.herdr != "" && p.hook != "" && p.herdr != p.hook {
		return ""
	}
	return cmp.Or(p.herdr, p.hook)
}

// Names says whether either reporter names conversation.
func (p AgyPair) Names(conversation string) bool {
	return p.herdr == conversation || p.hook == conversation
}

// AgyClaimedElsewhere says whether another pane than pane is reported in conversation. Two reports of one pane that
// differ both count: neither conversation is given out while its owner is contested.
func (b *PaneBook) AgyClaimedElsewhere(hosts *HostBook, pane, conversation string) bool {
	for _, rows := range hosts.AllAgents() {
		for _, a := range rows {
			if a.PaneID != pane && a.Agent == agyAgent && b.AgyReported(a).Names(conversation) {
				return true
			}
		}
	}
	return false
}

// AgyReportsOf is the pair reported for pane, whose live row is id. ok is false without a report, when the hosts do not
// list the pane exactly once with this very pair, and when another pane is reported in either conversation.
func (b *PaneBook) AgyReportsOf(hosts *HostBook, id, pane string) (pair AgyPair, ok bool) {
	a := b.agents[id]
	if a.Agent != agyAgent || a.PaneID != pane {
		return AgyPair{}, false
	}
	pair = b.AgyReported(a)
	if pair == (AgyPair{}) {
		return AgyPair{}, false
	}
	listed := 0
	for _, rows := range hosts.AllAgents() {
		for _, raw := range rows {
			if raw.PaneID != pane {
				continue
			}
			if raw.Agent != agyAgent || b.AgyReported(raw) != pair {
				return AgyPair{}, false
			}
			listed++
		}
	}
	if listed != 1 || pair.herdr != "" && b.AgyClaimedElsewhere(hosts, pane, pair.herdr) ||
		pair.hook != "" && b.AgyClaimedElsewhere(hosts, pane, pair.hook) {
		return AgyPair{}, false
	}
	return pair, true
}

// AgyLook is what the book has of an Antigravity pane at one moment. Which conversation the reports mean is looked up on
// disk, without the lock, and SettleAgy then takes the answer only if the look still holds.
type AgyLook struct {
	pair    AgyPair
	bound   AgyBinding
	cleared map[string]bool
}

// Pair is the reports to look up.
func (l AgyLook) Pair() AgyPair { return l.pair }

// Bound is the conversation accepted before, none when another pane has it by now.
func (l AgyLook) Bound() AgyBinding { return l.bound }

// Cleared are the conversations left behind in the pane. The reader does not change it.
func (l AgyLook) Cleared() map[string]bool { return l.cleared }

// LookAgy is the look at pane, whose live row is id. Without usable reports the pane's binding ends and ok is false.
// known is the conversation when the binding already answers for these reports.
func (b *PaneBook) LookAgy(hosts *HostBook, id, pane string) (look AgyLook, known string, ok bool) {
	pair, ok := b.AgyReportsOf(hosts, id, pane)
	if !ok {
		delete(b.agyBound, pane)
		return AgyLook{}, "", false
	}
	bound := b.agyBound[pane]
	if bound.conversation != "" && b.AgyClaimedElsewhere(hosts, pane, bound.conversation) {
		bound = AgyBinding{}
		delete(b.agyBound, pane)
	}
	if bound.verified && bound.conversation != "" && !b.AgyCleared(pane, bound.conversation) &&
		(bound.verifiedFor == pair || pair.only(bound.conversation)) {
		known = bound.conversation
	}
	return AgyLook{pair: pair, bound: bound, cleared: b.AgyClearedSet(pane)}, known, true
}

// only says that no reporter names another conversation than this one.
func (p AgyPair) only(conversation string) bool {
	return (p.herdr == "" || p.herdr == conversation) && (p.hook == "" || p.hook == conversation)
}

// AgySettled is how SettleAgy ended.
type AgySettled struct{ v uint8 }

var (
	AgyStale     = AgySettled{0} // the look does not hold any more: look again
	AgyLeft      = AgySettled{1} // the conversation was left behind in the pane, whose binding ended
	AgyContested = AgySettled{2} // the conversation is another pane's, and this one's binding ended
	AgyTaken     = AgySettled{3} // next is the pane's binding, or it has none when next names no conversation
)

// SettleAgy makes next the binding of pane, as look led to it. A conversation cleared since makes the look stale, for
// next may be a subagent of it.
func (b *PaneBook) SettleAgy(hosts *HostBook, id, pane string, look AgyLook, next AgyBinding) AgySettled {
	if pair, ok := b.AgyReportsOf(hosts, id, pane); !ok || pair != look.pair {
		return AgyStale
	}
	if b.AgyCleared(pane, next.conversation) {
		delete(b.agyBound, pane)
		return AgyLeft
	}
	if next.conversation == "" {
		delete(b.agyBound, pane)
		return AgyTaken
	}
	for conversation := range b.agyCleared[pane] {
		if !look.cleared[conversation] {
			return AgyStale
		}
	}
	if b.AgyClaimedElsewhere(hosts, pane, next.conversation) {
		delete(b.agyBound, pane)
		return AgyContested
	}
	if b.agyBound == nil {
		b.agyBound = map[string]AgyBinding{}
	}
	b.agyBound[pane] = next
	return AgyTaken
}

// AgyClearedPanes goes through the panes where a conversation was left behind.
func (b *PaneBook) AgyClearedPanes() iter.Seq[string] { return maps.Keys(b.agyCleared) }

// AgyScan is what a scan knows of the Antigravity panes besides its rows.
type AgyScan struct {
	own        map[string]bool
	heard      map[string]bool
	restarting map[string]bool
	at         time.Time
}

// NewAgyScan is the scan at the time at. own are the panes listed under the pane's own row, heard the hosts that
// answered it (nil: every host), and restarting says of each pane with a conversation left behind whether its agent is
// being started again right now.
func NewAgyScan(own, heard, restarting map[string]bool, at time.Time) AgyScan {
	return AgyScan{own: own, heard: heard, restarting: restarting, at: at}
}

// sweepAgy ends what the panes of rows do not bear out any more.
func (b *PaneBook) sweepAgy(hosts *HostBook, rows map[string]host.Agent, scan AgyScan) {
	byPane := map[string]host.Agent{}
	if len(b.agyReports)+len(b.agyCleared) > 0 {
		for _, a := range rows {
			byPane[a.PaneID] = a
		}
	}
	for pane := range b.agyBound {
		if !scan.own[pane] {
			delete(b.agyBound, pane)
		}
	}
	for pane, r := range b.agyReports { // a pane whose agent is gone, or that no host lists any more
		row, listed := byPane[pane]
		if listed && row.Agent != agyAgent || !listed && scan.at.Sub(r.at) > AgyReportGrace {
			delete(b.agyReports, pane)
		}
	}
	for pane, cleared := range b.agyCleared {
		if scan.heard != nil && !scan.heard[host.ParsePane(pane).Kind] {
			continue
		}
		row, listed := byPane[pane]
		switch bound := b.agyBound[pane].conversation; {
		case listed && row.Agent != agyAgent:
			delete(b.agyCleared, pane)
			continue
		case listed && (bound == "" || cleared[bound]):
			continue // the fresh conversation is not known yet
		}
		if restarting, judged := scan.restarting[pane]; !listed && (restarting || !judged) {
			continue // left behind for the agent that is starting there, or since the scan looked
		}
		for conversation := range cleared {
			if AgyConversation(row) != conversation && !b.agyStillReported(hosts, pane, conversation) {
				b.unclearAgy(pane, conversation)
			}
		}
	}
}

// agyStillReported says whether the hook or a host still names conversation for pane, cleared or not.
func (b *PaneBook) agyStillReported(hosts *HostBook, pane, conversation string) bool {
	if b.agyReports[pane].conversation == conversation {
		return true
	}
	for raw := range hosts.AgyRawForPane(pane) {
		if raw == conversation {
			return true
		}
	}
	for _, rows := range hosts.AllAgents() {
		for _, a := range rows {
			if a.PaneID == pane && AgyConversation(a) == conversation {
				return true
			}
		}
	}
	return false
}

// RemoveHostPanes is RemoveKindAgents for hosts that are gone: what was left behind in their panes goes too.
func (b *PaneBook) RemoveHostPanes(kinds []string) {
	b.RemoveKindAgents(kinds)
	maps.DeleteFunc(b.agyCleared, func(pane string, _ map[string]bool) bool {
		return slices.Contains(kinds, host.ParsePane(pane).Kind)
	})
}
