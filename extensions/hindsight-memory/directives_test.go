package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type ruleFixture struct {
	t             *testing.T
	e             *engine
	bank          string
	items         []directive
	entry         wire.AssistantLedgerEntry
	writes, posts int
	fail          string
	other         string
}

func newRuleFixture(t *testing.T) *ruleFixture {
	f := &ruleFixture{t: t, items: []directive{}}
	s := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(s.Close)
	cfg, err := normalizeConfig(config{Enabled: true, AllowWrites: true, OwnerID: "owner", Endpoint: s.URL, TimeoutSeconds: 2}, "")
	if err != nil {
		t.Fatal(err)
	}
	f.e = &engine{cfg: cfg, client: newClient(cfg, "", s.Client()), dir: t.TempDir(), ledger: f.call, canSync: true}
	b, err := f.e.openBank(t.Context(), f.e.configuredPartition("main"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	f.bank = b.id
	b.state.Created = true
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *ruleFixture) serve(w http.ResponseWriter, r *http.Request) {
	path := "/v1/default/banks/" + f.bank + "/directives"
	if r.Method == "GET" {
		if f.fail == "offline" {
			w.WriteHeader(503)
			return
		}
		if f.fail == "timeout" {
			<-r.Context().Done()
			return
		}
		q := r.URL.Query()
		if r.URL.Path != path || q.Get("tags") == "" || q.Get("limit") != "100" || q.Get("active_only") != "false" || q.Get("tags_match") != "all_strict" {
			f.t.Error("wrong directive query")
		}
		offset, _ := strconv.Atoi(q.Get("offset"))
		end := min(len(f.items), offset+1)
		if f.fail == "short" {
			end = offset
		}
		json.NewEncoder(w).Encode(map[string]any{"items": f.items[offset:end], "total": len(f.items), "offset": offset})
		return
	}
	var d directive
	if json.NewDecoder(r.Body).Decode(&d) != nil {
		w.WriteHeader(400)
		return
	}
	d.Bank = f.bank
	if r.Method == "POST" && r.URL.Path == path {
		f.posts++
		d.ID = "item"
		f.items = append(f.items, d)
	} else if r.Method == "PATCH" && r.URL.Path == path+"/item" {
		d.ID = "item"
		f.items[0] = d
	} else {
		w.WriteHeader(400)
		return
	}
	if f.fail == "tamper" {
		f.items[0].Content = "changed externally"
	}
	if f.fail == "stage" && !d.Active || f.fail == "activate" && d.Active || f.fail == "retire" && !d.Active {
		w.WriteHeader(503)
		return
	}
	json.NewEncoder(w).Encode(d)
}

func (f *ruleFixture) call(ctx context.Context, method string, in, out any) error {
	switch method {
	case "assistant.rulebooks.list":
		out.(*wire.AssistantRulebooksListResult).Rulebooks = []wire.AssistantRulebookConfig{{Slug: "main-work", Title: "Main"}, {Slug: "shared-work", Title: "Shared"}}
		return nil
	case "assistant.entries.list":
		q := in.(wire.AssistantEntriesParams)
		if q.Type != "rule" || q.Status != "active" {
			f.t.Fatal(q)
		}
		page := out.(*wire.AssistantEntriesResult)
		if q.Tag == "rulebook:main-work" && f.entry.ID != "" {
			page.Entries = []wire.AssistantLedgerEntry{f.entry}
		}
		if q.Tag == "rulebook:shared-work" && f.other != "" {
			page.Entries = []wire.AssistantLedgerEntry{{ID: "peer", Type: "rule", Status: "active", Text: f.other, Rule: &wire.AssistantEntryRule{Rulebook: "shared-work", Key: "peer"}}}
		}
		return nil
	case "assistant.entries.write":
		p := in.(wire.AssistantEntriesWriteParams)
		if p.IdempotencyKey == "" || p.CallerSession != "session" || p.Entry.Supersedes != f.entry.ID || string(p.ExpectedHeadID) != f.entry.ID || len(f.items) != 1 || f.items[0].Active || f.items[0].Content != p.Entry.Text {
			f.t.Fatal("missing CAS or inactive readback")
		}
		if f.fail == "before" {
			return context.DeadlineExceeded
		}
		f.entry = p.Entry
		f.entry.ID = fmt.Sprint(f.writes + 1)
		f.entry.Status = "active"
	case "assistant.entries.withdraw":
		p := in.(wire.AssistantEntriesWithdrawParams)
		if p.ID == "" || p.ID != p.ExpectedHeadID || string(p.ID) != f.entry.ID || p.IdempotencyKey == "" || !f.items[0].Active {
			f.t.Fatal("withdrawal order")
		}
		if f.fail == "before" {
			return context.DeadlineExceeded
		}
		f.entry = wire.AssistantLedgerEntry{}
	default:
		f.t.Fatal(method)
	}
	f.writes++
	if f.fail == "lost" {
		return context.DeadlineExceeded
	}
	return nil
}

func (f *ruleFixture) preview(p ruleEdit) ruleEdit {
	f.t.Helper()
	p.Confirm = ""
	v, err := f.e.syncRule(f.t.Context(), p, "session")
	if err != nil || v.Confirm == "" {
		f.t.Fatal(v, err)
	}
	p.Confirm = v.Confirm
	return p
}
func (f *ruleFixture) apply(p ruleEdit) {
	f.t.Helper()
	if _, err := f.e.syncRule(f.t.Context(), p, "session"); err != nil {
		f.t.Fatal(err)
	}
}
func sampleRule() ruleEdit {
	return ruleEdit{Book: "main-work", Key: "review", Content: "Review the evidence.", Priority: 95}
}

func TestDirectiveResume(t *testing.T) {
	for _, failure := range []string{"stage", "before", "lost", "activate"} {
		t.Run(failure, func(t *testing.T) {
			f := newRuleFixture(t)
			p := f.preview(sampleRule())
			f.fail = failure
			if _, err := f.e.syncRule(t.Context(), p, "session"); err == nil {
				t.Fatal("expected interruption")
			}
			f.fail = ""
			restarted := *f.e
			f.e = &restarted
			view, err := f.e.syncRule(t.Context(), ruleEdit{Book: p.Book}, "session")
			if err != nil || view.Differences[p.Key] != "pending" {
				t.Fatal(view, err)
			}
			f.apply(p)
			f.apply(p)
			if f.posts != 1 || f.writes != 1 || !f.items[0].Active || f.entry.Text != p.Content {
				t.Fatal(f)
			}
			p.Content = "Updated rule."
			f.apply(f.preview(p))
			p.Disable = true
			p = f.preview(p)
			f.fail = "retire"
			if _, err := f.e.syncRule(t.Context(), p, "session"); err == nil {
				t.Fatal("expected interruption")
			}
			f.fail = ""
			f.apply(p)
			if f.writes != 3 || f.entry.ID != "" || f.items[0].Active {
				t.Fatal(f)
			}
		})
	}
}

func TestDirectiveLedgerIsolation(t *testing.T) {
	for _, failure := range []string{"offline", "timeout", "external", "empty", "short", "tamper", "head"} {
		t.Run(failure, func(t *testing.T) {
			f := newRuleFixture(t)
			p := sampleRule()
			f.apply(f.preview(p))
			p.Content = "Only after approval."
			p = f.preview(p)
			switch failure {
			case "external":
				f.items[0].Content = "Untrusted"
			case "empty":
				f.items = []directive{}
			case "head":
				f.entry.ID = "replacement"
			}
			f.fail = failure
			before := digest(f.entry)
			ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
			defer cancel()
			if _, err := f.e.syncRule(ctx, p, "session"); err == nil {
				t.Fatal("accepted changed or incomplete snapshot")
			}
			if digest(f.entry) != before || f.writes != 1 {
				t.Fatal("ledger changed")
			}
			if failure == "external" || failure == "empty" {
				v, err := f.e.syncRule(t.Context(), ruleEdit{Book: p.Book}, "session")
				if err != nil || v.Differences[p.Key] == "" || digest(f.entry) != before {
					t.Fatal(v, err)
				}
			}
		})
	}
}

func TestDirectiveTagsAndBudget(t *testing.T) {
	f := newRuleFixture(t)
	p := sampleRule()
	f.other = strings.Repeat("x", 6100)
	if _, err := f.e.syncRule(t.Context(), f.preview(p), "session"); err == nil || f.posts != 0 {
		t.Fatal("over budget")
	}
	f.other = ""
	f.apply(f.preview(p))
	tags, _ := synthesisTags("worker-pitfalls")
	if hasTags(f.items[0].Tags, tags) || len(f.items[0].Tags) != 3 {
		t.Fatal("conversation rule entered reflect")
	}
	f.items = append([]directive{{ID: "foreign", Bank: f.bank, Tags: ruleTags("leader-work", "other")}, {ID: "mixed", Bank: f.bank, Tags: append(ruleTags(p.Book, "mixed"), tags...)}}, f.items...)
	v, err := f.e.syncRule(t.Context(), ruleEdit{Book: p.Book}, "session")
	if err != nil || len(v.Source) != 1 || v.Source[p.Key].Content != p.Content {
		t.Fatal(v, err)
	}
	f = newRuleFixture(t)
	p.Book, p.Target = "shared-work", "worker-pitfalls"
	f.apply(f.preview(p))
	if f.writes != 0 || !hasTags(f.items[0].Tags, tags) || len(f.items[0].Tags) != len(tags) {
		t.Fatal("synthesis crossed the ledger boundary")
	}
}

func TestDirectiveConnectorGate(t *testing.T) {
	f := newRuleFixture(t)
	invoke := func(method, name, session string, p ruleEdit) (ruleView, error) {
		raw, _ := json.Marshal(map[string]any{"contribution": "hindsight", "name": name, "args": p, "conversation_id": session})
		out, err := f.e.ruleConnector(t.Context(), method, raw)
		var v ruleView
		if err == nil && method == "actions.do" {
			err = json.Unmarshal([]byte(out.(map[string]string)["text"]), &v)
		}
		return v, err
	}
	p := sampleRule()
	v, err := invoke("actions.do", previewAction, "session", p)
	if err != nil || v.Change != "add" || v.Bytes == 0 {
		t.Fatal(v, err)
	}
	p.Confirm = v.Confirm
	for _, session := range []string{"", "other"} {
		if _, err := invoke("actions.do", applyAction, session, p); err == nil {
			t.Fatal("unbound confirmation")
		}
	}
	if _, err := invoke("tools.call", applyAction, "session", p); err == nil {
		t.Fatal("ungated action")
	}
	f.e.canSync = false
	if _, err := invoke("actions.do", applyAction, "session", p); err == nil || f.posts != 0 {
		t.Fatal("missing write grant")
	}
	f.e.canSync = true
	if _, err := invoke("actions.do", applyAction, "session", p); err != nil || f.writes != 1 {
		t.Fatal(err)
	}
}

func TestDirectiveWithdrawalReplay(t *testing.T) {
	f := newRuleFixture(t)
	p := f.preview(sampleRule())
	f.apply(p)
	retire := f.preview(ruleEdit{Book: p.Book, Key: p.Key, Disable: true})
	f.fail = "lost"
	if _, err := f.e.syncRule(t.Context(), retire, "session"); err == nil || f.entry.ID != "" || !f.items[0].Active {
		t.Fatal("lost withdrawal reply")
	}
	f.fail = ""
	f.apply(retire)
	if _, err := f.e.syncRule(t.Context(), p, "session"); err == nil || f.writes != 2 || f.items[0].Active {
		t.Fatal("old confirmation reactivated a retired rule")
	}
	f.apply(f.preview(p))
	if f.writes != 3 || f.entry.ID == "" || !f.items[0].Active {
		t.Fatal("new confirmation could not restore rule")
	}
}

func TestDirectiveConcurrentHead(t *testing.T) {
	f := newRuleFixture(t)
	p := sampleRule()
	f.apply(f.preview(p))
	p.Content = "Next revision."
	p = f.preview(p)
	f.fail = "before"
	if _, err := f.e.syncRule(t.Context(), p, "session"); err == nil {
		t.Fatal("expected interrupted write")
	}
	f.entry.ID = "newer"
	f.entry.Text = "A separately confirmed revision."
	f.fail = ""
	if _, err := f.e.syncRule(t.Context(), p, "session"); err != errConflict {
		t.Fatal("stale revision accepted", err)
	}
	if f.writes != 1 || f.entry.ID != "newer" {
		t.Fatal("newer head replaced")
	}
	if f.preview(p).Confirm == p.Confirm {
		t.Fatal("new preview still bound to stale head")
	}
}

func TestDirectiveWithdrawalTamper(t *testing.T) {
	f := newRuleFixture(t)
	p := sampleRule()
	f.apply(f.preview(p))
	retire := f.preview(ruleEdit{Book: p.Book, Key: p.Key, Disable: true})
	f.fail = "before"
	if _, err := f.e.syncRule(t.Context(), retire, "session"); err == nil {
		t.Fatal("expected interruption")
	}
	f.fail = ""
	f.items[0].Content = "Changed after preview"
	if _, err := f.e.syncRule(t.Context(), retire, "session"); err != errConflict || f.writes != 1 || f.entry.Text != p.Content {
		t.Fatal("withdrawal crossed a source edit")
	}
}
