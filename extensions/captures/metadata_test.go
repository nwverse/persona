package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestCaptureMetadataManualSaveAndFiling(t *testing.T) {
	ctx := t.Context()
	hub, kb := newMemoryRecordHub(), newMemoryKB()
	model := &scriptedModel{answer: plainAnswer}
	service, store := newRecordService(t, hub, WithClassifier(newModelClassifier(model)))
	program := programWithService(service)
	initial := renderPage(t, program, InboxPage, "en", "")
	saved := actionView(t, program, actionSave, initial.State, map[string]string{
		"note": "Draft diagram", "project": "sample-1", "space": "desk",
		"tags": `["design","plan, draft"]`, "auto_tag": "false",
	})
	var state pageState
	if err := json.Unmarshal([]byte(initial.State), &state); err != nil {
		t.Fatal(err)
	}
	row := storedCapture(t, store, state.Operation)
	if row.Project != "sample-1" || row.SpaceHint != "desk" || row.AutoTag == nil || *row.AutoTag ||
		row.Status != StatusSorted || !row.Untagged() || !row.Sensitive() || row.Notice != nil {
		t.Fatalf("unexpected stored capture: %+v", row)
	}
	if strings.Contains(mustMarshalView(t, saved), "sample-1") {
		t.Fatal("project leaked outside owner history")
	}
	actionView(t, program, actionSave, initial.State, map[string]string{"note": "retry", "project": "another"})
	if changed, err := store.SaveClassification(ctx, testScope, row.ID, Classification{Tagged: true}, true, testCurrentTime); err != nil || changed {
		t.Fatalf("manual capture accepted classification: %v %v", changed, err)
	}
	service, store = newRecordService(t, hub, WithClassifier(newModelClassifier(model)), WithFiler(&kbFiler{kb: kb}))
	kb.loseReply = true
	runRound(t, service)
	runRound(t, service)
	filed := storedCapture(t, store, state.Operation)
	doc := kb.only(t)
	if model.count() != 0 || filed.Status != StatusFiled || filed.FiledTo == nil || filed.FiledTo.Ref != "docs/"+string(doc.ID) ||
		!doc.Sensitive || doc.Category != "" || !slices.Equal(doc.Projects, []string{"sample-1"}) ||
		!slices.Equal(doc.Tags, []string{"design", "plan, draft"}) || !slices.Equal(filed.Tags, doc.Tags) {
		t.Fatalf("manual filing changed metadata: %+v %+v", filed, doc)
	}
	rows, err := store.List(ctx, testScope, Filter{Project: "sample-1", Statuses: []Status{StatusFiled}, UpdatedSince: testCurrentTime})
	if err != nil || len(rows) != 1 || rows[0].ID != row.ID {
		t.Fatalf("filed lookup: %+v %v", rows, err)
	}
	brief, err := service.Brief(ctx, testCurrentTime)
	if err != nil || brief.Sensitive != 1 || len(brief.Entries) != 0 {
		t.Fatalf("manual capture in brief: %+v %v", brief, err)
	}
	history := actionView(t, program, actionHistory, saved.State, map[string]string{"project": "sample-1"})
	detail := actionView(t, program, actionDetail, history.State, map[string]string{"id": string(row.ID)})
	for _, view := range []*wire.View{history, detail} {
		if !strings.Contains(mustMarshalView(t, view), "projects/sample-1") {
			t.Fatal("owner project reference missing")
		}
	}
}

func TestCaptureMetadataOptOutWithoutTagsOrModel(t *testing.T) {
	kb := newMemoryKB()
	s, store := newRecordService(t, newMemoryRecordHub(), WithFiler(&kbFiler{kb: kb}))
	in := validCreate("manual-empty-001", "Example")
	in.AutoTag = boolPointer(false)
	if _, err := s.Create(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	runRound(t, s)
	row := storedCapture(t, store, in.ClientOperationID)
	doc := kb.only(t)
	if row.Status != StatusFiled || !row.Untagged() || !doc.Sensitive || doc.Tags != nil || doc.Category != "" {
		t.Fatalf("unclassified capture was not protected: %+v", doc)
	}
}

func TestCaptureMetadataDefaultAndExplicitSorting(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		model, kb := &scriptedModel{answer: plainAnswer}, newMemoryKB()
		s, store := newRecordService(t, newMemoryRecordHub(), WithClassifier(newModelClassifier(model)), WithFiler(&kbFiler{kb: kb}))
		in := validCreate("default-sort-001", "Example")
		if explicit {
			in.AutoTag = &explicit
			in.Tags = []string{"topic"}
			in.Project = strings.Repeat("a", 120)
		}
		if receipt, err := s.Create(t.Context(), in); err != nil || receipt.Status != StatusNew {
			t.Fatalf("save: %+v %v", receipt, err)
		}
		runRound(t, s)
		row, doc := storedCapture(t, store, in.ClientOperationID), kb.only(t)
		if model.count() != 1 || !row.Classification.Tagged || doc.Sensitive || doc.Title != "Buy oat milk" || !slices.Equal(doc.Tags, in.Tags) {
			t.Fatalf("default classification changed: %+v", doc)
		}
		if explicit {
			if !slices.Equal(doc.Projects, []string{in.Project}) {
				t.Fatal("project lost after sorting")
			}
		} else {
			raw, err := marshalRecordJSON(row)
			if err != nil || strings.Contains(string(raw), `"project"`) || strings.Contains(string(raw), `"tags"`) || strings.Contains(string(raw), `"auto_tag"`) || doc.Projects != nil {
				t.Fatal("legacy shape changed")
			}
		}
	}
}

func TestCaptureMetadataFilterBeforeLimit(t *testing.T) {
	ctx := t.Context()
	s, store := newRecordService(t, newMemoryRecordHub())
	var other CaptureID
	for i, project := range []string{"one", "two", "one", "two"} {
		in := validCreate("project-filter-"+itoa(i), "note-"+project)
		in.Project = project
		r, err := s.Create(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		other = r.ID
		if _, err := store.SaveClassification(ctx, testScope, r.ID, Classification{Tagged: true, Title: in.Text}, false, testCurrentTime); err != nil {
			t.Fatal(err)
		}
	}
	if page, err := s.History(ctx, "", 10); err != nil || len(page.Rows) != 4 {
		t.Fatal("unfiltered history changed")
	}
	first, err := s.HistoryForProject(ctx, "", 1, "one")
	if err != nil || len(first.Rows) != 1 || first.Rows[0].Project != "one" || first.Next == "" {
		t.Fatalf("first: %+v %v", first, err)
	}
	last, err := s.HistoryForProject(ctx, first.Next, 1, "one")
	if err != nil || len(last.Rows) != 1 || last.Rows[0].Project != "one" || last.Rows[0].ID == first.Rows[0].ID || last.Next != "" {
		t.Fatalf("last: %+v %v", last, err)
	}
	rows, err := store.List(ctx, testScope, Filter{Project: "one", Statuses: ActiveStatuses(), Limit: 1})
	if err != nil || len(rows) != 1 || rows[0].ID != first.Rows[0].ID {
		t.Fatalf("list: %+v %v", rows, err)
	}
	program := programWithService(s)
	history := actionView(t, program, actionHistory, "", map[string]string{"project": "one"})
	detail := actionView(t, program, actionDetail, history.State, map[string]string{"id": string(other)})
	for _, view := range []*wire.View{history, detail} {
		if strings.Contains(mustMarshalView(t, view), "note-two") {
			t.Fatal("unrelated project in result")
		}
	}
}

func TestCaptureMetadataRejectsInvalidProject(t *testing.T) {
	ctx := t.Context()
	s, store := newRecordService(t, newMemoryRecordHub())
	kb := newMemoryKB()
	filer := &kbFiler{kb: kb}
	for _, project := range []string{"..", "../p", "a..b", "a/b", `a\b`, "p%2f", "a:b", "-a", "a.", " a", "a ", "a\n", "a\x00", "\xff", "\u00a0project", "project\u3000", strings.Repeat("a", 121), strings.Repeat("\u9879", 41)} {
		in := validCreate("invalid-project-001", "Example")
		in.Project = project
		_, saveErr := s.Create(ctx, in)
		_, listErr := store.List(ctx, testScope, Filter{Project: project})
		_, historyErr := s.HistoryForProject(ctx, "", 1, project)
		_, activeErr := s.activeForProject(ctx, project)
		_, fileErr := filer.File(ctx, Capture{Project: project})
		for _, err := range []error{saveErr, listErr, historyErr, activeErr, fileErr} {
			if !errors.Is(err, ErrInvalidCapture) {
				t.Fatalf("accepted %q: %v", project, err)
			}
		}
	}
	if kb.count() != 0 {
		t.Fatal("invalid project reached the writer")
	}
}

func TestCaptureMetadataUnicodeProjectRoundTrip(t *testing.T) {
	cases := []struct {
		name    string
		project string
	}{
		{name: "han", project: "\u968f\u624b\u8bb0"},
		{name: "kana", project: "\u30d7\u30ed\u30b8\u30a7\u30af\u30c8-a"},
		{name: "accented", project: "pro\u00e9jet"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			kb := newMemoryKB()
			s, store := newRecordService(t, newMemoryRecordHub())
			in := validCreate("unicode-project-001", "Example")
			in.Project = tc.project
			in.Tags = []string{"z", "a", "z", "design", "a"}
			if _, err := s.Create(ctx, in); err != nil {
				t.Fatal(err)
			}
			row := storedCapture(t, store, in.ClientOperationID)
			wantTags := []string{"z", "a", "design"}
			if row.Project != tc.project || !slices.Equal(row.Tags, wantTags) {
				t.Fatalf("stored metadata did not round-trip: %+v", row)
			}
			if rows, err := store.List(ctx, testScope, Filter{Project: tc.project, Limit: 5}); err != nil || len(rows) != 1 {
				t.Fatalf("project list: %+v %v", rows, err)
			}
			if page, err := s.HistoryForProject(ctx, "", 5, tc.project); err != nil || len(page.Rows) != 1 {
				t.Fatalf("project history: %+v %v", page, err)
			}
			if _, err := s.activeForProject(ctx, tc.project); err != nil {
				t.Fatalf("active project filter: %v", err)
			}
			filer := &kbFiler{kb: kb}
			if _, err := filer.File(ctx, row); err != nil {
				t.Fatal(err)
			}
			doc := kb.only(t)
			if !slices.Equal(doc.Projects, []string{tc.project}) || !slices.Equal(doc.Tags, wantTags) {
				t.Fatalf("writer metadata changed: %+v", doc)
			}

			program := programWithService(s)
			history := actionView(t, program, actionHistory, "", map[string]string{"project": tc.project})
			var state pageState
			if err := json.Unmarshal([]byte(history.State), &state); err != nil {
				t.Fatal(err)
			}
			if state.Project != tc.project {
				t.Fatalf("view state project = %q, want %q", state.Project, tc.project)
			}
			section, ok := findSection(history, "capture-history")
			if !ok || !strings.Contains(section.Title, tc.project) {
				t.Fatalf("history filter not echoed: %+v", section)
			}
			detail := actionView(t, program, actionDetail, history.State, map[string]string{
				"id": string(row.ID), "project": tc.project,
			})
			if !strings.Contains(mustMarshalView(t, detail), "projects/"+tc.project) {
				t.Fatal("unicode project missing from owner detail")
			}
		})
	}
}

func TestCaptureMetadataEmptyValuesNormalizeAsAbsent(t *testing.T) {
	ctx := t.Context()
	for _, tags := range [][]string{nil, {}} {
		s, store := newRecordService(t, newMemoryRecordHub())
		in := validCreate("empty-metadata-001", "Example")
		in.Project = ""
		in.Tags = tags
		in.AutoTag = boolPointer(false)
		if _, err := s.Create(ctx, in); err != nil {
			t.Fatal(err)
		}
		row := storedCapture(t, store, in.ClientOperationID)
		if row.Project != "" || row.Tags != nil {
			t.Fatalf("empty metadata was not canonicalized: %+v", row)
		}
		raw, err := marshalRecordJSON(row)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), `"project"`) || strings.Contains(string(raw), `"tags"`) {
			t.Fatalf("empty metadata changed the legacy record shape: %s", raw)
		}
	}

	s, store := newRecordService(t, newMemoryRecordHub())
	program := programWithService(s)
	initial := renderPage(t, program, InboxPage, "en", "")
	saved := actionView(t, program, actionSave, initial.State, map[string]string{
		"note": "Example", "project": "", "tags": "[]", "auto_tag": "false",
	})
	var initialState pageState
	if err := json.Unmarshal([]byte(initial.State), &initialState); err != nil {
		t.Fatal(err)
	}
	row := storedCapture(t, store, initialState.Operation)
	if row.Project != "" || row.Tags != nil || row.Status != StatusSorted {
		t.Fatalf("explicit empty UI values: %+v", row)
	}
	history := actionView(t, program, actionHistory, saved.State, map[string]string{"project": ""})
	var state pageState
	if err := json.Unmarshal([]byte(history.State), &state); err != nil {
		t.Fatal(err)
	}
	if state.Project != "" {
		t.Fatalf("empty project filter = %q", state.Project)
	}

	for _, raw := range []string{
		`{"id":"sample","project":""}`,
		`{"id":"sample","tags":[]}`,
		`{"id":"sample","tags":["a","a"]}`,
	} {
		if !validMetadataJSON([]byte(raw)) {
			t.Fatalf("canonical empty or duplicate metadata rejected: %s", raw)
		}
	}
}

func TestCaptureMetadataStrictJSON(t *testing.T) {
	s, store := newRecordService(t, newMemoryRecordHub())
	p := newPage(s)
	for _, field := range []string{
		`"project":null`,
		`"project":"a","project":"b"`,
		`"project":"a","Project":"b"`,
		`"Project":"a"`,
		`"project":"../x"`,
		`"auto_tag":null`,
		`"auto_tag":"true"`,
		`"auto_tag":true,"auto_tag":false`,
		`"tags":null`,
		`"tags":[null]`,
		`"tag\u017f":[]`,
		`"tags":["\uD800"]`,
		`"tags":[],"tags":[]`,
		`"tags":[]}{}`} {
		raw := `{"id":"sample",` + field + `}`
		if _, err := decodeCapture(wire.StorageRecord{DataB64: base64.StdEncoding.EncodeToString([]byte(raw))}); err == nil {
			t.Fatalf("accepted record %s", raw)
		}
		if _, _, err := p.state(raw); err == nil {
			t.Fatalf("accepted state %s", raw)
		}
	}
	for _, values := range []map[string]string{
		{"project": "../other"},
		{"Project": "x"},
		{"auto_tag": "False"},
		{"auto_tag": "null"},
		{"tags": "null"},
		{"tags": "[null]"},
		{"tags": `["\ud800"]`},
		{"tags": `["a"] []`},
		{"tags": `["a\n"]`},
		{"tags": `[""]`},
		{"tags": `["` + strings.Repeat("x", 65) + `"]`},
		{"tags": `[` + strings.Repeat(`"x",`, 32) + `"x"]`},
	} {
		values["note"] = "Example"
		res, err := p.actionInbox(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Action: actionSave, Values: values}})
		if err == nil && res.Toast != "" {
			t.Fatalf("acknowledged %v", values)
		}
	}
	if rows, err := store.List(t.Context(), testScope, Filter{}); err != nil || len(rows) > 0 {
		t.Fatalf("invalid saves committed: %+v %v", rows, err)
	}
}
