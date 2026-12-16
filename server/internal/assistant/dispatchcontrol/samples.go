package dispatchcontrol

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	r "github.com/nwverse/persona/server/internal/assistant/reworkescalation"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

const samplePrefix = "assistant.dispatch_sample.v1/"

type sample = assistantwire.DispatchSample

type sampleStore interface {
	WaitDB
	SettingStore
	ReadTodoRun(context.Context, string) (db.TodoRun, error)
}

// A single CAS owns publication, even when two supervisor passes race.
// No report body, conclusion hash, model input, or raw identity is retained.
func publish(ctx context.Context, store any, id, project string, row sample) (bool, error) {
	st, ok := store.(sampleStore)
	if !ok || id == "" {
		return false, ErrRejected
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	raw, err := ReadMode(ctx, st)
	if err != nil {
		return false, err
	}
	cfg, err := Parse([]byte(raw))
	if err != nil || cfg.Mode != "shadow" || len(cfg.Projects) > 0 && !slices.Contains(cfg.Projects, project) {
		return false, err
	}
	run, err := st.ReadTodoRun(ctx, id)
	if err != nil {
		return false, err
	}
	row.Task = Digest("task", id)
	row.Attempt = Digest(row.Task, fmt.Sprint(run.ReopenEpoch), fmt.Sprint(run.RunEpoch))
	row.Version = 1
	row.Action = "keep"
	row.Observed = time.Now().UTC().Format(time.RFC3339Nano)
	latest, err := ReadMode(ctx, st)
	if err != nil || latest != raw {
		return false, ErrRejected
	}
	_, won, err := st.CompareSettingRevision(ctx, samplePrefix+row.Failure, 0, row)
	return won, err
}

// A repeated dashboard reading alone is not a conclusion. Do not feed
// isolated counters to the semantic classifier, even as free-form reports.
var counters = regexp.MustCompile(`(?i)(?:duration|elapsed|time|wall|spent|tokens?|calls?|tools?|changed|changes?|diff|lines?|files?|added|removed|edits?|total|input|output|count|size|seconds?|minutes?|hours?|ms|sec|min|[hms]|耗时|用时|时长|秒|分钟|小时|调用|工具|次数|改动|量|行|文件|个|次|消耗|输入|输出|总计|累计|[[:punct:][:space:]0-9，。：、％]+)`)

func counterOnly(line string) bool {
	return strings.TrimSpace(counters.ReplaceAllString(line, "")) == ""
}

// Compare distinct reports from the same active worker. A change in evidence,
// a new step or a wait breaks the pair before it reaches the semantic marker.
func ReportPair(ctx context.Context, store any, id, project, machine, session string, round, step int, prior, current string, a, b time.Time) (bool, error) {
	if machine == "" || session == "" || a.IsZero() || !b.After(a) || prior == "" || current == "" || len(prior) > 8192 || len(current) > 8192 || counterOnly(prior) || counterOnly(current) {
		return false, nil
	}
	ref := func(t time.Time) string { return Digest(id, machine, session, t.UTC().Format(time.RFC3339Nano)) }
	marks := r.MarkStalls([]r.StallEvent{r.NewStallEvent(r.EventConclusion, prior, "", "", false, ref(a)), r.NewStallEvent(r.EventConclusion, current, "", "", false, ref(b))})
	if len(marks) != 1 || len(marks[0].EventIDs()) != 2 {
		return false, nil
	}
	m := marks[0]
	failure := Digest(id, machine, session, strconv.Itoa(round), strconv.Itoa(step), m.Type(), m.Key())
	ev := r.EvaluateSignal(r.NewSignalInput().WithTodo(id).WithKind("stalled").WithStretchKey(ref(b)).WithFailure(failure).WithEvidence(m.EventIDs()...))
	if ev.Action() != r.ActionKeep || ev.Escalate() {
		return false, ErrRejected
	}
	return publish(ctx, store, id, project, sample{Trigger: ev.TriggerID(), Failure: ev.FailureID(), Signal: ev.Signal(), Pattern: m.Type(), Evidence: m.EventIDs(), Proposal: ev.Action()})
}

// Quality is reconstructed from committed review rounds. A delivery retry
// reuses the same round, independent of callback time and session changes.
func Quality(ctx context.Context, store any, id, project string, n int, read func(int) (string, string, int, time.Time, []assistantwire.ReviewCheck)) (bool, error) {
	if n < 1 {
		return false, nil
	}
	verdict, kind, round, stamp, _ := read(n - 1)
	if verdict != "rework" || kind != "quality_defect" || round <= 0 || stamp.IsZero() {
		return false, nil
	}
	var reviews []r.QualityReview
	cycle := "initial"
	for i := n - 1; i >= 0; i-- {
		v, k, num, at, checks := read(i)
		if v == "accepted" {
			if at.IsZero() {
				return false, ErrRejected
			}
			cycle = at.UTC().Format(time.RFC3339Nano)
			break
		}
		if v == "rework" && k == "quality_defect" {
			if num <= 0 || num > round {
				return false, ErrRejected
			}
			var refs []string
			for _, check := range checks {
				if !check.Met && (strings.TrimSpace(check.Criterion) != "" || strings.TrimSpace(check.Evidence) != "") {
					refs = append(refs, Digest(strings.TrimSpace(check.Criterion), strings.TrimSpace(check.Evidence)))
				}
			}
			slices.Sort(refs)
			fingerprint := ""
			if len(refs) > 0 {
				fingerprint = Digest(slices.Compact(refs)...)
			}
			reviews = append(reviews, r.NewQualityReview(v, "substantive_new", true, "", "", fingerprint, num))
		}
	}
	// The current review is first. No round-only identity may justify promotion.
	total, ids, complete := r.CountQualityFailures(reviews)
	if !complete || total == 0 || len(ids) == 0 {
		return false, ErrRejected
	}
	failure := Digest(id, cycle, "quality", ids[0])
	trigger := Digest(failure, stamp.UTC().Format(time.RFC3339Nano))
	ev := r.Evaluate(ctx, r.NewObservation().WithTodo(id).WithTrigger(trigger).WithFailure(failure).WithSignal(r.SignalQuality).WithQualityFailures(total))
	count, ok := ev.QualityFailures()
	if !ok {
		return false, ErrRejected
	}
	return publish(ctx, store, id, project, sample{Trigger: trigger, Failure: failure, Signal: ev.Signal(), Pattern: kind, Count: &count, Evidence: []string{trigger}, Proposal: ev.Action()})
}

// Samples is an owner-only manager read. Only validated rows from this
// producer qualify, and the first stall is independent of the display limit.
func Samples(ctx context.Context, store any) (string, error) {
	st, ok := store.(WaitDB)
	if !ok {
		return "", ErrRejected
	}
	raw, err := st.SettingsPrefix(ctx, samplePrefix)
	if err != nil {
		return "", err
	}
	rows := []sample{}
	var first *time.Time
	stalls := 0
	for key, b := range raw {
		var v sample
		if json.Unmarshal(b, &v) != nil || v.Version != 1 || v.Action != "keep" || key != samplePrefix+v.Failure {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, v.Observed)
		if err != nil || at.IsZero() {
			continue
		}
		refs := append([]string{v.Task, v.Attempt, v.Trigger, v.Failure}, v.Evidence...)
		if slices.ContainsFunc(refs, func(s string) bool { return len(s) != 64 || strings.Trim(s, "abcdef0123456789") != "" }) {
			continue
		}
		switch v.Signal {
		case r.SignalStalled:
			if v.Proposal != "keep" || v.Pattern != r.MarkRepeatedConclusion || len(v.Evidence) != 2 || v.Evidence[0] == v.Evidence[1] || v.Trigger != v.Evidence[1] || v.Count != nil {
				continue
			}
			stalls++
			if first == nil || at.Before(*first) {
				first = &at
			}
		case r.SignalQuality:
			if v.Pattern != "quality_defect" || v.Count == nil || *v.Count < 1 || len(v.Evidence) != 1 || !slices.Contains([]string{"retry", "handoff", "keep"}, v.Proposal) {
				continue
			}
		default:
			continue
		}
		rows = append(rows, v)
	}
	slices.SortFunc(rows, func(a, b sample) int {
		x, _ := time.Parse(time.RFC3339Nano, a.Observed)
		y, _ := time.Parse(time.RFC3339Nano, b.Observed)
		if x.Equal(y) {
			return strings.Compare(a.Trigger, b.Trigger)
		}
		return x.Compare(y)
	})
	out, err := json.Marshal(map[string]any{"first_stall_at": first, "stall_samples": stalls, "total": len(rows), "latest": rows[max(0, len(rows)-12):]})
	return string(out), err
}
