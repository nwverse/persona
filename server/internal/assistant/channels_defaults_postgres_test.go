//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
)

// The barriers delay only calls to/from the real repository. Neither writes nor revision checks are mocked.
type defaultsGate struct {
	*repositorystore.Store
	beforeSet, afterSet, beforeRename func()
	loseReply                         bool
	loseRead                          atomic.Int64 // one reconciliation read, for this committed sequence only
}

func (g *defaultsGate) ChannelAdmission(ctx context.Context, seq int64) (db.ChannelAdmission, error) {
	if g.loseRead.CompareAndSwap(seq, 0) {
		return db.ChannelAdmission{}, io.ErrUnexpectedEOF
	}
	return g.Store.ChannelAdmission(ctx, seq)
}

func (g *defaultsGate) UpdateChannelAdmission(ctx context.Context, r db.ChannelAdmission, values map[string]any, expected map[string]int64) (bool, error) {
	if r.State != assistantwire.ChannelDelivered {
		return g.Store.UpdateChannelAdmission(ctx, r, values, expected)
	}
	if g.beforeSet != nil {
		g.beforeSet()
	}
	saved, err := g.Store.UpdateChannelAdmission(ctx, r, values, expected)
	if saved && err == nil && g.afterSet != nil {
		g.afterSet()
		if g.loseReply {
			return false, io.ErrUnexpectedEOF
		}
	}
	return saved, err
}

func (g *defaultsGate) CompareSettingsWithPendingAdmissions(ctx context.Context, expected map[string]int64, values map[string]any, edit func([]byte, []byte) ([]byte, []byte, error)) (map[string]int64, bool, error) {
	if g.beforeRename != nil {
		g.beforeRename()
	}
	return g.Store.CompareSettingsWithPendingAdmissions(ctx, expected, values, edit)
}

func defaultsBarrier(t *testing.T) (stop, wait, release func()) {
	t.Helper()
	at, goOn := make(chan struct{}), make(chan struct{})
	release = sync.OnceFunc(func() { close(goOn) })
	t.Cleanup(release)
	return sync.OnceFunc(func() { close(at); <-goOn }), func() { t.Helper(); waitChannelTestSignal(t, at) }, release
}

// One SQL statement on an independent connection observes a single committed snapshot of all five rows.
type defaultRows struct {
	profile, book, receipt, prefsRevision, stateRevision             int64
	profileJSON, bookJSON, prefsJSON, stateJSON, payload, checkpoint string
	state                                                            assistantwire.ChannelAdmissionState
	topic                                                            channelTopicID
}

func observedDefaults(t *testing.T, c *pgx.Conn, seq int64) (r defaultRows) {
	t.Helper()
	err := c.QueryRow(t.Context(), `SELECT p.revision,p.value::text,b.revision,b.value::text,a.revision,a.state,a.topic_id,
		COALESCE(convert_from(a.payload,'UTF8'),''),COALESCE(convert_from(a.checkpoint,'UTF8'),''),c.revision,c.value::text,s.revision,s.value::text
		FROM plugin_channel_admissions a, settings p, settings b, settings c, settings s
		WHERE a.seq=$1 AND p.key=$2 AND b.key=$3 AND c.key=$4 AND s.key=$5`, seq, settings.ProfileKey, convtags.BookKey, channelsKey, channelsStateKey).
		Scan(&r.profile, &r.profileJSON, &r.book, &r.bookJSON, &r.receipt, &r.state, &r.topic, &r.payload, &r.checkpoint, &r.prefsRevision, &r.prefsJSON, &r.stateRevision, &r.stateJSON)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// An admission reserves a topic ID before dispatch. The canonical binding and the legacy
// projection must agree about the conversation, not just the existence of that reservation.
func (r defaultRows) checkThread(t *testing.T, key, machine, session string) {
	t.Helper()
	var prefs map[string]*channelPrefs
	if err := json.Unmarshal([]byte(r.prefsJSON), &prefs); err != nil {
		t.Fatal(err)
	}
	p := prefs["examplechat"]
	if p == nil || p.ThreadTopics == nil || r.topic == "" || p.ThreadTopics.Aliases[key] != r.topic {
		t.Fatalf("thread %q does not resolve to the receipt's reserved topic %q", key, r.topic)
	}
	topic, ok := p.ThreadTopics.Entities[r.topic]
	if !ok || string(topic.Binding.MachineID) != machine || string(topic.Binding.SessionID) != session {
		t.Errorf("thread %q canonical binding = %+v (entity present: %t), want %q/%q", key, topic.Binding, ok, machine, session)
	}
	legacy := p.Threads[key]
	if session == "" && legacy != nil || session != "" && (legacy == nil || string(legacy.MachineID) != machine || string(legacy.SessionID) != session) {
		t.Errorf("thread %q legacy binding = %+v, want %q/%q", key, legacy, machine, session)
	}
}

func (r defaultRows) channelState(t *testing.T) (state channelsState) {
	t.Helper()
	if err := json.Unmarshal([]byte(r.stateJSON), &state); err != nil {
		t.Fatal(err)
	}
	return state
}

func (r defaultRows) check(t *testing.T, group string, assigned bool) {
	t.Helper()
	var p Settings
	var b convtags.Records
	state := r.channelState(t)
	for _, part := range []struct {
		raw string
		dst any
	}{{r.profileJSON, &p}, {r.bookJSON, &b}} {
		if err := json.Unmarshal([]byte(part.raw), part.dst); err != nil {
			t.Fatal(err)
		}
	}
	if len(p.ConversationGroups) != 2 || p.ConversationGroups[0].Tag != group || p.ConversationGroups[1].Tag != "other" || !slices.Equal(p.ConversationTagFilters, []string{group}) || p.Main != "m1" {
		t.Fatalf("wrong durable group/filter/main: %v %v %s", p.ConversationGroups, p.ConversationTagFilters, p.Main)
	}
	if b["prior"] == nil || !slices.Equal(b["prior"].Tags, []string{"untouched", group}) {
		t.Fatal("preexisting member was lost or not renamed")
	}
	if !assigned {
		r.checkThread(t, "topic", "", "")
		if b["s1"] != nil || r.state != assistantwire.ChannelAccepted || r.payload == "" || r.checkpoint == "" || len(state.Runs) != 0 {
			t.Fatal("accepted receipt has a partial assignment")
		}
		return
	}
	if b["s1"] == nil || b["s1"].MachineID != "server" || !slices.Equal(b["s1"].Tags, []string{group, "ordinary"}) {
		t.Fatalf("wrong durable new member: %+v", b["s1"])
	}
	r.checkThread(t, "topic", "server", "s1")
	if r.state != assistantwire.ChannelDelivered || r.payload != "" || r.checkpoint != "" || len(state.Runs) != 1 || state.Runs[0].SessionID != "s1" {
		t.Fatal("delivered receipt, cleared payload, channel run and thread binding did not commit together")
	}
}

// Exercise the manager's registered route on a loopback socket, including its wire answer on a lost CAS or failed save.
func postDefaultRename(t *testing.T, srv *httptest.Server, body []byte, status int, code string) error {
	t.Helper()
	const path = "/api/v1/assistant/conversation-groups/rename"
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(assistantwire.RoleHeader, roleFull)
	req.Header.Set(assistantwire.ManagerHeader, assistantwire.AssistantID)
	res, err := srv.Client().Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var answer struct {
		assistantwire.ConversationGroupAnswer
		Code string `json:"code"`
	}
	if err := json.NewDecoder(res.Body).Decode(&answer); err != nil {
		return fmt.Errorf("POST %s: HTTP %d: %w", path, res.StatusCode, err)
	}
	t.Logf("POST %s: HTTP %d ok=%t changed=%t code=%q", path, res.StatusCode, answer.OK, answer.Changed, answer.Code)
	changed := status == http.StatusOK
	if res.StatusCode != status || answer.Code != code || answer.OK != changed || answer.Changed != changed {
		return fmt.Errorf("rename returned HTTP %d %+v, want HTTP %d changed=%t code=%q", res.StatusCode, answer, status, changed, code)
	}
	return nil
}

func defaultsPostgres(t *testing.T) (*defaultsGate, *db.DB, *pgx.Conn) {
	t.Helper()
	dsn := newMigratedDatabase(t, db.ManagerSet)
	c, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	worker := &defaultsGate{Store: repositorystore.New(openChannelDB(t, dsn))}
	if err := worker.PutSetting(t.Context(), convtags.BookKey, map[string]any{"prior": map[string]any{"machine_id": "server", "tags": []string{"untouched", "old"}}}); err != nil {
		t.Fatal(err)
	}
	return worker, openChannelDB(t, dsn), c
}

func TestChannelDefaultsPostgresRename(t *testing.T) {
	for _, order := range []string{"rename-first", "settle-first", "rollback", "lost-commit-reply"} {
		t.Run(order, func(t *testing.T) {
			worker, otherDB, c := defaultsPostgres(t)
			writer := &defaultsGate{Store: repositorystore.New(otherDB)}
			s, _, node := admissionChannelService(t, true, worker)
			other, _, _ := admissionChannelService(t, true, writer)
			groups := []assistantwire.ConversationGroup{{Tag: "old", Color: "blue"}, {Tag: "other", Color: "green"}}
			setSettings(t, s, func(p *Settings) {
				p.ConversationGroups = slices.Clone(groups)
				p.ConversationTagFilters = []string{"old"}
			})
			a, err := s.admitChannelMessage(t.Context(), "examplechat", channel.Message{ID: "group-default", Thread: "topic", Text: "open a new conversation", DefaultTags: []string{"old", "ordinary", "other"}}, "")
			if err != nil || a == nil {
				t.Fatalf("admit: %v", err)
			}
			d := &channelDelivery{store: a.store, sequence: a.seq, key: a.reservation.key}
			settle := func() error { return s.deliverChannelAdmission(t.Context(), d) }
			srv := httptest.NewServer(other)
			t.Cleanup(srv.Close)
			body, err := json.Marshal(assistantwire.ConversationGroupRename{From: "old", To: "new", ExpectedConversationGroups: groups})
			if err != nil {
				t.Fatal(err)
			}
			rename := func() error { return postDefaultRename(t, srv, body, http.StatusOK, "") }
			snapshot := func() defaultRows { return observedDefaults(t, c, a.seq) }
			start := func(fn func() error) <-chan error {
				done := make(chan error, 1)
				go func() { done <- fn() }()
				return done
			}
			join := func(done <-chan error) error {
				t.Helper()
				select {
				case err := <-done:
					return err
				case <-time.After(12 * time.Second):
					t.Fatal("transaction did not finish")
				}
				return nil
			}
			stop, wait, release := defaultsBarrier(t)
			releaseNode := sync.OnceFunc(func() { close(node.release) })
			t.Cleanup(releaseNode)
			var before defaultRows
			switch order {
			case "rename-first", "rollback":
				worker.beforeSet = stop
				releaseNode()
				done := start(settle)
				wait()
				before = snapshot()
				before.check(t, "old", false)
				if s.prefs.change.TryLock() {
					s.prefs.change.Unlock()
					t.Fatal("default writer reached the receipt before taking the profile lock")
				}
				if order == "rollback" {
					// NOT VALID leaves existing tags readable but rejects either transaction's book write.
					if _, err := c.Exec(t.Context(), `ALTER TABLE settings ADD CONSTRAINT hold_membership CHECK (key <> 'assistant.conversation_tags') NOT VALID`); err != nil {
						t.Fatal(err)
					}
					if err := postDefaultRename(t, srv, body, http.StatusInternalServerError, "internal"); err != nil {
						t.Fatal(err)
					}
					if snapshot() != before {
						t.Fatal("failed rename changed a durable row")
					}
					release()
					var retry channelDeliveryRetry
					var constraint *pgconn.PgError
					if err := join(done); !errors.As(err, &retry) || !errors.As(retry.error, &constraint) || constraint.Code != "23514" || constraint.ConstraintName != "hold_membership" {
						t.Fatalf("expected the settlement's tag write to fail its check constraint, got %v", err)
					}
					if snapshot() != before {
						t.Fatal("failed settlement changed a durable row")
					}
					if _, err := c.Exec(t.Context(), `ALTER TABLE settings DROP CONSTRAINT hold_membership`); err != nil {
						t.Fatal(err)
					}
				}
				if err := rename(); err != nil {
					t.Fatal(err)
				}
				mid := snapshot()
				mid.check(t, "new", false)
				var oldCP, newCP channelDeliveryCheckpoint
				var p channelAdmissionPayload
				if json.Unmarshal([]byte(before.checkpoint), &oldCP) != nil || json.Unmarshal([]byte(mid.checkpoint), &newCP) != nil || json.Unmarshal([]byte(mid.payload), &p) != nil || oldCP.Turn == nil || newCP.Turn == nil || oldCP.Turn.Start == nil || newCP.Turn.Start == nil {
					t.Fatal("missing or unreadable first-turn checkpoint")
				}
				if !slices.Equal(p.Message.DefaultTags, []string{"new", "ordinary", "other"}) || !slices.Equal(newCP.Turn.Start.DefaultTags, p.Message.DefaultTags) || oldCP.Turn.Start.ID != newCP.Turn.Start.ID || oldCP.Turn.Start.ID == "" || mid.receipt != before.receipt+1 || mid.book != before.book+1 || mid.profile != before.profile+1 {
					t.Fatal("rename did not fence both old-format inputs and preserve execution identity")
				}
				if order == "rename-first" {
					release()
					if err := join(done); !errors.Is(err, errChannelAdmissionChanged) {
						t.Fatalf("stale receipt accepted: %v", err)
					}
					if snapshot() != mid {
						t.Fatal("stale delivery partially committed")
					}
				}
				if err := settle(); err != nil {
					t.Fatal(err)
				}
			case "settle-first":
				writer.beforeRename = stop
				delivery := start(settle)
				waitChannelTestSignal(t, node.entered)
				before = snapshot()
				before.check(t, "old", false)
				renameDone := start(func() error { return postDefaultRename(t, srv, body, http.StatusConflict, "conflict") })
				wait()
				releaseNode()
				if err := join(delivery); err != nil {
					t.Fatal(err)
				}
				mid := snapshot()
				mid.check(t, "old", true)
				release()
				if err := join(renameDone); err != nil {
					t.Fatal(err)
				}
				if snapshot() != mid {
					t.Fatal("stale rename changed a committed row")
				}
				if err := rename(); err != nil {
					t.Fatal(err)
				}
			case "lost-commit-reply":
				worker.afterSet, worker.loseReply = stop, true
				delivery := start(settle)
				waitChannelTestSignal(t, node.entered)
				before = snapshot()
				before.check(t, "old", false)
				releaseNode()
				wait()
				snapshot().check(t, "old", true)
				if err := rename(); err != nil {
					t.Fatal(err)
				}
				snapshot().check(t, "new", true)
				release()
				if err := join(delivery); err != nil {
					t.Fatal(err)
				}
				if cached, ok := s.tags.Cached(); ok && (cached["s1"] == nil || !slices.Equal(cached["s1"].Tags, []string{"new", "ordinary"})) {
					t.Fatal("lost COMMIT response installed the pre-rename tag cache")
				}
			}
			final := snapshot()
			final.check(t, "new", true)
			wantReceipt := before.receipt + 1
			if order == "rename-first" || order == "rollback" {
				wantReceipt++
			}
			if final.profile != before.profile+1 || final.book != before.book+2 || final.receipt != wantReceipt || node.starts.Load() != 1 {
				t.Fatalf("wrong revisions or repeated node start: before %d/%d/%d after %d/%d/%d starts %d", before.profile, before.book, before.receipt, final.profile, final.book, final.receipt, node.starts.Load())
			}
			if err := settle(); err != nil || !reflect.DeepEqual(final, snapshot()) {
				t.Fatal("terminal receipt replay was not a durable no-op")
			}
		})
	}
}
