package agy

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"pgregory.net/rapid"
)

type noopGrantSweep struct{}

func (noopGrantSweep) Bind(string, string, string, bool, time.Duration) bool { return false }
func (noopGrantSweep) RebindPane(string, string, string)                     {}
func (noopGrantSweep) RevokePane(string)                                     {}
func (noopGrantSweep) Save()                                                 {}
func (noopGrantSweep) Sweep(panes.View)                                      {}

// TestRapidPaneConversationContestedAllowListFSM exercises the agy pane-binding state machine
// (PaneConversation + LookAgyResolvable/SettleAgyAllowed + CompanionAttributedPanes) across
// randomized multi-pane raw-report topologies, direct-foreground lock ownership assignments, and
// mid-flight third-pane contention arrivals (#53515, REVIEW.md "New-FSM anti-rot").
func TestRapidPaneConversationContestedAllowListFSM(t *testing.T) {
	const (
		parentID = "11111111-2222-4333-8444-555555555561"
		otherID  = "22222222-2222-4333-8444-555555555562"
		subID    = "aaaaaaaa-2222-4333-8444-555555555563"
	)
	root := t.TempDir()
	write := func(id, content string) {
		p := filepath.Join(root, "brain", id, filepath.FromSlash(panebind.TranscriptPath))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(parentID, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"parent"}`+"\n")
	write(otherID, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"other"}`+"\n")
	write(subID, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", parentID))

	openBrain := func(dir, id string) (*os.Root, error) {
		r, err := os.OpenRoot(dir)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return r.OpenRoot(filepath.Join("brain", id))
	}
	baseEnv := panebind.NewEnv(
		func(string) string { return root },
		func(_, parent string) (bool, map[string]bool) {
			if parent == parentID {
				return true, map[string]bool{subID: true}
			}
			return false, nil
		},
		openBrain,
	)

	allPanes := []string{"w1:p1", "w1:p2", "w1:p3"}
	convChoices := []string{"", parentID, otherID, subID}

	rapid.Check(t, func(t *rapid.T) {
		paneCount := rapid.IntRange(2, 3).Draw(t, "paneCount")
		active := allPanes[:paneCount]

		herdrOf := make(map[string]string, paneCount)
		hookOf := make(map[string]string, paneCount)
		directSubOf := make(map[string]bool, paneCount)
		for _, p := range active {
			herdrOf[p] = rapid.SampledFrom(convChoices).Draw(t, "herdr_"+p)
			hookOf[p] = rapid.SampledFrom(convChoices).Draw(t, "hook_"+p)
			directSubOf[p] = rapid.Bool().Draw(t, "directSub_"+p)
		}

		// Build a fresh PaneBook snapshot for this state.
		agents := make(map[string]host.Agent, paneCount)
		listed := make([]host.Agent, 0, paneCount)
		agyRows := make([]panes.AgyRow, 0, paneCount)
		for _, p := range active {
			rowID := "agy-" + p
			a := host.Agent{Agent: paneAgent, PaneID: p}
			agents[rowID] = a
			listed = append(listed, a)
			agyRows = append(agyRows, panes.NewAgyRow(p, herdrOf[p]))
		}
		book := panes.SeededForTest(nil, agents, nil)
		_, _, _ = book.AcceptAnswers(book.View().Epoch(), []panes.HostAnswer{
			panes.NewHostAnswer(host.Herdr, 1, listed, agyRows, nil),
		}, false)
		liveMap := make(map[string]panes.AgyRow, paneCount)
		ownMap := make(map[string]bool, paneCount)
		for _, p := range active {
			liveMap["agy-"+p] = panes.NewAgyRow(p, herdrOf[p])
			ownMap[p] = true
		}
		book.CommitScan(noopGrantSweep{}, panes.NewScanPlan(book.View(), 0, 0, agents, nil,
			panes.NewAgyScan(liveMap, ownMap, nil, nil, time.Now())))
		for _, p := range active {
			if h := hookOf[p]; h != "" {
				book.NoteAgyReport(p, panes.NewAgyJudged("", nil), panes.NewAgyReport(h, "", "PreInvocation", time.Now()))
			}
		}

		bindEnv := func(pane string) panebind.Env {
			if pane == "" {
				return baseEnv
			}
			return baseEnv.WithDirectForeground(func(dir, conv string) bool {
				return dir == root && conv == subID && directSubOf[pane]
			})
		}

		// Optionally inject a brand-new contesting pane into the PaneBook between Look and
		// SettleAllowed on the first attempt, verifying SettleAgyAllowed returns AgyStale rather
		// than settling against an unverified claimant.
		injectMidFlight := rapid.Bool().Draw(t, "injectMidFlight")
		injected := false
		deps := PaneFSMDeps{
			Look:   book.LookAgyResolvable,
			Settle: book.SettleAgy,
			SettleAllowed: func(id, pane string, look panes.AgyLook, next panes.AgyBinding, allowed map[string]bool) panes.AgySettled {
				if injectMidFlight && !injected && next.Conversation() != "" && len(look.Contested()) > 0 {
					injected = true
					var targetConv string
					for c := range look.Contested() {
						targetConv = c
						break
					}
					latePane := "orca:late:0"
					_, _, _ = book.AcceptAnswers(book.View().Epoch(), []panes.HostAnswer{
						panes.NewHostAnswer(host.Orca, 1,
							[]host.Agent{{Agent: paneAgent, PaneID: latePane}},
							[]panes.AgyRow{panes.NewAgyRow(latePane, targetConv)}, nil),
					}, false)
					got := book.SettleAgyAllowed(id, pane, look, next, allowed)
					if got != panes.AgyStale {
						t.Fatalf("SettleAgyAllowed accepted stale look after late pane %s claimed %s: got %v, want AgyStale",
							latePane, targetConv, got)
					}
					return got
				}
				return book.SettleAgyAllowed(id, pane, look, next, allowed)
			},
			RootFor: func(string) string { return root },
			BindEnv: bindEnv,
		}

		resolved := make(map[string]string, paneCount)
		for _, p := range active {
			resolved[p] = PaneConversation(deps, "agy-"+p, p)
		}

		// Count raw reporters per conversation across active panes (plus any injected pane).
		rawClaimants := func(conv string) []string {
			var out []string
			for _, p := range active {
				if herdrOf[p] == conv || hookOf[p] == conv {
					out = append(out, p)
				}
			}
			return out
		}

		// Invariant 1 (disjoint resolved ownership): two distinct panes never resolve to the same conversation.
		seenConv := map[string]string{}
		for _, p := range active {
			c := resolved[p]
			if c == "" {
				continue
			}
			if prev, dup := seenConv[c]; dup {
				t.Fatalf("two panes %s and %s resolved to same conversation %s (herdr=%v hook=%v direct=%v)",
					prev, p, c, herdrOf, hookOf, directSubOf)
			}
			seenConv[c] = p
		}

		// Invariant 2 (direct-foreground soundness for subID):
		// A pane resolves to subID only if it directly owns subID's foreground lock AND no other
		// pane reporting subID also claims direct ownership of subID.
		subClaimants := rawClaimants(subID)
		directSubClaimants := 0
		for _, p := range subClaimants {
			if directSubOf[p] {
				directSubClaimants++
			}
		}
		for _, p := range active {
			if resolved[p] == subID {
				if !directSubOf[p] {
					t.Fatalf("pane %s resolved to subID without owning direct foreground lock (herdr=%v hook=%v)",
						p, herdrOf, hookOf)
				}
				if directSubClaimants > 1 {
					t.Fatalf("pane %s resolved to subID despite %d direct-owner claimants (direct=%v)",
						p, directSubClaimants, directSubOf)
				}
			}
		}

		// Invariant 3 (fail-closed on shared normal conversation or unowned shared subagent):
		for _, normal := range []string{parentID, otherID} {
			if claimants := rawClaimants(normal); len(claimants) > 1 {
				for _, p := range active {
					if resolved[p] == normal {
						t.Fatalf("pane %s resolved to contested normal conversation %s with claimants %v", p, normal, claimants)
					}
				}
			}
		}
		if len(subClaimants) > 1 && directSubClaimants == 0 {
			for _, p := range subClaimants {
				if resolved[p] != "" {
					t.Fatalf("unowned shared subagent pane %s resolved to %q instead of failing closed (herdr=%v hook=%v)",
						p, resolved[p], herdrOf, hookOf)
				}
			}
		}

		// Invariant 4 (liveness for clean two-pane isolation without mid-flight injection):
		// When pane B is the sole direct owner of subID (reporting only subID), pane A reports
		// subID (or subID+parentID) without owning subID, and no other pane names parentID or subID,
		// pane B must bind to subID and pane A must bind to parentID.
		if !injected && paneCount == 2 {
			pA, pB := active[0], active[1]
			onlyReports := func(p string, allowed ...string) bool {
				ok := func(v string) bool {
					if v == "" {
						return true
					}
					for _, a := range allowed {
						if v == a {
							return true
						}
					}
					return false
				}
				return (herdrOf[p] != "" || hookOf[p] != "") && ok(herdrOf[p]) && ok(hookOf[p])
			}
			if !directSubOf[pA] && directSubOf[pB] &&
				onlyReports(pA, subID, parentID) && (herdrOf[pA] == subID || hookOf[pA] == subID) &&
				onlyReports(pB, subID) {
				if resolved[pA] != parentID || resolved[pB] != subID {
					t.Fatalf("two-pane isolation failed: resolved[%s]=%q (want %q), resolved[%s]=%q (want %q) [herdr=%v hook=%v]",
						pA, resolved[pA], parentID, pB, resolved[pB], subID, herdrOf, hookOf)
				}
			}
		}

		// Invariant 5 (CompanionAttributedPanes consistency with per-pane direct-foreground ownership):
		stopRows := make([]CompanionAgentRow, 0, paneCount)
		for _, p := range active {
			b := book.View().AgyBound(p)
			stopRows = append(stopRows, CompanionAgentRow{
				RowID:         "agy-" + p,
				PaneID:        p,
				Herdr:         herdrOf[p],
				Hook:          hookOf[p],
				Bound:         b.Conversation(),
				BoundVerified: b.Verified(),
			})
		}
		stopDeps := CompanionStopDeps{
			Now:            time.Now,
			ReportGrace:    15 * time.Second,
			Look:           func(string) ([]CompanionAgentRow, []CompanionHookReport) { return stopRows, nil },
			RootFor:        func(string) string { return root },
			BindEnv:        bindEnv,
			ConversationID: func(id string) (string, bool) { return panebind.ConversationID(id, paneAgent) },
			PresenceProbe:  func(string) panebind.LockState { return panebind.LockFree },
		}
		attrSub, _ := CompanionAttributedPanes(stopDeps, subID)
		attrParent, _ := CompanionAttributedPanes(stopDeps, parentID)
		for _, p := range active {
			if _, ok := attrSub[p]; ok && !directSubOf[p] {
				t.Fatalf("CompanionAttributedPanes(subID) attributed non-owner pane %s (herdr=%v hook=%v bound=%q)",
					p, herdrOf[p], hookOf[p], book.View().AgyBound(p).Conversation())
			}
			if _, ok := attrParent[p]; ok && directSubOf[p] && herdrOf[p] != parentID && hookOf[p] != parentID && book.View().AgyBound(p).Conversation() != parentID {
				t.Fatalf("CompanionAttributedPanes(parentID) attributed direct-subID owner pane %s (herdr=%v hook=%v)",
					p, herdrOf[p], hookOf[p])
			}
		}
	})
}
