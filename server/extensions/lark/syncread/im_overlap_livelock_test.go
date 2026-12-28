package syncread

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
)

func seedIndexedMessages(idx *memIndex, ids ...string) {
	for _, id := range ids {
		idx.recs[wire.KeyMessage+id] = wire.IndexRecord{Key: wire.KeyMessage + id}
	}
}

func TestModeIMOverlapThreadsDoNotStarvePendingWork(t *testing.T) {
	t.Run("resuming thread behind imChatThreadsMost overlap threads", func(t *testing.T) {
		clk := syncreadtest.NewClock()
		f := syncreadtest.NewOpen(t, clk)
		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", wire.TierFull)
		b.Mode = wire.ModeIM
		b.Budget = 5 * time.Minute

		f.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{
			map[string]any{"chat_id": "oc_resume", "name": "Busy Topics", "chat_mode": "topic"},
		}})
		f.Data("/open-apis/search/v2/message", map[string]any{"items": []string{}})

		baseAt := syncreadtest.Now.Add(-10 * time.Minute)
		idx := newMemIndex()
		var pageItems []any
		for i := range imChatThreadsMost {
			id := fmt.Sprintf("om_ov_%d", i)
			th := fmt.Sprintf("omt_ov_%d", i)
			m := textMsg(id, "oc_resume", "ou_a", "overlap topic", baseAt.Add(time.Duration(i)*time.Second))
			m["thread_id"] = th
			pageItems = append(pageItems, m)
			seedIndexedMessages(idx, id)
		}
		// Resuming thread whose root was already committed on the previous run.
		resumeAt := baseAt.Add(time.Duration(imChatThreadsMost) * time.Second)
		resumeRoot := textMsg("om_resume_root", "oc_resume", "ou_a", "resuming root", resumeAt)
		resumeRoot["thread_id"] = "omt_resume"
		pageItems = append(pageItems, resumeRoot)
		seedIndexedMessages(idx, "om_resume_root")

		lateReply := textMsg("om_resume_tail", "oc_resume", "ou_b", "tail reply", resumeAt.Add(2*time.Minute))
		lateReply["thread_id"] = "omt_resume"

		f.Handle("/open-apis/im/v1/messages", func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("container_id") {
			case "oc_resume":
				syncreadtest.WriteData(w, map[string]any{"items": pageItems})
			case "omt_resume":
				syncreadtest.WriteData(w, map[string]any{"items": []any{lateReply}})
			default:
				syncreadtest.WriteData(w, map[string]any{"items": []any{}})
			}
		})

		cursors := map[string]string{
			"im:oc_resume":                  syncreadtest.MsgTime(resumeAt),
			threadCursorStem + "omt_resume": syncreadtest.MsgTime(resumeAt.Add(time.Minute)),
		}
		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Cursors[threadCursorStem+"omt_resume"]; got != "done" {
			t.Fatalf("resuming thread cursor = %q, want done (starved by overlap threads)", got)
		}
		found := false
		for _, m := range res.Messages {
			if m.ID == "om_resume_tail" {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing om_resume_tail from resumed thread; got %d messages", len(res.Messages))
		}
	})

	t.Run("page 2 behind overlap burst on page 1", func(t *testing.T) {
		clk := syncreadtest.NewClock()
		f := syncreadtest.NewOpen(t, clk)
		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", wire.TierFull)
		b.Mode = wire.ModeIM
		b.Budget = 5 * time.Minute

		f.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{
			map[string]any{"chat_id": "oc_p2", "name": "Multi Page Topics", "chat_mode": "topic"},
		}})
		f.Data("/open-apis/search/v2/message", map[string]any{"items": []string{}})

		baseAt := syncreadtest.Now.Add(-10 * time.Minute)
		idx := newMemIndex()
		var page1 []any
		overlapN := imChatThreadsMost + 2
		for i := range overlapN {
			id := fmt.Sprintf("om_p1_%d", i)
			th := fmt.Sprintf("omt_p1_%d", i)
			m := textMsg(id, "oc_p2", "ou_a", "overlap topic", baseAt.Add(time.Duration(i)*time.Second))
			m["thread_id"] = th
			page1 = append(page1, m)
			seedIndexedMessages(idx, id)
		}
		oldAt := baseAt.Add(time.Duration(overlapN) * time.Second)
		p2At := oldAt.Add(30 * time.Second)
		p2Msg := textMsg("om_p2_new", "oc_p2", "ou_b", "new message on page 2", p2At)

		f.Handle("/open-apis/im/v1/messages", func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			if q.Get("container_id") == "oc_p2" {
				if q.Get("page_token") == "" {
					syncreadtest.WriteData(w, map[string]any{"items": page1, "has_more": true, "page_token": "p2"})
					return
				}
				syncreadtest.WriteData(w, map[string]any{"items": []any{p2Msg}})
				return
			}
			syncreadtest.WriteData(w, map[string]any{"items": []any{}})
		})

		cursors := map[string]string{"im:oc_p2": syncreadtest.MsgTime(oldAt)}
		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, m := range res.Messages {
			if m.ID == "om_p2_new" {
				found = true
			}
		}
		if !found {
			t.Fatalf("page 2 message om_p2_new starved by page 1 overlap threads")
		}
		if got := res.Cursors["im:oc_p2"]; got != syncreadtest.MsgTime(p2At) {
			t.Fatalf("chat cursor = %q, want %q", got, syncreadtest.MsgTime(p2At))
		}
	})

	t.Run("new plain message behind overlap burst on same page", func(t *testing.T) {
		clk := syncreadtest.NewClock()
		f := syncreadtest.NewOpen(t, clk)
		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", wire.TierFull)
		b.Mode = wire.ModeIM
		b.Budget = 5 * time.Minute

		f.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{
			map[string]any{"chat_id": "oc_plain", "name": "Burst Plus Plain", "chat_mode": "topic"},
		}})
		f.Data("/open-apis/search/v2/message", map[string]any{"items": []string{}})

		baseAt := syncreadtest.Now.Add(-10 * time.Minute)
		idx := newMemIndex()
		var pageItems []any
		overlapN := imChatThreadsMost + 2
		for i := range overlapN {
			id := fmt.Sprintf("om_ovp_%d", i)
			th := fmt.Sprintf("omt_ovp_%d", i)
			m := textMsg(id, "oc_plain", "ou_a", "overlap topic", baseAt.Add(time.Duration(i)*time.Second))
			m["thread_id"] = th
			pageItems = append(pageItems, m)
			seedIndexedMessages(idx, id)
		}
		oldAt := baseAt.Add(time.Duration(overlapN) * time.Second)
		newAt := oldAt.Add(30 * time.Second)
		plainNew := textMsg("om_plain_new", "oc_plain", "ou_b", "new plain message", newAt)
		pageItems = append(pageItems, plainNew)

		f.Handle("/open-apis/im/v1/messages", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("container_id") == "oc_plain" {
				syncreadtest.WriteData(w, map[string]any{"items": pageItems})
				return
			}
			syncreadtest.WriteData(w, map[string]any{"items": []any{}})
		})

		cursors := map[string]string{"im:oc_plain": syncreadtest.MsgTime(oldAt)}
		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, m := range res.Messages {
			if m.ID == "om_plain_new" {
				found = true
			}
		}
		if !found {
			t.Fatalf("new plain message om_plain_new starved by overlap threads")
		}
		if got := res.Cursors["im:oc_plain"]; got != syncreadtest.MsgTime(newAt) {
			t.Fatalf("chat cursor = %q, want %q", got, syncreadtest.MsgTime(newAt))
		}
	})
}

func TestRapidModeIMOverlapAlwaysMakesProgress(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", wire.TierFull)
	b.Mode = wire.ModeIM
	b.Budget = 5 * time.Minute

	f.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{
		map[string]any{"chat_id": "oc_prop", "name": "Prop Chat", "chat_mode": "topic"},
	}})
	f.Data("/open-apis/search/v2/message", map[string]any{"items": []string{}})

	rapid.Check(t, func(rt *rapid.T) {
		overlapCount := rapid.IntRange(0, imChatThreadsMost+10).Draw(rt, "overlapCount")
		pendingKind := rapid.IntRange(0, 2).Draw(rt, "pendingKind")

		baseAt := syncreadtest.Now.Add(-10 * time.Minute)
		idx := newMemIndex()
		var page1 []any
		for i := range overlapCount {
			id := fmt.Sprintf("om_o_%d", i)
			th := fmt.Sprintf("omt_o_%d", i)
			m := textMsg(id, "oc_prop", "ou_a", "old topic", baseAt.Add(time.Duration(i)*time.Second))
			m["thread_id"] = th
			page1 = append(page1, m)
			seedIndexedMessages(idx, id)
		}
		oldAt := baseAt.Add(time.Duration(overlapCount) * time.Second)
		newAt := oldAt.Add(30 * time.Second)
		cursors := map[string]string{"im:oc_prop": syncreadtest.MsgTime(oldAt)}

		var wantID string
		var page2 []any
		switch pendingKind {
		case 0: // resuming thread with already-indexed root
			root := textMsg("om_res_root", "oc_prop", "ou_a", "res root", oldAt)
			root["thread_id"] = "omt_res"
			page1 = append(page1, root)
			seedIndexedMessages(idx, "om_res_root")
			cursors[threadCursorStem+"omt_res"] = syncreadtest.MsgTime(oldAt.Add(5 * time.Second))
			wantID = "om_res_reply"
		case 1: // new message on page 2
			page2 = []any{textMsg("om_p2_target", "oc_prop", "ou_b", "p2 target", newAt)}
			wantID = "om_p2_target"
		case 2: // new plain message at end of page 1
			page1 = append(page1, textMsg("om_plain_target", "oc_prop", "ou_b", "plain target", newAt))
			wantID = "om_plain_target"
		}

		f.Handle("/open-apis/im/v1/messages", func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			switch q.Get("container_id") {
			case "oc_prop":
				if q.Get("page_token") == "" {
					resp := map[string]any{"items": page1}
					if len(page2) > 0 {
						resp["has_more"] = true
						resp["page_token"] = "p2"
					}
					syncreadtest.WriteData(w, resp)
					return
				}
				syncreadtest.WriteData(w, map[string]any{"items": page2})
			case "omt_res":
				rep := textMsg("om_res_reply", "oc_prop", "ou_b", "res reply", newAt)
				rep["thread_id"] = "omt_res"
				syncreadtest.WriteData(w, map[string]any{"items": []any{rep}})
			default:
				syncreadtest.WriteData(w, map[string]any{"items": []any{}})
			}
		})

		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil {
			rt.Fatalf("Run error: %v", err)
		}
		found := false
		for _, m := range res.Messages {
			if string(m.ID) == wantID {
				found = true
				break
			}
		}
		if !found {
			rt.Fatalf("pending work %s (kind=%d, overlap=%d) starved", wantID, pendingKind, overlapCount)
		}
	})
}
