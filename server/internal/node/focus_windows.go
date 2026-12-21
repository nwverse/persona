//go:build windows && focuslab

package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/focusbox"
)

// Each opt-in chat has an independent sealed outbox. Unknown, missing
// or conflicting bindings must never silently turn privacy off.
func focusBinding(dirs, id, thread string) (focusbox.Store, focusbox.Box, error) {
	var selected focusbox.Store
	var result focusbox.Box
	for _, dir := range filepath.SplitList(dirs) {
		store := focusbox.Store(dir)
		box, err := store.Read()
		if err != nil {
			return "", result, err
		}
		if box.Target.Session == id || box.Target.Thread == thread {
			if selected != "" || box.Target.Session != id || (thread != "" && thread != box.Target.Thread) {
				return "", result, focusbox.ErrConflict
			}
			selected, result = store, box
		}
	}
	return selected, result, nil
}

// Narrow, opt-in gate for an existing owner chat. Run before echo and receipt
// caching: a held message must not be matched to an unrelated transcript line.
func (n *Node) focusHold(method, id, text string, o sendOpts, unsupported bool, params []byte) (any, bool, error) {
	dir := os.Getenv("PERSONA_FOCUS_LAB_DIR")
	if dir == "" {
		return nil, false, nil
	}
	src, ok := n.codexSource(id)
	box, b, err := focusBinding(dir, id, src.thread)
	fail := func() (any, bool, error) {
		return nil, true, refusal("codex_read_only", "Private outbox unavailable or unsupported request. Nothing submitted.", nil)
	}
	if err != nil {
		return fail()
	}
	if box == "" {
		return nil, false, nil
	}
	if !ok || src.home != b.Target.Home {
		return fail()
	}
	if b.RetiredID(o.ClientMsgID) {
		return fail()
	}
	if b.Disabled {
		for _, m := range b.Rows {
			if m.ID == o.ClientMsgID {
				return fail()
			}
		}
		return nil, false, nil
	}
	// The text-only store cannot preserve external content provenance.
	if n.hasSessionContentTaint(id) || method != "session.send" || !ok || n.sessionScope != nil || n.codexBlocked(id) || !rolloutUUID(src.thread) ||
		!o.OwnerInput || !ownerInputExact(params) || unsupported || o.Steer || o.CompactIfFull || o.SwitchNow ||
		o.ApplySwitch || o.RelayFrom != "" || o.OnceID != "" || o.ClientMsgID == "" || !codexDesktopChat(src) {
		return fail()
	}
	state, err := box.Hold(focusbox.Target{Session: id, Home: src.home, Thread: src.thread}, o.ClientMsgID, text)
	if err != nil {
		return fail()
	}
	// A local hold is not a Codex queue receipt. No silent route change.
	if state == focusbox.Unknown {
		return nil, true, uncertain(errors.New("Previous attempt unconfirmed. Check the private outbox before continuing."))
	}
	if state == focusbox.Cancelled {
		return nil, true, refusal("codex_read_only", "Private message was cancelled.", nil)
	}
	return map[string]any{"ok": true, "focus_state": state, "waits_on_computer": state == focusbox.Held, "queued": state == focusbox.Queued}, true, nil
}

type focusNative struct {
	ctx          context.Context
	s            *codexStdio
	home, thread string
}

func focusLiteral(v string) string { return "CAST(X'" + hex.EncodeToString([]byte(v)) + "' AS TEXT)" }
func (f focusNative) Probe(t focusbox.Target, m focusbox.Message) (string, error) {
	if t.Home != f.home || t.Thread != f.thread || !rolloutUUID(t.Thread) {
		return "", focusbox.ErrConflict
	}
	// Only native history, never a local text match, may confirm consumption.
	db := codexHistoryDBPath(t.Home)
	if db == "" {
		return "", errors.New("no history database")
	}
	query := fmt.Sprintf("SELECT count(*) AS n, sum(CASE WHEN json_array_length(item_json,'$.content')=1 AND json_extract(item_json,'$.content[0].type')='text' AND json_extract(item_json,'$.content[0].text')=%s THEN 1 ELSE 0 END) AS matched FROM thread_items WHERE thread_id=%s AND item_type='userMessage' AND json_extract(item_json,'$.clientId')=%s;", focusLiteral(m.Text), focusLiteral(t.Thread), focusLiteral(m.ID))
	var rows []struct{ N, Matched int }
	if err := readSQLiteJSON(f.ctx, db, strings.NewReader(query+"\n"), &rows); err != nil {
		return "", err
	}
	if len(rows) != 1 || rows[0].N > 1 || rows[0].N != rows[0].Matched {
		return "", focusbox.ErrConflict
	}
	count := 0
	params := map[string]any{"threadId": t.Thread}
	for pages := 0; ; pages++ {
		if pages >= 32 {
			return "", errors.New("queue snapshot incomplete")
		}
		var page struct {
			Data []struct {
				ID, ClientUserMessageID string
				Input                   []struct{ Type, Text string }
			}
			NextCursor string
		}
		if err := f.s.call(f.ctx, "thread/queue/list", params, &page); err != nil {
			return "", err
		}
		if page.Data == nil {
			return "", errors.New("missing queue data")
		}
		for _, v := range page.Data {
			if v.ClientUserMessageID != m.ID {
				continue
			}
			if v.ID == "" || len(v.Input) != 1 || v.Input[0].Type != "text" || v.Input[0].Text != m.Text {
				return "", focusbox.ErrConflict
			}
			count++
		}
		if page.NextCursor == "" {
			break
		}
		params["cursor"] = page.NextCursor
	}
	if count+rows[0].N > 1 {
		return "", focusbox.ErrConflict
	}
	if rows[0].N == 1 {
		return focusbox.Consumed, nil
	}
	if count == 1 {
		return focusbox.Queued, nil
	}
	return "", nil
}
func (f focusNative) Add(t focusbox.Target, m focusbox.Message) error {
	if t.Home != f.home || t.Thread != f.thread {
		return focusbox.ErrConflict
	}
	input := codexDesktopInput([]codexDesktopMessage{{text: m.Text, clientID: m.ID}})
	return codexdesktop.AddSubmission(f.ctx, f.s.call, t.Thread, m.ID, input)
}

func (n *Node) focusControl(id string, params []byte) (any, error) {
	var c focusbox.Command
	dirs := os.Getenv("PERSONA_FOCUS_LAB_DIR")
	src, ok := n.codexSource(id)
	fail := refusal("codex_read_only", "Private outbox unavailable or changed. Refresh before continuing.", nil)
	if dirs == "" || !ok || n.sessionScope != nil || n.codexBlocked(id) || !rolloutUUID(src.thread) || !codexDesktopChat(src) || json.Unmarshal(params, &c) != nil {
		return nil, fail
	}
	// A positively identified different chat may keep its ordinary composer.
	// A missing or unreadable store is never an indication that privacy is off.
	s, _, err := focusBinding(dirs, id, src.thread)
	if err != nil {
		return nil, fail
	}
	if s == "" {
		if c.Action == "status" {
			return map[string]any{"session": id, "revision": "unbound", "enabled": false, "bound": false, "rows": []any{}}, nil
		}
		return nil, fail
	}
	// Recheck the session at release as its provenance may have changed while held.
	if (c.Action == "hold" || c.Action == "release-once") && n.hasSessionContentTaint(id) {
		return nil, fail
	}
	v, e := s.Control(focusbox.Target{Session: id, Home: src.home, Thread: src.thread}, c, func(b focusbox.Box, id, action string) error {
		_, err := focusManual(s, b, id, action)
		return err
	})
	if e != nil {
		return nil, fail
	}
	if v.Enabled && (c.Action == "status" || c.Action == "check") {
		syncFocus(s, &v, src.home)
	}
	return v, nil
}

// FocusManual is the local command entry point. The user explicitly releases one item from
// privacy mode. It never calls the URI, follower, CLI queue or normal send.
func FocusManual(dir, id, action string) (string, error) {
	store := focusbox.Store(dir)
	if action == "cancel" {
		return store.Act(id, action, nil)
	}
	if action != "release-once" && action != "check" {
		return "", focusbox.ErrBlocked
	}
	b, err := store.Read()
	if err != nil {
		return "", err
	}
	return focusManual(store, b, id, action)
}
func focusManual(store focusbox.Store, b focusbox.Box, id, action string) (string, error) {
	t := b.Target
	home, err := os.UserHomeDir()
	if err != nil || !strings.EqualFold(filepath.Clean(t.Home), filepath.Join(home, ".codex")) || !rolloutUUID(t.Thread) {
		return "", focusbox.ErrConflict
	}
	cli := codexDesktopQueueCLI(t.Home)
	if cli == "" {
		return "", errors.New("no verified Desktop queue")
	}
	src := codexSource{home: t.Home, thread: t.Thread, path: rolloutPath(t.Home, t.Thread)}
	if !codexDesktopChat(src) {
		return "", focusbox.ErrConflict
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if action == "release-once" && (&Node{}).codexDesktopQueuePaused(ctx, src) {
		return "", errCodexDesktopQueuePaused
	}
	s, err := startCodexStdio(ctx, cli, t.Home, os.TempDir())
	if err != nil {
		return "", err
	}
	defer s.close()
	return store.Manual(b, id, action, focusNative{ctx, s, t.Home, t.Thread})
}

// A queue receipt says nothing about a reply. Only show the final agent item
// designated by a completed, single-input turn. Never copy history into the box.
func focusResult(ctx context.Context, home, thread string, m focusbox.Message) (string, string) {
	db := codexHistoryDBPath(home)
	if db == "" || !rolloutUUID(thread) {
		return "", ""
	}
	query := fmt.Sprintf(`SELECT
 CASE WHEN json_array_length(u.item_json,'$.content')=1 AND json_extract(u.item_json,'$.content[0].type')='text'
 AND json_type(u.item_json,'$.content[0].text')='text' THEN json_extract(u.item_json,'$.content[0].text') END AS body,
 CASE WHEN t.status='completed' AND t.completed_at IS NOT NULL AND t.first_user_item_id=u.item_id
 AND a.item_type='agentMessage' AND a.rollout_ordinal>u.rollout_ordinal
 AND json_extract(a.item_json,'$.phase')='final_answer' AND json_type(a.item_json,'$.text')='text'
 AND length(CAST(json_extract(a.item_json,'$.text') AS BLOB))<=65536
 AND (SELECT count(*) FROM thread_items x WHERE x.thread_id=u.thread_id AND x.turn_id=u.turn_id AND x.item_type='userMessage')=1
 THEN json_extract(a.item_json,'$.text') END AS reply
 FROM thread_items u LEFT JOIN thread_turns t USING(thread_id,turn_id)
 LEFT JOIN thread_items a ON a.thread_id=u.thread_id AND a.turn_id=u.turn_id AND a.item_id=t.final_agent_item_id
 WHERE u.thread_id=%s AND u.item_type='userMessage' AND json_extract(u.item_json,'$.clientId')=%s LIMIT 2;
`, focusLiteral(thread), focusLiteral(m.ID))
	var rows []struct{ Body, Reply string }
	if readSQLiteJSON(ctx, db, strings.NewReader(query), &rows) != nil || len(rows) != 1 || rows[0].Body == "" || sha256.Sum256([]byte(rows[0].Body)) != m.Digest {
		return "", ""
	}
	return rows[0].Body, rows[0].Reply
}

func syncFocus(s focusbox.Store, v *focusbox.View, home string) {
	b, err := s.Read()
	if err != nil || b.Disabled || b.Target.Session != v.Session || strconv.FormatUint(b.Revision, 10) != v.Revision || len(b.Rows) != len(v.Rows) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	terminal := 0
	for i := len(b.Rows) - 1; i >= 0; i-- {
		m := b.Rows[i]
		if m.State == focusbox.Held {
			continue
		}
		if m.State == focusbox.Cancelled {
			continue
		}
		if m.State == focusbox.Consumed {
			terminal++
			if terminal > 3 {
				continue
			}
		}
		body, reply := focusResult(ctx, home, b.Target.Thread, m)
		if body == "" {
			continue
		}
		if m.State != focusbox.Consumed {
			if s.Confirm(b, m.ID) != nil {
				return
			}
			b.Revision++
			v.Revision = strconv.FormatUint(b.Revision, 10)
			v.Rows[i].State = focusbox.Consumed
		}
		v.Rows[i].Body = body
		v.Rows[i].Reply = reply
	}
}
