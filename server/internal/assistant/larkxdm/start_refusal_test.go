package larkxdm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// told is what the channel's extension is answered: the first *rpc.Error of err, as a connection sends it.
func told(t *testing.T, err error) rpc.Error {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("%v is no coded answer", err)
	}
	return *re
}

// Each refusal of a visitor's start is answered as a text for the visitor, in the language they wrote in, that says
// nothing of the owner's computers, launchers or sessions; the owner's log and audit keep what it was.
func TestARefusedStartIsToldInTheVisitorsLanguage(t *testing.T) {
	const private = "studio-mac /Users/owner/work my-launcher 9e1a2b3c-4d5e-4f6a-8b9c-0d1e2f3a4b5c"
	questions := map[i18n.Lang]string{i18n.En: "How is it going?", i18n.ZhHans: "进展如何？", i18n.Ja: "進み具合はどうですか？"}
	for _, c := range []struct {
		err error
		key string
	}{
		{&rpc.Error{Code: proto.CodeNodeOutdated, Message: private}, "_outdated"},
		{refusedAs(codeVisitorUnsupported, private), "_launcher"},
		{&rpc.Error{Code: proto.CodeLauncherIncompatible, Message: private}, "_launcher"},
		{i18n.Err("assistant-start.launcher_no_substitute", i18n.Args{"launcher": "my-launcher", "machine": "studio-mac"}), "_launcher"},
		{refusedAs(ErrOwnershipUnavailable.Code, private), "_records"},
		{rpc.NotSent(ErrOwnershipUnavailable), "_records"},
		{RecordsUnavailable(errors.New(private)), "_records"},
		{refused(private), ""},
		{fmt.Errorf("start: %w", &rpc.Error{Code: "visitor_session_mismatch", Message: private}), ""},
	} {
		for lang, question := range questions {
			h := &testHost{store: &testStore{}, startErr: c.err}
			s := &Service{}
			s.Bind(h)
			turn := basePhase1Turn()
			turn.FullSession, turn.Question = true, question
			err := s.Start(t.Context(), turn)
			answer := told(t, err)
			want := i18n.T(lang, "assistant-feishu.larkx_dm_start_refused"+c.key)
			if answer.Code != assistantwire.CodeGuestStartRefused || answer.Message != want || answer.Data != nil || strings.Contains(want, "assistant-feishu") {
				t.Errorf("%v in %s is told as %+v, want %q", c.err, lang, answer, want)
			}
			if !errors.Is(err, c.err) || !slices.ContainsFunc(h.audits, func(a string) bool { return strings.Contains(a, "failed") }) {
				t.Errorf("%v: the cause is lost to the owner: %v, audits %v", c.err, err, h.audits)
			}
		}
	}
}

// What is no refusal, and a shadow turn's refusal, is not told: the visitor is shown nothing of either.
func TestOtherFailuresAreNotTold(t *testing.T) {
	for _, c := range []struct {
		mode string
		err  error
	}{{"auto", errors.New("studio-mac went away")}, {"auto", &rpc.Error{Code: "timeout", Message: "studio-mac"}}, {"shadow", ErrNodeNeedsVisitorUpdate}} {
		s := &Service{}
		s.Bind(&testHost{store: &testStore{}, startErr: c.err})
		turn := basePhase1Turn()
		turn.FullSession, turn.Mode = true, c.mode
		if err := s.Start(t.Context(), turn); err != c.err {
			t.Errorf("%s %v came back as %v", c.mode, c.err, err)
		}
	}
}

// What KeepStart refuses is told apart: a launcher that cannot hold a visitor's session, and records that cannot be read.
func TestKeepStartsRefusalsAreToldApart(t *testing.T) {
	h := &testHost{store: &testStore{}}
	s := &Service{}
	s.Bind(h)
	known := func(string) (bool, error) { return false, nil }
	for _, c := range []struct {
		name, root, launcher, agent string
		ownID                       bool
		before                      error
		key                         string
	}{
		{"a launcher that picks its own id", "full", "opencode", "opencode", true, nil, "_launcher"},
		{"Pi with no route", "full", "pi", "", true, nil, "_launcher"},
		{"a tree that cannot be told", Unsure, "claude", "claude", false, nil, "_records"},
		{"sessions that cannot be listed", "full", "claude", "claude", false, errors.New("no list"), "_records"},
	} {
		_, _, err := s.KeepStart(t.Context(), c.root, "", "studio-mac", assistantwire.DeviceAssistantSend, map[string]any{"launcher": c.launcher, "text": "hi"},
			func(context.Context, string, string) (string, string, bool) { return c.agent, "", c.ownID },
			func(context.Context, string) (func(string) (bool, error), error) { return known, c.before })
		if err == nil {
			t.Errorf("%s was not refused", c.name)
			continue
		}
		if got := startRefusalKey(told(t, err).Code); got != "assistant-feishu.larkx_dm_start_refused"+c.key {
			t.Errorf("%s is told as %q (%v)", c.name, got, err)
		}
	}
}

// A visitor's book that cannot be read, or not saved, is told too, before any computer is asked.
func TestRecordsThatCannotBeKeptAreTold(t *testing.T) {
	store := &flakyStore{testStore: &testStore{}, down: true}
	h := storeHost{stopHost{&testHost{store: store.testStore}, &[]string{}}, store}
	s := &Service{newID: h.allocSessionID}
	s.Bind(h)
	turn := basePhase1Turn()
	turn.FullSession = true
	want := i18n.T(noticeLangFromQuestion(turn.Question, i18n.En), "assistant-feishu.larkx_dm_start_refused_records")
	if answer := told(t, s.Start(t.Context(), turn)); answer.Message != want || len(h.startReqs) != 0 {
		t.Errorf("a book that cannot be read: %+v, %d starts", answer, len(h.startReqs))
	}
	store.down, store.unsaved = false, true
	if answer := told(t, s.Start(t.Context(), turn)); answer.Message != want || len(h.startReqs) != 0 {
		t.Errorf("a book that cannot be saved: %+v, %d starts", answer, len(h.startReqs))
	}
	store.unsaved = false
	h.startReturnID = func(testStartCall) string { store.unsaved = true; return "codex-thread" }
	if raw, _ := json.Marshal(told(t, s.Start(t.Context(), turn))); !strings.Contains(string(raw), assistantwire.CodeGuestStartRefused) || strings.Contains(string(raw), "codex-thread") {
		t.Errorf("a session that could not be bound: %s", raw)
	}
}
