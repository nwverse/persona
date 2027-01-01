package idle

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	agentarchive "github.com/nwverse/persona/server/internal/assistant/agent/archive"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type recordingIdleAuditStore struct {
	*platformtest.MemStore
	failAuditWrite bool
	onSetting      func(string)
	writes         int
}

func (s *recordingIdleAuditStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if s.onSetting != nil {
		s.onSetting(key)
	}
	return s.MemStore.Setting(ctx, key, out)
}
func (s *recordingIdleAuditStore) PutSetting(ctx context.Context, key string, value any) error {
	if s.failAuditWrite && key == idleArchiveAuditKey {
		return errors.New("audit store write failed")
	}
	return s.MemStore.PutSetting(ctx, key, value)
}
func (s *recordingIdleAuditStore) AddExtensionAudit(context.Context, string, string, string, json.RawMessage) error {
	s.writes++
	return nil
}
func (s *recordingIdleAuditStore) count() int { return s.writes }

func idleArchiveTestSetup(t *testing.T, now time.Time, edit func(*proto.Session)) (*fixture, *recordingIdleAuditStore, proto.Session) {
	f, row := closeIdleFixture(t, func(s *proto.Session) {
		s.UpdatedAt = now.Add(-45 * time.Minute)
		s.Rev = 1024
		if edit != nil {
			edit(s)
		}
	})
	rec := &recordingIdleAuditStore{MemStore: f.st}
	f.host.SetStore(rec)
	connected := now.Add(-2 * time.Hour)
	f.host.connection = onlineMachine{connected}
	f.nowFunc = func() time.Time { return now }
	obsAt := now
	if !row.UpdatedAt.IsZero() && row.UpdatedAt.Before(now) {
		obsAt = row.UpdatedAt
	}
	f.idle.audit.obs.Observe("mac", []proto.Session{row}, connected, obsAt)
	t.Cleanup(f.idle.StopRetry)
	return f, rec, row
}

func postIdleArchive(s *Owner, mid, sid, role, ext, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+mid+"/"+sid+"/archive-idle", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if role != "" {
		r.Header.Set(assistantwire.RoleHeader, role)
	}
	if ext != "" {
		r.Header.Set(assistantwire.ExtensionHeader, ext)
	}
	r.SetPathValue("mid", mid)
	r.SetPathValue("sid", sid)
	s.IdleHTTP(w, r)
	return w
}

func TestIdleArchiveEnforcesStrictIdleDurationBoundary(t *testing.T) {
	now := time.Date(2026, 11, 26, 0, 30, 0, 0, time.UTC)
	cases := []struct {
		name      string
		updatedAt time.Time
		wantCode  string
	}{
		{"exact N minutes rejected", now.Add(-30 * time.Minute), idleArchiveCodeNotIdleLongEnough},
		{"less than N minutes rejected", now.Add(-29*time.Minute - 59*time.Second), idleArchiveCodeNotIdleLongEnough},
		{"future timestamp rejected", now.Add(time.Minute), idleArchiveCodeNotIdleLongEnough},
		{"zero timestamp rejected", time.Time{}, idleArchiveCodeIdleUnverified},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ft, rec, row := idleArchiveTestSetup(t, now, func(s *proto.Session) {
				s.UpdatedAt = tc.updatedAt
			})
			w := postIdleArchive(ft.idle, "mac", row.SessionID, "extension", "guardrail-ext", `{"idle_minutes":30}`)
			if w.Code != http.StatusConflict {
				t.Fatalf("expected 409, got %d: %s", w.Code, w.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body["code"] != tc.wantCode || body["audit_id"] == "" {
				t.Fatalf("got body %+v, want code %s with audit_id", body, tc.wantCode)
			}
			if len(ft.retired) != 0 || archivedIDs(t, ft.archives)[row.SessionID] {
				t.Fatal("refused session must not be archived or retired")
			}
			if rec.count() != 1 {
				t.Fatalf("refusal must write plugin_audit row, got %d", rec.count())
			}
		})
	}
}

func TestIdleArchiveMixedVersionOldNodeRefusesUnguardedDowngrade(t *testing.T) {
	now := time.Date(2026, 11, 26, 0, 30, 0, 0, time.UTC)
	assertCloseRefused := func(t *testing.T, ft *fixture, rec *recordingIdleAuditStore, sid, body string) {
		t.Helper()
		w := postIdleArchive(ft.idle, "mac", sid, "extension", "guardrail-ext", body)
		if w.Code != http.StatusConflict {
			t.Fatalf("got %d (%s), want 409", w.Code, w.Body.String())
		}
		var refusal assistantwire.IdleArchiveRefusalResponse
		if err := json.Unmarshal(w.Body.Bytes(), &refusal); err != nil {
			t.Fatal(err)
		}
		if refusal.Code != idleArchiveCodeCloseRefused || refusal.CloseOutcome != agentarchive.CloseRefused || !refusal.AuditPersisted || refusal.AuditID == "" {
			t.Fatalf("unexpected refusal: %+v", refusal)
		}
		if archivedIDs(t, ft.archives)[sid] || rec.count() != 1 {
			t.Fatalf("rollback/audit mismatch: archived=%v auditCount=%d", archivedIDs(t, ft.archives)[sid], rec.count())
		}
	}

	t.Run("old node without session.retire_guarded fails closed without calling session.retire", func(t *testing.T) {
		ft, rec, row := idleArchiveTestSetup(t, now, nil)
		unguardedCalled := false
		ft.answerNode("session.retire", func(_ string, _ json.RawMessage) (any, error) {
			unguardedCalled = true
			return map[string]any{"closed": true}, nil
		})
		ft.answerNode("session.retire_guarded", func(_ string, _ json.RawMessage) (any, error) {
			return nil, &rpc.Error{Message: "unknown method " + "session.retire_guarded"}
		})
		assertCloseRefused(t, ft, rec, row.SessionID, `{"idle_minutes":10,"reason":"mixed-version"}`)
		if unguardedCalled || len(ft.retired) != 0 {
			t.Fatalf("old node silently degraded to unguarded close: unguardedCalled=%v retired=%v", unguardedCalled, ft.retired)
		}
	})

	t.Run("node omitting guard_verified confirmation fails closed", func(t *testing.T) {
		ft, rec, row := idleArchiveTestSetup(t, now, nil)
		ft.answerNode("session.retire_guarded", func(_ string, _ json.RawMessage) (any, error) {
			return map[string]any{"closed": true}, nil
		})
		assertCloseRefused(t, ft, rec, row.SessionID, `{"idle_minutes":10}`)
	})

	t.Run("guarded close never degrades to unguarded session.close for capabilities.close", func(t *testing.T) {
		closeAllowed := true
		ft, rec, row := idleArchiveTestSetup(t, now, func(s *proto.Session) {
			s.Capabilities = &proto.SessionCapabilities{Close: &closeAllowed}
		})
		sessionCloseCalled := false
		ft.answerNode("session.close", func(_ string, _ json.RawMessage) (any, error) {
			sessionCloseCalled = true
			return map[string]any{"ok": true}, nil
		})
		assertCloseRefused(t, ft, rec, row.SessionID, `{"idle_minutes":10}`)
		if sessionCloseCalled {
			t.Fatal("guarded idle archive degraded to unguarded session.close")
		}
	})
}

func TestIdleArchiveReleasesCloseFenceWhenSessionGoesOfflineDuringReverify(t *testing.T) {
	now := time.Date(2026, 11, 26, 1, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name           string
		failAuditWrite bool
		wantStatus     int
	}{
		{"offline commit", false, http.StatusOK},
		{"offline audit failure", true, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft, rec, row := idleArchiveTestSetup(t, now, func(s *proto.Session) {
				s.Status, s.State, s.PaneID = proto.StatusIdle, proto.StateIdle, "w1:p1"
			})
			offlineRow := row
			offlineRow.Status, offlineRow.State, offlineRow.PaneID = proto.StatusOffline, proto.StateOffline, ""
			// Reload agentarchive.SettingKey right before acquireIdleCloseFenceLocked + ev2, flipping the session offline.
			var nowCalls int
			var flipped bool
			ft.nowFunc = func() time.Time {
				nowCalls++
				if nowCalls == 2 {
					_ = ft.archives.InvalidateLoadedForTest(context.Background())
				}
				return now
			}

			rec.failAuditWrite = tc.failAuditWrite
			rec.onSetting = func(key string) {
				if !flipped && nowCalls == 2 && key == agentarchive.SettingKey {
					flipped = true
					ft.list([]proto.Session{offlineRow})
				}
			}

			if w := postIdleArchive(ft.idle, "mac", row.SessionID, "extension", "guardrail-ext", `{"idle_minutes":10,"close_terminal":true}`); w.Code != tc.wantStatus {
				t.Fatalf("status = %d (%s), want %d", w.Code, w.Body.String(), tc.wantStatus)
			}
			if !flipped {
				t.Fatal("expected session to flip offline while idle close fence was active")
			}
			if ft.fences.Active("mac", row.SessionID) {
				t.Fatal("idle close fence leaked after session transitioned offline during reverify")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			if err := ft.fences.Wait(ctx, "mac", row.SessionID); err != nil {
				t.Fatalf("waitIdleCloseFence blocked on leaked fence: %v", err)
			}
		})
	}
}

type onlineMachine struct{ at time.Time }

func (m onlineMachine) ConnectedAt(string) time.Time { return m.at }
func (onlineMachine) Summary(string) (devices.Summary, bool) {
	return devices.Summary{Reachable: true}, true
}
func (onlineMachine) Shown(string) (devices.Shown, bool) { return devices.Shown{Listed: true}, true }

// Each mutation happens after the final task check and fence installation.
// None may reach the node. A competing archive must survive the old rollback.
func TestIdleArchiveRechecksAfterReservation(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"connection", "session_unverified"},
		{"activity", "session_busy"},
		{"question", "unresolved_interaction"},
		{"generation", "session_unverified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft, _, row := idleArchiveTestSetup(t, time.Now().UTC(), nil)
			o := ft.idle
			archives := ft.archives
			reserve := ft.host.reserve
			releases := 0
			var newer time.Time
			ft.host.reserve = func(mid string, ids []string) (func(), string, bool) {
				release, msg, ok := reserve(mid, ids)
				if !ok || ft.fences.For(mid, row.SessionID) == nil {
					t.Fatalf("missing reservation: %s", msg)
				}
				staged, archived := archives.Published().ArchivedAt(mid, row.SessionID)
				if !archived {
					t.Fatal("not staged before reservation")
				}
				switch tc.name {
				case "connection":
					ft.host.connection = nil
				case "activity":
					row.Status, row.State = proto.StatusWorking, proto.StateWorking
					ft.list([]proto.Session{row})
				case "question":
					ft.host.pending = []proto.Interaction{{MachineID: mid, SessionID: row.SessionID}}
				case "generation":
					var err error
					newer, err = archives.RecordAt(t.Context(), row, true)
					if err != nil || !newer.After(staged) {
						t.Fatalf("competing write at %v after %v: %v", newer, staged, err)
					}
				}
				return func() { releases++; release() }, "", true
			}
			w := postIdleArchive(o, "mac", row.SessionID, "extension", "guardrail-ext", `{"idle_minutes":10,"close_terminal":true}`)
			var refusal assistantwire.IdleArchiveRefusalResponse
			if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &refusal) != nil || refusal.Code != tc.code || !refusal.AuditPersisted {
				t.Fatalf("refusal: %d %s", w.Code, w.Body)
			}
			if len(ft.retired) != 0 || releases != 1 || ft.fences.For("mac", row.SessionID) != nil {
				t.Fatalf("retired=%v releases=%d", ft.retired, releases)
			}
			got, archived := archives.Published().ArchivedAt("mac", row.SessionID)
			if archived != !newer.IsZero() || !got.Equal(newer) {
				t.Fatalf("rollback left archive=%v at %v, want %v", archived, got, newer)
			}
		})
	}
}
