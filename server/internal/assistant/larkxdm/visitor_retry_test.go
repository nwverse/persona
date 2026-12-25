package larkxdm

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// retryStarts are a visitor's starts on every launcher that can run one.
var retryStarts = []struct {
	name, method, launcher string
	ownID                  bool
}{
	{"an Agent on Claude Code", assistantwire.DeviceSessionStart, "claude", false},
	{"an Agent on Hermes", assistantwire.DeviceSessionStart, "hermes", false},
	{"an Agent on Kiro", assistantwire.DeviceSessionStart, "kiro", false},
	{"a conversation on Kiro", assistantwire.DeviceAssistantSend, "kiro", false},
	{"an Agent on Codex", assistantwire.DeviceSessionStart, "codex", false},
	{"a conversation on Codex", assistantwire.DeviceAssistantSend, "codex", false},
	{"an Agent on Antigravity", assistantwire.DeviceSessionStart, "agy", false},
	{"a conversation on Antigravity", assistantwire.DeviceAssistantSend, "agy", false},
	{"an Agent on Pi", assistantwire.DeviceSessionStart, "pi-web", true},
	{"a conversation on Pi", assistantwire.DeviceAssistantSend, "pi-web", true},
}

// retried is a manager that is asked to start c under the id "chosen" again and again.
type retried struct {
	s      *Service
	store  *flakyStore
	before func(context.Context, string) (func(string) (bool, error), error)
	p      map[string]any
	known  func(string) (bool, error)
	start  func(root string) error
}

func newRetried(t *testing.T, method, launcher string, ownID bool) *retried {
	r := &retried{s: &Service{}, store: &flakyStore{testStore: &testStore{}}, before: noSessions}
	r.s.Bind(storeHost{stopHost{&testHost{store: r.store.testStore}, &[]string{}}, r.store})
	r.start = func(root string) (err error) {
		key, _ := startIDField(method)
		r.p = map[string]any{"launcher": launcher, key: "chosen"}
		_, r.known, err = r.s.KeepStart(t.Context(), root, "", "box", method, r.p,
			func(context.Context, string, string) (string, string, bool) {
				return map[string]string{"pi-web": "pi"}[launcher] + map[bool]string{true: launcher}[launcher != "pi-web"], "", ownID
			}, r.before)
		return err
	}
	return r
}

// A start that was refused before its computer was asked can be made again under the same id once what refused it is over.
// An id the owner's start was given stays the owner's.
func TestAStartRefusedBeforeItIsSentCanBeMadeAgain(t *testing.T) {
	for _, c := range retryStarts {
		for name, fail := range map[string]func(r *retried, on bool){
			"the computer's sessions cannot be read": func(r *retried, on bool) {
				r.before = map[bool]func(context.Context, string) (func(string) (bool, error), error){false: noSessions,
					true: func(context.Context, string) (func(string) (bool, error), error) { return nil, errLost }}[on]
			},
			"an id cannot be looked up": func(r *retried, on bool) {
				r.before = map[bool]func(context.Context, string) (func(string) (bool, error), error){false: noSessions,
					true: func(context.Context, string) (func(string) (bool, error), error) {
						return func(string) (bool, error) { return false, errLost }, nil
					}}[on]
			},
			"the visitors' book cannot be read":    func(r *retried, on bool) { r.store.down = on },
			"the visitors' book cannot be written": func(r *retried, on bool) { r.store.unsaved = on },
		} {
			t.Run(c.name+"/"+name, func(t *testing.T) {
				r := newRetried(t, c.method, c.launcher, c.ownID)
				for range 2 {
					fail(r, true)
					if err := r.start("root"); err == nil {
						if c.launcher == "claude" {
							t.Skip("not refused for this") // it runs under the id it is given, whatever else is there
						}
						t.Fatal("started")
					}
				}
				fail(r, false)
				if err := r.start("root"); err != nil {
					t.Errorf("not started again: %v", err)
				}
				r = newRetried(t, c.method, c.launcher, c.ownID)
				if c.launcher == "claude" || c.launcher == "pi-web" {
					return // these name another session than the one the id is of, or take any
				}
				fail(r, true)
				if err := r.start("root"); err == nil {
					t.Fatal("started")
				}
				fail(r, false)
				if err := r.start(""); err != nil {
					t.Fatal(err)
				}
				if err := r.start("root"); err == nil {
					t.Error("started under the id of the owner's start")
				}
			})
		}
	}
}

// An id that the owner's start is given while a visitor's start under it is refused stays the owner's.
func TestAnIDTheOwnersStartTookMeanwhileStaysTheirs(t *testing.T) {
	r := newRetried(t, assistantwire.DeviceSessionStart, "codex", false)
	r.before = func(context.Context, string) (func(string) (bool, error), error) {
		if err := r.start(""); err != nil {
			t.Error(err)
		}
		return nil, errLost
	}
	if err := r.start("root"); err == nil {
		t.Fatal("started")
	}
	r.before = noSessions
	if err := r.start("root"); err == nil {
		t.Error("started under the id of the owner's start")
	}
}

// A start that is known to have reached no computer can be made again under the same id, by the visitor it was for alone.
// While one is on its way, or its outcome is not known, Codex, Antigravity and Pi are not asked again under it.
func TestAStartThatReachedNoComputerCanBeMadeAgain(t *testing.T) {
	for _, c := range retryStarts {
		t.Run(c.name, func(t *testing.T) {
			asksAgain := c.launcher == "claude" || c.launcher == "hermes" || c.launcher == "kiro" // the session under the id is the start's
			r := newRetried(t, c.method, c.launcher, c.ownID)
			answered := func(err error) {
				t.Helper()
				res, err := r.s.FirstMessage("box", c.method, r.p, nil, func() (json.RawMessage, error) { return nil, err })
				if _, err := r.s.KeepAnswer(t.Context(), "root", "box", c.method, r.p, res, err, r.known); err == nil {
					t.Fatal("an answer that is an error was taken")
				}
				r.s.EndStart("root", c.method, r.p)
			}
			if err := r.start("root"); err != nil {
				t.Fatal(err)
			}
			if err := r.start("root"); (err == nil) != asksAgain {
				t.Errorf("while the first is on its way: %v", err)
			}
			for range 2 {
				answered(rpc.NotSent(errors.New("the computer is away")))
				if err := r.start("another"); err == nil {
					t.Fatal("another visitor's start went on under the id")
				}
				if err := r.start("root"); err != nil {
					t.Fatalf("not made again after one that was not sent: %v", err)
				}
			}
			r.s.EndStart("root", c.method, r.p) // it was refused on the way to its computer
			if err := r.start("root"); err != nil {
				t.Fatalf("not made again after one that did not leave the manager: %v", err)
			}
			answered(&rpc.Error{Code: "start_outcome_unknown", Message: "lost"})
			if err := r.start("root"); (err == nil) != asksAgain {
				t.Errorf("after one whose outcome is not known: %v", err)
			}
		})
	}
}

// An answer says which session was made, so that id names no other start.
func TestAStartThatWasAnsweredIsNotMadeAgain(t *testing.T) {
	r := newRetried(t, assistantwire.DeviceSessionStart, "codex", false)
	if err := r.start("root"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.KeepAnswer(t.Context(), "root", "box", assistantwire.DeviceSessionStart, r.p, json.RawMessage(`{"session":{"session_id":"made"}}`), nil, r.known); err != nil {
		t.Fatal(err)
	}
	if err := r.start("root"); err == nil {
		t.Error("started again")
	}
}
