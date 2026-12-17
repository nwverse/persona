package meetings

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/meetingwire"
)

// Regression tests for the auto-join rules from the first independent review of #34187: a rule's meeting is judged
// again on the calendar as it is right before and during its wait, a skipped match is told once and never rebuilt,
// editing the rules stops a wait no rule joins any more, and a rule's wait gives way to the owner's meeting before
// either starts. Fake clock only.

// TestARuleMeetingIsJudgedAgainRightBeforeItsHandover verifies that when a
// rule-booked meeting is modified right before handover (after the cached view
// is >2m old so confirm() calls Event(), but before the 15m calendar refresh),
// newly triggered exclusions or unmatched metadata MUST prevent joining.
func TestARuleMeetingIsJudgedAgainRightBeforeItsHandover(t *testing.T) {
	cases := []struct {
		name   string
		rules  meetingwire.MeetingRuleSet
		before func(start time.Time) meetingwire.Occurrence
		after  func(o meetingwire.Occurrence) (meetingwire.Occurrence, bool) // false = cancelled/deleted
	}{
		{
			name:  "becomes_private_before_handover",
			rules: rulesOn(nil, meetingwire.MeetingRuleKindOrganizer),
			before: func(start time.Time) meetingwire.Occurrence {
				return mine(occ("adv1_priv", "", "Weekly Sync", start, time.Hour, "111222333"))
			},
			after: func(o meetingwire.Occurrence) (meetingwire.Occurrence, bool) {
				o.Private = true
				return o, true
			},
		},
		{
			name: "renamed_to_excluded_keyword_before_handover",
			rules: func() meetingwire.MeetingRuleSet {
				s := rulesOn([]string{"sync"}, meetingwire.MeetingRuleKindTitle)
				s.ExcludeKeywords = []string{"confidential"}
				return s
			}(),
			before: func(start time.Time) meetingwire.Occurrence {
				return answered(occ("adv1_excl", "", "Weekly Sync", start, time.Hour, "111222334"), meetingwire.AnswerAccepted)
			},
			after: func(o meetingwire.Occurrence) (meetingwire.Occurrence, bool) {
				o.Title = "Weekly Sync - Confidential"
				return o, true
			},
		},
		{
			name:  "title_no_longer_matches_before_handover",
			rules: rulesOn([]string{"sync"}, meetingwire.MeetingRuleKindTitle),
			before: func(start time.Time) meetingwire.Occurrence {
				return answered(occ("adv1_nomatch", "", "Weekly Sync", start, time.Hour, "111222335"), meetingwire.AnswerAccepted)
			},
			after: func(o meetingwire.Occurrence) (meetingwire.Occurrence, bool) {
				o.Title = "HR Review"
				return o, true
			},
		},
		{
			name:  "rsvp_changed_from_accepted_to_tentative_before_handover",
			rules: rulesOn(nil, meetingwire.MeetingRuleKindAccepted),
			before: func(start time.Time) meetingwire.Occurrence {
				return answered(occ("adv1_ans", "", "Design Review", start, time.Hour, "111222336"), meetingwire.AnswerAccepted)
			},
			after: func(o meetingwire.Occurrence) (meetingwire.Occurrence, bool) {
				o.Answer = meetingwire.AnswerTentative
				return o, true
			},
		},
		{
			name:  "cancelled_before_handover",
			rules: rulesOn(nil, meetingwire.MeetingRuleKindOrganizer),
			before: func(start time.Time) meetingwire.Occurrence {
				return mine(occ("adv1_cancel", "", "Planning", start, time.Hour, "111222337"))
			},
			after: func(o meetingwire.Occurrence) (meetingwire.Occurrence, bool) {
				return o, false
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			start := base.Add(10 * time.Minute)
			initial := tc.before(start)
			r.setCalendar(initial)
			r.setRules(t, tc.rules)
			r.at(base.Add(time.Minute)) // reads calendar (Read = base+1m) and creates rule booking
			if got := r.ruleBookings(t); len(got) != 1 {
				t.Fatalf("expected 1 initial rule booking, got %v", eventsOf(got))
			}

			// Mutate the calendar event before handover; time is within refresh (15m)
			// so reads() does not re-fetch view, but > fresh (2m) so handOvers() calls confirm().
			if updated, keep := tc.after(initial); keep {
				r.setCalendar(updated)
			} else {
				r.setCalendar()
			}
			r.at(start.Add(-4 * time.Minute)) // base+6m: 5m after read (> fresh 2m, < refresh 15m)

			if joins := r.p.joined(); len(joins) != 0 {
				t.Fatalf("bot joined meeting that no longer matches or was cancelled: %+v", joins)
			}
			if got := r.ruleBookings(t); len(got) != 0 {
				t.Fatalf("stale rule booking remained after confirm: %v", eventsOf(got))
			}
		})
	}
}

// TestASkippedRuleMatchIsToldOnceAndNotRebooked simulates the real
// 1-minute sweep loop during [start-lead, start) when a rule booking overlaps an
// owner booking or an earlier rule booking.
func TestASkippedRuleMatchIsToldOnceAndNotRebooked(t *testing.T) {
	t.Run("rule_vs_owner_overlap_notice_sent_once", func(t *testing.T) {
		r := newRig(t)
		ruled := base.Add(2 * time.Hour)
		r.setCalendar(
			mine(occ("rule_0", "", "Planning", ruled, time.Hour, "111111111")),
			answered(occ("own_0", "", "Interview", ruled.Add(30*time.Minute), time.Hour, "222222222"), meetingwire.AnswerAccepted),
		)
		r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
		r.at(base.Add(time.Minute))
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "own_0"})

		// Real Service.Start() sweeps every maxLoopWait (1 minute).
		for m := 5; m >= 1; m-- {
			r.at(ruled.Add(-time.Duration(m) * time.Minute))
		}
		if joins := r.p.joined(); len(joins) != 0 {
			t.Fatalf("rule meeting joined despite overlapping owner booking: %+v", joins)
		}
		want := i18n.T(i18n.En, "hub-meetings.booking_skipped_rule", i18n.Args{"meeting": "“Planning”", "other": "“Interview”"})
		if notices := r.p.notices(); len(notices) != 1 || notices[0] != want {
			t.Fatalf("expected exactly 1 booking_skipped_rule notice, got %d: %q", len(notices), notices)
		}

		// Owner's booking still wins at its handover time.
		r.at(ruled.Add(26 * time.Minute))
		if joins := r.p.joined(); len(joins) != 1 || joins[0].Event != "own_0" {
			t.Fatalf("owner booking not joined: %+v", joins)
		}
	})

	t.Run("rule_vs_rule_overlap_notice_sent_once", func(t *testing.T) {
		r := newRig(t)
		firstStart := base.Add(2 * time.Hour)
		secondStart := firstStart.Add(2 * time.Minute)
		r.setCalendar(
			mine(occ("r1_0", "", "Standup", firstStart, time.Hour, "333333333")),
			mine(occ("r2_0", "", "Retro", secondStart, time.Hour, "444444444")),
		)
		r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
		r.at(base.Add(time.Minute))

		// Sweep every minute from firstStart-5m through secondStart-1m.
		for dt := -5; dt <= 1; dt++ {
			r.at(firstStart.Add(time.Duration(dt) * time.Minute))
		}
		if joins := r.p.joined(); len(joins) != 1 || joins[0].Event != "r1_0" {
			t.Fatalf("expected only r1_0 joined, got %+v", joins)
		}
		want := i18n.T(i18n.En, "hub-meetings.booking_skipped_overlap", i18n.Args{"meeting": "“Retro”", "other": "“Standup”"})
		if notices := r.p.notices(); len(notices) != 1 || notices[0] != want {
			t.Fatalf("expected exactly 1 booking_skipped_overlap notice, got %d: %q", len(notices), notices)
		}
	})
}

// TestEditingTheRulesStopsAWaitNoRuleJoinsAnyMore verifies that editing
// exclusions or title keywords in SetRules while a rule booking is still in
// holdWaiting (before the meeting starts) stops the wait immediately.
func TestEditingTheRulesStopsAWaitNoRuleJoinsAnyMore(t *testing.T) {
	cases := []struct {
		name    string
		initial meetingwire.MeetingRuleSet
		event   func(start time.Time) meetingwire.Occurrence
		updated meetingwire.MeetingRuleSet
	}{
		{
			name:    "add_exclude_keyword_while_waiting",
			initial: rulesOn([]string{"sync"}, meetingwire.MeetingRuleKindTitle),
			event: func(start time.Time) meetingwire.Occurrence {
				return answered(occ("w_excl", "", "Weekly Sync", start, time.Hour, "111111111"), meetingwire.AnswerAccepted)
			},
			updated: func() meetingwire.MeetingRuleSet {
				s := rulesOn([]string{"sync"}, meetingwire.MeetingRuleKindTitle)
				s.ExcludeKeywords = []string{"weekly"}
				return s
			}(),
		},
		{
			name:    "remove_matching_keyword_while_title_rule_stays_on",
			initial: rulesOn([]string{"sync", "design"}, meetingwire.MeetingRuleKindTitle),
			event: func(start time.Time) meetingwire.Occurrence {
				return answered(occ("w_kw", "", "Weekly Sync", start, time.Hour, "222222222"), meetingwire.AnswerAccepted)
			},
			updated: rulesOn([]string{"design"}, meetingwire.MeetingRuleKindTitle),
		},
		{
			name: "reenable_skip_private_while_waiting",
			initial: func() meetingwire.MeetingRuleSet {
				s := rulesOn(nil, meetingwire.MeetingRuleKindOrganizer)
				s.IncludePrivate = true
				return s
			}(),
			event: func(start time.Time) meetingwire.Occurrence {
				o := mine(occ("w_priv", "", "Private 1:1", start, time.Hour, "333333333"))
				o.Private = true
				return o
			},
			updated: rulesOn(nil, meetingwire.MeetingRuleKindOrganizer), // IncludePrivate=false
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			soon := base.Add(time.Hour)
			r.setCalendar(tc.event(soon))
			r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
			r.setRules(t, tc.initial)
			r.at(soon.Add(-4 * time.Minute))

			joins := r.p.joined()
			if len(joins) != 1 {
				t.Fatalf("expected 1 waiting join, got %+v", joins)
			}

			// Owner updates rules 3 minutes BEFORE meeting starts while bot is still waiting.
			r.clock.set(soon.Add(-3 * time.Minute))
			r.setRules(t, tc.updated)
			r.at(soon.Add(-2 * time.Minute))

			if !slices.Contains(r.p.stops(), joins[0].JoinID) {
				t.Fatalf("active wait %s was NOT stopped after SetRules excluded the meeting (stops=%v)", joins[0].JoinID, r.p.stops())
			}
		})
	}
}

// TestARuleWaitGivesWayToALaterOwnerMeetingBeforeItStarts verifies
// that when a rule booking is in holdWaiting (meeting not started yet) and the
// owner books a later overlapping meeting before the rule's meeting starts, the
// rule's wait gives way BEFORE the rule meeting begins so the owner's booking is
// not lost.
func TestARuleWaitGivesWayToALaterOwnerMeetingBeforeItStarts(t *testing.T) {
	r := newRig(t)
	ruled := base.Add(2 * time.Hour)
	r.setCalendar(
		mine(occ("rule_0", "", "Planning", ruled, time.Hour, "111111111")),
		answered(occ("own_0", "", "Interview", ruled.Add(10*time.Minute), time.Hour, "222222222"), meetingwire.AnswerAccepted),
	)
	r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
	r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))

	// At ruled-4m, rule_0 enters HoldWaiting.
	r.at(ruled.Add(-4 * time.Minute))
	joins := r.p.joined()
	if len(joins) != 1 || joins[0].Event != "rule_0" {
		t.Fatalf("expected rule_0 waiting, got %+v", joins)
	}
	ruleJoinID := joins[0].JoinID

	// At ruled-3m (BEFORE rule_0 starts!), owner books own_0 (10:10-11:10), overlapping rule_0 (10:00-11:00).
	r.clock.set(ruled.Add(-3 * time.Minute))
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "own_0"})
	r.at(ruled.Add(-3 * time.Minute))
	r.at(ruled.Add(-2 * time.Minute))
	r.at(ruled.Add(-1 * time.Minute))

	// At ruled (10:00), the real meeting starts: any still-waiting join enters HoldInMeeting.
	r.p.set(func(p *fakeProvider) {
		if p.holds[ruleJoinID] == meetingwire.HoldWaiting {
			p.holds[ruleJoinID] = meetingwire.HoldInMeeting
		}
	})
	r.at(ruled.Add(time.Minute))
	r.at(ruled.Add(6 * time.Minute)) // own_0 handover time (10:06, 4m before 10:10)

	if !slices.Contains(r.p.stops(), ruleJoinID) {
		t.Fatalf("rule_0 wait %s was never stopped before start; owner's booking lost (joins=%+v, notices=%q)",
			ruleJoinID, r.p.joined(), r.p.notices())
	}
	allJoins := r.p.joined()
	if len(allJoins) != 2 || allJoins[1].Event != "own_0" {
		t.Fatalf("expected own_0 to be joined, got joins=%+v, notices=%q", allJoins, r.p.notices())
	}
}
