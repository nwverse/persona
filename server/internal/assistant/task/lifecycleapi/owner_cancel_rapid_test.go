package lifecycleapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

func refOwnPersonFullDevice(hdr http.Header) bool {
	roles := 0
	roleFull := false
	persons := 0
	for k, vals := range hdr {
		switch {
		case strings.EqualFold(k, assistantwire.RoleHeader):
			for _, v := range vals {
				roles++
				if strings.TrimSpace(v) == "full" {
					roleFull = true
				}
			}
		case strings.EqualFold(k, assistantwire.PersonHeader):
			for _, v := range vals {
				if strings.TrimSpace(v) != "1" {
					return false
				}
				persons++
			}
		case strings.EqualFold(k, assistantwire.ExtensionHeader):
			for _, v := range vals {
				if strings.TrimSpace(v) != "" {
					return false
				}
			}
		}
	}
	return roles == 1 && roleFull && persons == 1
}

func TestOwnPersonFullDeviceAndDecisionCreateModelRapid(t *testing.T) {
	// Unconditional fixed scenario table always executes regardless of rapid.checks or -short.
	for _, tc := range []struct {
		name string
		hdr  http.Header
		want bool
	}{
		{
			name: "valid_owner_full_device",
			hdr:  http.Header{assistantwire.RoleHeader: {"full"}, assistantwire.PersonHeader: {"1"}},
			want: true,
		},
		{
			name: "duplicate_person_header",
			hdr:  http.Header{assistantwire.RoleHeader: {"full"}, assistantwire.PersonHeader: {"1", "1"}},
			want: false,
		},
		{
			name: "smuggled_extension_header",
			hdr:  http.Header{assistantwire.RoleHeader: {"full"}, assistantwire.PersonHeader: {"1"}, "x-persona-extension": {"ext-1"}},
			want: false,
		},
		{
			name: "missing_person_header",
			hdr:  http.Header{assistantwire.RoleHeader: {"full"}},
			want: false,
		},
		{
			name: "answer_only_role",
			hdr:  http.Header{assistantwire.RoleHeader: {"answer"}, assistantwire.PersonHeader: {"1"}},
			want: false,
		},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/decisions", nil)
		req.Header = tc.hdr
		if got := lifecycleapi.OwnPersonFullDevice(req); got != tc.want {
			t.Fatalf("%s: OwnPersonFullDevice=%v want %v", tc.name, got, tc.want)
		}
	}

	base := time.Date(2026, 12, 28, 5, 0, 0, 0, time.UTC)
	invRaw, _ := json.Marshal(map[string]any{
		"version": 1, "confirmed": 1,
		"items": []map[string]any{{
			"id":          "f1",
			"summary":     "Finding 1",
			"next":        "Action 1",
			"source":      "audit#1",
			"reported_at": base.Add(time.Second),
			"disposition": map[string]any{"id": "f1", "follow_up_todo_id": "t1"},
		}},
	})

	rapid.Check(t, func(rt *rapid.T) {
		initRev := rapid.Int64Range(0, 5).Draw(rt, "init_rev")
		st := &memIntentStore{
			cur:     db.TodoRow{ID: "t1", StateRevision: initRev, CreatedAt: base, UpdatedAt: base.Add(2 * time.Second)},
			sources: []db.TodoSupervisionRow{{TodoID: "p1", InvestigationFindings: invRaw}},
		}
		var seq atomic.Int64
		clock := base.Add(10 * time.Second)
		h := lifecycleapi.ServeTodoDecisionCreate(
			func(r *http.Request) bool {
				role, present, valid := assistantwire.SingleRoleHeader(r)
				return valid && (!present || role == "" || role == "full" || role == "extension")
			},
			func(context.Context, http.ResponseWriter) (any, bool) { return st, true },
			func(id string) bool { return id == "t1" },
			func(w http.ResponseWriter, _ *http.Request, _, _ string) { w.WriteHeader(http.StatusOK) },
			func() string { return fmt.Sprintf("dec_%d", seq.Add(1)) },
			func() time.Time {
				clock = clock.Add(time.Second)
				return clock
			},
			func(s string) string { return strings.TrimSpace(s) },
			func(_ context.Context, _ any, row db.TodoDecisionRow) (db.TodoDecisionRow, bool, error) {
				return row, true, nil
			},
			nil,
			func(w http.ResponseWriter, err error) { http.Error(w, err.Error(), http.StatusInternalServerError) },
		)

		roleKeys := []string{assistantwire.RoleHeader, "x-persona-role", "X-PERSONA-ROLE"}
		personKeys := []string{assistantwire.PersonHeader, "x-persona-person", "X-PERSONA-PERSON"}
		extKeys := []string{assistantwire.ExtensionHeader, "x-persona-extension", "X-PERSONA-EXTENSION"}

		steps := rapid.IntRange(5, 16).Draw(rt, "steps")
		for step := range steps {
			hdr := make(http.Header)
			for range rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("role_n_%d", step)) {
				k := rapid.SampledFrom(roleKeys).Draw(rt, fmt.Sprintf("rk_%d", step))
				v := rapid.SampledFrom([]string{"full", "readonly", "answer", "extension", "", " full "}).Draw(rt, fmt.Sprintf("rv_%d", step))
				hdr[k] = append(hdr[k], v)
			}
			for range rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("person_n_%d", step)) {
				k := rapid.SampledFrom(personKeys).Draw(rt, fmt.Sprintf("pk_%d", step))
				v := rapid.SampledFrom([]string{"1", "0", "", " 1 ", "true"}).Draw(rt, fmt.Sprintf("pv_%d", step))
				hdr[k] = append(hdr[k], v)
			}
			for range rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("ext_n_%d", step)) {
				k := rapid.SampledFrom(extKeys).Draw(rt, fmt.Sprintf("ek_%d", step))
				v := rapid.SampledFrom([]string{"", " ", "ext-1"}).Draw(rt, fmt.Sprintf("ev_%d", step))
				hdr[k] = append(hdr[k], v)
			}

			reqProbe := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/decisions", nil)
			reqProbe.Header = hdr
			wantOwn := refOwnPersonFullDevice(hdr)
			if gotOwn := lifecycleapi.OwnPersonFullDevice(reqProbe); gotOwn != wantOwn {
				rt.Fatalf("step %d: OwnPersonFullDevice(%v)=%v want %v", step, hdr, gotOwn, wantOwn)
			}

			// Exercise ServeTodoDecisionCreate with generated identity, version, reason, key, and supersedes_id.
			payload := map[string]any{"owner_cancel_intent": true}
			verMode := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("ver_mode_%d", step))
			var sentVer *int64
			switch verMode {
			case 1:
				v := st.cur.StateRevision
				sentVer = &v
				payload["expected_version"] = v
			case 2:
				v := st.cur.StateRevision + 1
				sentVer = &v
				payload["expected_version"] = v
			case 3:
				v := int64(-1)
				sentVer = &v
				payload["expected_version"] = v
			}
			if reason := rapid.SampledFrom([]string{"", "Reason A", "Reason B"}).Draw(rt, fmt.Sprintf("reason_%d", step)); reason != "" {
				payload["reason"] = reason
			}
			if key := rapid.SampledFrom([]string{"", "key-1", "key-2"}).Draw(rt, fmt.Sprintf("key_%d", step)); key != "" {
				payload["idempotency_key"] = key
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("sup_%d", step)) && len(st.decisions) > 0 {
				payload["supersedes_id"] = st.decisions[len(st.decisions)-1].ID
			}

			raw, _ := json.Marshal(payload)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/decisions", strings.NewReader(string(raw)))
			req.Header = hdr.Clone()
			req.SetPathValue("id", "t1")
			rec := httptest.NewRecorder()
			beforeCount := len(st.decisions)
			beforeRev := st.cur.StateRevision
			h(rec, req)

			// Auth invariant: non-own full devices NEVER succeed or mutate state.
			if !wantOwn {
				if rec.Code != http.StatusForbidden {
					rt.Fatalf("step %d: non-owner %v got status %d (%s), want 403", step, hdr, rec.Code, rec.Body.String())
				}
				if len(st.decisions) != beforeCount || st.cur.StateRevision != beforeRev {
					rt.Fatalf("step %d: rejected caller mutated state", step)
				}
				continue
			}

			// Version invariants for authorized full device.
			if sentVer != nil && *sentVer < 0 {
				if rec.Code != http.StatusBadRequest || len(st.decisions) != beforeCount {
					rt.Fatalf("step %d: negative expected_version got %d, want 400", step, rec.Code)
				}
				continue
			}
			if sentVer != nil && *sentVer != beforeRev {
				if rec.Code != http.StatusConflict || len(st.decisions) != beforeCount {
					rt.Fatalf("step %d: stale expected_version got %d, want 409", step, rec.Code)
				}
				continue
			}

			// StateRevision never advances on owner_cancel_intent issuance.
			if st.cur.StateRevision != beforeRev {
				rt.Fatalf("step %d: issuance changed state_revision from %d to %d", step, beforeRev, st.cur.StateRevision)
			}
			if rec.Code != http.StatusOK && rec.Code != http.StatusConflict {
				rt.Fatalf("step %d: unexpected status %d body=%s", step, rec.Code, rec.Body.String())
			}
		}
	})
}

// Two clients, other devices' decisions and the supervisor's notes interleave on one follow-up. Whatever the order, an
// intent is issued only to a caller that read the owner's latest decision, and an answer to anyone else changes nothing.
func TestExpectedOwnerDecisionFenceModelRapid(t *testing.T) {
	base := time.Date(2026, 12, 28, 5, 0, 0, 0, time.UTC)
	invRaw, _ := json.Marshal(map[string]any{
		"version": 1, "confirmed": 1,
		"items": []map[string]any{{
			"id": "f1", "reported_at": base.Add(time.Second),
			"disposition": map[string]any{"id": "f1", "follow_up_todo_id": "t1"},
		}},
	})
	// intent is what the model remembers of an issued one: its key and whether it still stands.
	type intent struct{ key string }
	rapid.Check(t, func(rt *rapid.T) {
		st := &memIntentStore{
			cur:     db.TodoRow{ID: "t1", StateRevision: 1, CreatedAt: base, UpdatedAt: base.Add(time.Second)},
			sources: []db.TodoSupervisionRow{{TodoID: "p1", InvestigationFindings: invRaw}},
		}
		// The model: the ids of the owner's decisions in force, in commit order, and the intents among all ever issued.
		var active []string
		issued := map[string]intent{}
		latest := func() string {
			if len(active) == 0 {
				return ""
			}
			return active[len(active)-1]
		}
		seq, clock := 0, base.Add(time.Minute)
		newID := func() string { seq++; return fmt.Sprintf("dec_%d", seq) }
		now := func() time.Time { clock = clock.Add(time.Second); return clock }
		write := func(source, supersedes string) {
			r := db.TodoDecisionRow{ID: newID(), TodoID: "t1", Question: "Q", Choice: "C", Source: source, SupersedesID: supersedes, CreatedAt: now()}
			for i := range st.decisions {
				if supersedes != "" && st.decisions[i].ID == supersedes {
					st.decisions[i].SupersededBy = r.ID
				}
			}
			st.decisions = append(st.decisions, r)
			active = slices.DeleteFunc(active, func(id string) bool { return id == supersedes })
			if source != db.DecisionAgent && source != db.DecisionOutcome {
				active = append(active, r.ID)
			}
		}
		h := lifecycleapi.ServeTodoDecisionCreate(
			func(*http.Request) bool { return true },
			func(context.Context, http.ResponseWriter) (any, bool) { return st, true },
			func(string) bool { return true },
			func(http.ResponseWriter, *http.Request, string, string) {},
			newID, now, strings.TrimSpace,
			func(_ context.Context, _ any, row db.TodoDecisionRow) (db.TodoDecisionRow, bool, error) {
				return row, true, nil
			},
			nil,
			func(w http.ResponseWriter, err error) { http.Error(w, err.Error(), http.StatusInternalServerError) },
		)
		ownerSource := rapid.SampledFrom([]string{db.DecisionManual, db.DecisionCard, db.DecisionThread})
		read := [2]string{} // what each client read last
		for range rapid.IntRange(1, 24).Draw(rt, "steps") {
			client := rapid.IntRange(0, 1).Draw(rt, "client")
			switch rapid.SampledFrom([]string{"read", "owner", "supersede", "agent", "issue", "issue", "issue"}).Draw(rt, "op") {
			case "read":
				read[client] = latest()
			case "owner":
				write(ownerSource.Draw(rt, "source"), "")
			case "supersede":
				if len(active) > 0 {
					// An outcome can replace the owner's latest decision, which puts an earlier one back in front.
					source := rapid.SampledFrom([]string{db.DecisionManual, db.DecisionCard, db.DecisionOutcome}).Draw(rt, "superseding source")
					write(source, rapid.SampledFrom(active).Draw(rt, "superseded"))
				}
			case "agent":
				write(db.DecisionAgent, "")
			case "issue":
				expected, key := read[client], rapid.SampledFrom([]string{"", "", "key-a", "key-b"}).Draw(rt, "key")
				payload := map[string]any{"owner_cancel_intent": true, "expected_version": 1, "expected_owner_decision_id": expected}
				if key != "" {
					payload["idempotency_key"] = key
				}
				supersedes := ""
				if rapid.Bool().Draw(rt, "replace") {
					supersedes = expected
					payload["supersedes_id"] = supersedes
				}
				// The racing write commits between the client's read and the lock.
				if rapid.IntRange(0, 3).Draw(rt, "race") == 0 {
					st.onLockBefore = func() { write(ownerSource.Draw(rt, "racing source"), "") }
				}
				raw, _ := json.Marshal(payload)
				req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/decisions", strings.NewReader(string(raw)))
				setOwnerDeviceHeaders(req)
				req.SetPathValue("id", "t1")
				rec := httptest.NewRecorder()
				h(rec, req)
				raced := st.onLockBefore != nil
				st.onLockBefore = nil

				was, standing := latest(), issued[latest()]
				_, latestIsIntent := issued[was]
				ownRetry := latestIsIntent && key != "" && standing.key == key
				keyUsed := false
				for _, in := range issued {
					keyUsed = keyUsed || key != "" && in.key == key
				}
				var out struct {
					Decision db.TodoDecisionRow `json:"decision"`
					Inserted bool               `json:"inserted"`
					Expected *string            `json:"expected_owner_decision_id"`
				}
				switch rec.Code {
				case http.StatusOK:
					if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
						rt.Fatal(err)
					}
					if expected != was && !ownRetry {
						rt.Fatalf("issued to a caller that read %q while the latest decision is %q (raced=%v)", expected, was, raced)
					}
					if out.Expected == nil || *out.Expected != expected {
						rt.Fatalf("the answer does not confirm the check: %s", rec.Body.String())
					}
					if !out.Inserted {
						if out.Decision.ID != was || !latestIsIntent {
							rt.Fatalf("replay answered %q, latest is %q", out.Decision.ID, was)
						}
						continue
					}
					if ownRetry {
						rt.Fatalf("an exact retry issued a second intent %q", out.Decision.ID)
					}
					active = append(slices.DeleteFunc(active, func(id string) bool { return id == out.Decision.SupersedesID }), out.Decision.ID)
					issued[out.Decision.ID] = intent{key: key}
				case http.StatusConflict:
					if ownRetry && supersedes == "" {
						rt.Fatalf("refused an exact retry of the intent in force: %s", rec.Body.String())
					}
					// A caller that read the latest decision is refused only over an intent in force or a used key.
					if expected == was && !latestIsIntent && !keyUsed && supersedes == "" {
						rt.Fatalf("refused a current caller: %s", rec.Body.String())
					}
				default:
					rt.Fatalf("status %d: %s", rec.Code, rec.Body.String())
				}
			}
			// The store holds what the model does: a refusal wrote nothing and every write is in place.
			var stored []string
			for _, d := range st.decisions {
				if d.Source != db.DecisionAgent && d.Source != db.DecisionOutcome && d.SupersededBy == "" {
					stored = append(stored, d.ID)
				}
			}
			if !slices.Equal(stored, active) {
				rt.Fatalf("stored %v, model %v", stored, active)
			}
		}
	})
}
