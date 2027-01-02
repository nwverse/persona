package dr

import (
	"testing"

	"pgregory.net/rapid"
)

// TestDecideLiveManagerOwnershipRapid verifies the fail-closed manager ownership gate
// invariants across all combinations of CLI overrides, move markers, database existence,
// and manager_moved ('in'/'out') records (aligned with owndb.BuiltinDatabase).
func TestDecideLiveManagerOwnershipRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		in := liveManagerOwnershipInput{
			explicitHubURL:      rapid.Bool().Draw(rt, "explicitHubURL"),
			explicitManagerURL:  rapid.Bool().Draw(rt, "explicitManagerURL"),
			homeMovedMarker:     rapid.Bool().Draw(rt, "homeMovedMarker"),
			hubMovedOut:         rapid.Bool().Draw(rt, "hubMovedOut"),
			hubHasManagerTables: rapid.Bool().Draw(rt, "hubHasManagerTables"),
			inferredMgrExists:   rapid.Bool().Draw(rt, "inferredMgrExists"),
			inferredMgrMovedIn:  rapid.Bool().Draw(rt, "inferredMgrMovedIn"),
			hubDB:               "persona",
			inferredMgrDB:       "persona_manager",
		}
		// A non-existent database cannot contain a manager_moved='in' row.
		if !in.inferredMgrExists {
			in.inferredMgrMovedIn = false
		}

		useSeparateMgr, err := decideLiveManagerOwnership(in)

		// Invariant 1: Explicit --manager-database-url is always honored as an operator override.
		if in.explicitManagerURL {
			if err != nil || !useSeparateMgr {
				rt.Fatalf("explicit --manager-database-url must select separate without error; got separate=%t err=%v for %+v", useSeparateMgr, err, in)
			}
			return
		}

		movedSignal := in.homeMovedMarker || in.hubMovedOut || in.inferredMgrMovedIn

		// Invariant 2: Explicit --database-url without --manager-database-url must never
		// select a separate manager DB silently, and must fail closed whenever hub still has
		// shared manager tables while any move signal shows those tables are stale.
		if in.explicitHubURL {
			if in.hubHasManagerTables && movedSignal {
				if err == nil {
					rt.Fatalf("explicit --database-url must fail closed on stale shared tables when move signal present: %+v", in)
				}
				return
			}
			if err != nil || useSeparateMgr {
				rt.Fatalf("explicit --database-url without stale shared tables must return hub-only without error; got separate=%t err=%v for %+v", useSeparateMgr, err, in)
			}
			return
		}

		// Invariant 3 (--home discovery): Stale shared manager tables are NEVER selected as live
		// when any move signal exists (homeMovedMarker, hubMovedOut, or inferredMgrMovedIn).
		if movedSignal && err == nil && !useSeparateMgr {
			rt.Fatalf("selected stale shared hub tables despite move signal: %+v", in)
		}

		// Invariant 4 (--home discovery): Any explicit move marker (manager.json moved_to_own_database
		// or hub manager_moved='out') MUST require the inferred separate manager DB to both exist
		// and prove manager_moved='in' ownership; otherwise it must fail closed.
		if in.homeMovedMarker || in.hubMovedOut {
			if in.inferredMgrExists && in.inferredMgrMovedIn {
				if err != nil || !useSeparateMgr {
					rt.Fatalf("verified moved-in separate manager DB must be selected; got separate=%t err=%v for %+v", useSeparateMgr, err, in)
				}
			} else if err == nil {
				rt.Fatalf("unverified move marker target must fail closed; got separate=%t for %+v", useSeparateMgr, in)
			}
			return
		}

		// Invariant 5 (--home discovery, no move marker): When hub still has live shared manager
		// tables and an existing separate DB has NOT proven manager_moved='in' (pre-copy provisioned
		// empty DB), the live shared hub DB must be selected, never the empty separate DB.
		if in.hubHasManagerTables && !in.inferredMgrMovedIn {
			if err != nil || useSeparateMgr {
				rt.Fatalf("unmoved shared manager must select hub DB rather than unmoved separate DB; got separate=%t err=%v for %+v", useSeparateMgr, err, in)
			}
			return
		}

		// Otherwise (either hub has no manager tables, or separate DB already recorded manager_moved='in'),
		// the separate manager DB is authoritative.
		if err != nil || !useSeparateMgr {
			rt.Fatalf("expected separate manager DB selection; got separate=%t err=%v for %+v", useSeparateMgr, err, in)
		}
	})
}

// TestDecideLiveManagerOwnershipRegressions records minimized failing examples from earlier
// review rounds so each historical ownership defect stays permanently pinned.
func TestDecideLiveManagerOwnershipRegressions(t *testing.T) {
	cases := []struct {
		name         string
		in           liveManagerOwnershipInput
		wantSeparate bool
		wantErr      bool
	}{
		{
			// Recorded regression: manager.json recorded moved_to_own_database pointing to a
			// recreated empty/migrated DB lacking manager_moved='in' (owndb.go:79).
			name: "moved_to_own_database_without_moved_in_fails_closed",
			in: liveManagerOwnershipInput{
				homeMovedMarker:     true,
				hubHasManagerTables: true,
				inferredMgrExists:   true,
				inferredMgrMovedIn:  false,
				hubDB:               "persona",
				inferredMgrDB:       "persona_manager",
			},
			wantErr: true,
		},
		{
			// Recorded regression: CopyTables committed manager_moved='in' and manager.json
			// recorded moved_to_own_database, while MarkMovedOut failed (owndb.go:247), and
			// operator ran with explicit --database-url without --manager-database-url.
			name: "explicit_hub_url_partial_move_fails_closed",
			in: liveManagerOwnershipInput{
				explicitHubURL:      true,
				homeMovedMarker:     false,
				hubMovedOut:         false,
				hubHasManagerTables: true,
				inferredMgrExists:   true,
				inferredMgrMovedIn:  true,
				hubDB:               "persona",
				inferredMgrDB:       "persona_manager",
			},
			wantErr: true,
		},
		{
			// Recorded regression: pre-move provisioned empty separate DB (no moved marker,
			// no manager_moved='in') must not steal ownership from live shared hub tables.
			name: "pre_move_provisioned_empty_db_selects_shared_hub",
			in: liveManagerOwnershipInput{
				hubHasManagerTables: true,
				inferredMgrExists:   true,
				inferredMgrMovedIn:  false,
				hubDB:               "persona",
				inferredMgrDB:       "persona_manager",
			},
			wantSeparate: false,
		},
		{
			// Recorded regression: explicit --manager-database-url overrides inferred move state.
			name: "explicit_manager_url_overrides_inferred_state",
			in: liveManagerOwnershipInput{
				explicitManagerURL:  true,
				hubHasManagerTables: true,
				inferredMgrExists:   true,
				inferredMgrMovedIn:  false,
				hubDB:               "persona",
				inferredMgrDB:       "custom_mgr",
			},
			wantSeparate: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotSeparate, err := decideLiveManagerOwnership(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %+v, got separate=%t", tc.in, gotSeparate)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %+v: %v", tc.in, err)
			}
			if gotSeparate != tc.wantSeparate {
				t.Fatalf("got separate=%t want=%t for %+v", gotSeparate, tc.wantSeparate, tc.in)
			}
		})
	}
}
