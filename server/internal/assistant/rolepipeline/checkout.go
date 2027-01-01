package rolepipeline

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	checkoutReadMost    = 30 * time.Second
	checkoutNamesMost   = 20  // named for people; the rest is counted
	checkoutTrackedMost = 500 // kept one by one; the rest is kept as one digest, which still tells a change
)

// checkoutReader reaches a task's computers.
type checkoutReader interface {
	Call(ctx context.Context, machine, method string, params, out any) error
}

// lastProduced is the newest accepted commit of a stage that makes one, and whether it was made on no checkout of ours: by
// a personal Agent, or by the supervisor of a pipeline that never had an Agent on a computer.
func lastProduced(p *assistantwire.RolePipeline) (head string, elsewhere bool) {
	makes := func(i int) bool {
		return i >= 0 && i < len(p.Stages) && p.Stages[i].Contract.Commit && !p.Stages[i].Contract.Verdict
	}
	for i := len(p.Attempts) - 1; i >= 0; i-- {
		if a := p.Attempts[i]; a.Accepted && a.Head != "" && makes(a.StageIndex) {
			_, seated := PriorStageSession(p)
			return a.Head, a.PersonalSession != "" || a.Supervisor != "" && !seated
		}
	}
	for i := len(p.StageHeads) - 1; i >= 0; i-- {
		if makes(i) && p.StageHeads[i] != "" {
			return p.StageHeads[i], p.Stages[i].PersonalAgent != nil
		}
	}
	return "", false
}

// judgesCheckout reports whether a pass of p's current stage vouches for a commit in a checkout of ours. A review of a
// report, of a commit named by nobody before it or of work made elsewhere has no such checkout.
func judgesCheckout(p *assistantwire.RolePipeline) bool {
	if p == nil || p.Current < 0 || p.Current >= len(p.Stages) || !p.Stages[p.Current].Contract.Verdict {
		return false
	}
	if head, elsewhere := lastProduced(p); head != "" {
		return !elsewhere
	}
	for _, earlier := range p.Stages[:p.Current] {
		if earlier.Contract.Commit && !earlier.Contract.Verdict {
			return true
		}
	}
	return false
}

// ReceiptOpen reports whether p can take a receipt at all; a late one is refused without a reading.
func ReceiptOpen(p *assistantwire.RolePipeline) bool {
	return p.Delivery == nil && (p.State == assistantwire.RolePipelineRunning || p.State == assistantwire.RolePipelineStateRework)
}

func isPass(in assistantwire.RolePipelineReceipt) bool {
	return in.Kind == assistantwire.RoleReceiptDone && strings.TrimSpace(in.Verdict) == assistantwire.RoleVerdictPass
}

// readCheckout asks the writer's computer what its checkout holds now. It never fails: what cannot be told is a fault. It
// only reads, and is slow: no lock and no transaction may be held.
func readCheckout(ctx context.Context, node checkoutReader, p *assistantwire.RolePipeline, now time.Time) *assistantwire.RolePipelineCheckout {
	seen := &assistantwire.RolePipelineCheckout{StageIndex: p.Current, Round: p.ReworkRounds + 1, Generation: p.Stages[p.Current].VerifyGeneration, At: now}
	writer, ok := latestWriter(p)
	if !ok { // the supervisor made the commit itself: the checkout its reviews run in has to hold it
		writer, ok = PriorStageSession(p)
	}
	switch {
	case LastProducedHead(p) == "":
		seen.Fault = "no commit is on record for the work under review"
		return seen
	case !ok || writer.MachineID == "" || writer.Cwd == "":
		seen.Fault = "the checkout the work was made in is not on record"
		return seen
	}
	var status struct {
		IsRepo bool   `json:"is_repo"`
		Root   string `json:"root"`
		Head   *struct {
			Hash string `json:"hash"`
		} `json:"head"`
		Files []struct {
			Path     string `json:"path"`
			Index    string `json:"index"`
			Worktree string `json:"worktree"`
		} `json:"files"`
	}
	ctx, cancel := context.WithTimeout(ctx, checkoutReadMost)
	defer cancel()
	if err := node.Call(ctx, string(writer.MachineID), "git.status", map[string]any{"cwd": writer.Cwd}, &status); err != nil {
		seen.Fault = "the checkout could not be read: " + textfmt.Clip(textfmt.OneLine(err.Error()), 200)
		return seen
	}
	if !status.IsRepo || status.Root == "" {
		seen.Fault = "its directory is no Git checkout any more"
		return seen
	}
	if status.Head == nil || !fullCommitID(strings.ToLower(status.Head.Hash)) {
		seen.Fault = "the commit its checkout is at could not be told"
		return seen
	}
	seen.Root, seen.Head = status.Root, strings.ToLower(status.Head.Hash)
	var all []string
	for _, f := range status.Files {
		change := f.Index + f.Worktree + " " + f.Path
		all = append(all, change)
		if f.Index != "?" {
			seen.Tracked = append(seen.Tracked, change)
		}
	}
	slices.Sort(seen.Tracked)
	if rest := len(seen.Tracked) - checkoutTrackedMost; rest > 0 {
		sum := sha256.Sum256([]byte(strings.Join(seen.Tracked[checkoutTrackedMost:], "\x00")))
		seen.Tracked = append(seen.Tracked[:checkoutTrackedMost:checkoutTrackedMost], fmt.Sprintf("and %d more, together %x", rest, sum[:8]))
	}
	seen.Files = nameChanges(all)
	return seen
}

func nameChanges(changes []string) string {
	names := make([]string, 0, checkoutNamesMost+1)
	for _, c := range changes[:min(len(changes), checkoutNamesMost)] {
		names = append(names, textfmt.Clip(textfmt.OneLine(c), 160))
	}
	if n := len(changes) - checkoutNamesMost; n > 0 {
		names = append(names, fmt.Sprintf("and %d more", n))
	}
	return strings.Join(names, ", ")
}

// trackedChanges names the tracked files whose state in one reading is not the one in the other.
func trackedChanges(before, now []string) string {
	var out []string
	for _, c := range now {
		if !slices.Contains(before, c) {
			out = append(out, c)
		}
	}
	for _, c := range before {
		if !slices.Contains(now, c) {
			out = append(out, "no longer "+c)
		}
	}
	return nameChanges(out)
}

// reviewStart is the reading the current review began with; nil when it is of another stage, round or set of seats, or
// was never taken (a review started before it was recorded).
func reviewStart(p *assistantwire.RolePipeline) *assistantwire.RolePipelineCheckout {
	s := p.ReviewStart
	if s == nil || s.StageIndex != p.Current || s.Round != p.ReworkRounds+1 || s.Generation != p.Stages[p.Current].VerifyGeneration {
		return nil
	}
	return s
}

// judgePass holds a pass of p's current stage against the checkout it vouches for. fault says why it does not count: the
// commit is not the one under review, tracked files changed while it was reviewed, or that cannot be told. note is what
// else there is to know, such as files that were left lying about, which take nothing from the pass.
//
// The supervisor answers for its own pass and always has a way on: only a checkout read to be at another commit stops it.
func judgePass(p *assistantwire.RolePipeline, in assistantwire.RolePipelineReceipt) (fault, note string) {
	if !isPass(in) || !judgesCheckout(p) {
		return "", ""
	}
	now, supervisor := in.Checkout, in.Supervisor != ""
	if now == nil {
		now = &assistantwire.RolePipelineCheckout{Fault: "the checkout was not read"}
	}
	switch want := LastProducedHead(p); {
	case now.Fault != "" && supervisor:
		return "", "not verified, " + now.Fault
	case now.Fault != "":
		return now.Fault, ""
	case now.Head != want:
		return fmt.Sprintf("its checkout is at %s, not at %s", now.Head, want), ""
	}
	var notes []string
	if start := reviewStart(p); supervisor {
		// Its own look has no beginning on record.
	} else if start == nil || start.Fault != "" {
		notes = append(notes, "it is not on record how it was when the review began, so only its commit was checked")
	} else {
		if start.Root != now.Root {
			return "its directory belongs to another checkout than when the review began", ""
		}
		if changed := trackedChanges(start.Tracked, now.Tracked); changed != "" {
			return "tracked files were changed during the review (" + changed + ")", ""
		}
		if start.Head != now.Head {
			notes = append(notes, "it was at "+start.Head+" when the review began")
		}
	}
	if now.Files != "" {
		notes = append(notes, "it holds uncommitted or untracked files ("+now.Files+")")
	}
	return "", strings.Join(notes, "; ")
}

const passWithheldPrefix = "the pass does not count: "

// passWithheld reports that p waits because a pass of its current stage did not count. Such an attempt is on record with
// its opinion; a refused receipt never is.
func passWithheld(p *assistantwire.RolePipeline) bool {
	return p != nil && p.State == assistantwire.RolePipelineNeedsUser && len(withheldPasses(p)) > 0
}

// withheldPasses are the passes of the current stage and round that did not count and were not followed by another try.
func withheldPasses(p *assistantwire.RolePipeline) []assistantwire.RolePipelineAttempt {
	if p.Current < 0 || p.Current >= len(p.Stages) {
		return nil
	}
	var out []assistantwire.RolePipelineAttempt
	for _, a := range p.Attempts {
		if a.StageIndex != p.Current || a.Round != p.ReworkRounds+1 || a.Accepted || a.Kind != assistantwire.RoleReceiptDone ||
			a.Verdict != assistantwire.RoleVerdictPass || !strings.HasPrefix(a.Reason, passWithheldPrefix) {
			continue
		}
		if parallelStageOf(p) {
			if seat := findSeat(p, p.Current, a.Role); seat == nil || seat.State != assistantwire.RolePipelineSeatStateFailed {
				continue
			}
		} else if start := reviewStart(p); start != nil && start.At.After(a.At) {
			continue // reviewed again since
		}
		out = append(out, a)
	}
	return out
}

// withheldWhy tells the supervisor which reviewer's pass did not count, why, and what the reviewer had found.
func withheldWhy(p *assistantwire.RolePipeline) string {
	var parts []string
	for _, a := range withheldPasses(p) {
		part := string(a.Role) + ": " + strings.TrimPrefix(a.Reason, passWithheldPrefix)
		if opinion := strings.TrimSpace(strings.Join(append([]string{a.Summary}, a.Findings...), "; ")); opinion != "" {
			part += ". Its opinion: " + textfmt.Clip(textfmt.OneLine(opinion), 600)
		}
		parts = append(parts, part)
	}
	return textfmt.Clip(strings.Join(parts, " | "), 3000)
}

// noteReviewStart reads the checkout as a claimed review begins and keeps the reading with it, for its pass to be held
// against. It stops nothing. The document returned carries the reading.
func noteReviewStart(ctx context.Context, h ManagerHost, todoID string, p *assistantwire.RolePipeline, now time.Time) *assistantwire.RolePipeline {
	if !judgesCheckout(p) || p.Delivery == nil {
		return p
	}
	return keepReviewStart(ctx, h.Delivery(todoID), h.Logf, p, p.Delivery.Key, now)
}

func keepReviewStart(ctx context.Context, h DeliveryHost, logf func(string, ...any), p *assistantwire.RolePipeline, key proto.StartIdempotencyKey, now time.Time) *assistantwire.RolePipeline {
	if start := reviewStart(p); start != nil && start.Key == key {
		return p // the same start, taken up again
	}
	seen := readCheckout(ctx, h, p, now)
	seen.Key = key
	saved, _, err := updateRound(ctx, h, now, func(cur *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if !sameStageRound(p, cur) || p.Stages[p.Current].VerifyGeneration != cur.Stages[cur.Current].VerifyGeneration ||
			p.Delivery != nil && !ownsDelivery(cur, p.Delivery) {
			return assistantwire.RolePipelineDecision{}, false, ErrConflict
		}
		cur.ReviewStart = seen
		return assistantwire.RolePipelineDecision{}, true, nil
	})
	if err != nil {
		logf("task %s: record the checkout its review begins with: %v", p.TodoID, err)
		return p
	}
	return saved
}
