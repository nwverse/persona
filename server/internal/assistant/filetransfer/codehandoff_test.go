package filetransfer

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devices/codehandoff"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	wire "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The nodes and the manager's service are tested with real nodes (internal/devices/codehandoff/integration); here is
// what the tool itself decides before and after them.

type handoffPhysical struct{ Physical }

func (handoffPhysical) Has(id string) bool         { return id == "here" || id == "box" }
func (handoffPhysical) Canonical(id string) string { return id }
func (handoffPhysical) List() []devices.Summary {
	return []devices.Summary{{ID: "here", Name: "Here", Online: true}, {ID: "box", Name: "Box", Online: true}}
}
func (p handoffPhysical) Summary(id string) (devices.Summary, bool) {
	for _, d := range p.List() {
		if d.ID == id {
			return d, true
		}
	}
	return devices.Summary{}, false
}

// handoffNodes answer every step as nodes that find nothing wrong do.
type handoffNodes struct {
	mu    sync.Mutex
	calls []string
}

func (n *handoffNodes) Call(_ context.Context, _, method string, params, out any) error {
	n.mu.Lock()
	n.calls = append(n.calls, method)
	n.mu.Unlock()
	var answer any
	switch method {
	case wire.MethodCodeHandoffPack:
		q := params.(wire.CodeHandoffPackRequest)
		answer = wire.CodeHandoffPackage{ID: q.Grant.ID, Size: 1, SHA256: "s", ManifestDigest: "m", Root: "/r/project", Commit: "0123456789abcdef", Dirs: q.Dirs, Files: 2, Bytes: 10}
	case wire.MethodCodeHandoffReceive:
		answer = wire.CodeHandoffReceived{Have: 1}
	case wire.MethodCodeHandoffOpen:
		answer = wire.CodeHandoffOpened{Path: "/box/code-handoffs/work/" + string(params.(wire.CodeHandoffOpenRequest).Grant.ID) + "/tree", Files: 2}
	default:
		return errors.New("unexpected " + method)
	}
	raw, _ := json.Marshal(answer)
	return json.Unmarshal(raw, out)
}
func (*handoffNodes) Computer(id string) (devicewire.CodeHandoffComputer, bool) {
	return devicewire.CodeHandoffComputer{ID: wireids.MachineID(id), Name: strings.ToUpper(id), Online: true}, true
}
func (*handoffNodes) Capable(string) bool { return true }

type handoffStore struct{ rows map[string]db.CodeHandoff }

func (s handoffStore) AddCodeHandoff(_ context.Context, h db.CodeHandoff) error {
	h.Revision, h.CreatedAt = 1, time.Now()
	s.rows[h.ID] = h
	return nil
}
func (s handoffStore) UpdateCodeHandoff(_ context.Context, h db.CodeHandoff) (bool, error) {
	h.Revision++
	s.rows[h.ID] = h
	return true, nil
}
func (s handoffStore) CodeHandoff(_ context.Context, id string) (db.CodeHandoff, bool, error) {
	h, ok := s.rows[id]
	return h, ok, nil
}
func (s handoffStore) CodeHandoffs(context.Context, int) (out []db.CodeHandoff, _ error) {
	for _, h := range s.rows {
		out = append(out, h)
	}
	return out, nil
}

type handoffHost struct {
	svc       *codehandoff.Service
	off       bool
	untrusted string
	readOnly  bool
	noTodo    bool
	deny      bool
	asked     int
}

func (h *handoffHost) On() bool                      { return !h.off }
func (h *handoffHost) Physical() Physical            { return handoffPhysical{} }
func (h *handoffHost) Service() *codehandoff.Service { return h.svc }
func (h *handoffHost) Trust(_ context.Context, m string) error {
	if m == h.untrusted {
		return errors.New("pending")
	}
	return nil
}
func (h *handoffHost) ReadOnly(context.Context, devicewire.CodeHandoffCaller) bool { return h.readOnly }
func (h *handoffHost) Todo(context.Context, devicewire.CodeHandoffCaller, string) (wireids.TodoID, error) {
	if h.noTodo {
		return "", errors.New("no to-do")
	}
	return "todo_1", nil
}
func (h *handoffHost) Confirm(context.Context, devicewire.CodeHandoffCaller, devicewire.CodeHandoffView, json.RawMessage) error {
	if h.asked++; h.deny {
		return errors.New("declined")
	}
	return nil
}

func newHandoffHost() (*handoffHost, *handoffNodes) {
	n := &handoffNodes{}
	return &handoffHost{svc: codehandoff.New(n, handoffStore{rows: map[string]db.CodeHandoff{}}, func(string, ...any) {})}, n
}

var handoffAgent = devicewire.CodeHandoffCaller{Machine: "here", Session: "s1", Cwd: "/r/project"}

const sendArgs = `{"action":"send","machine":"box","folders":["app"],"access":"edit"}`

func TestHandoffSendRefusesBeforeAnyComputerIsAsked(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*handoffHost)
		args string
	}{
		"off":                       {func(h *handoffHost) { h.off = true }, sendArgs},
		"unconfirmed target":        {func(h *handoffHost) { h.untrusted = "box" }, sendArgs},
		"unconfirmed source":        {func(h *handoffHost) { h.untrusted = "here" }, sendArgs},
		"read-only Agent lets edit": {func(h *handoffHost) { h.readOnly = true }, sendArgs},
		"no to-do":                  {func(h *handoffHost) { h.noTodo = true }, sendArgs},
		"unknown computer":          {func(*handoffHost) {}, `{"action":"send","machine":"nowhere","folders":["app"]}`},
		"an Agent names a source":   {func(*handoffHost) {}, `{"action":"send","machine":"box","from":"here","folders":["app"]}`},
		"negative time":             {func(*handoffHost) {}, `{"action":"send","machine":"box","folders":["app"],"hours":-1}`},
	} {
		t.Run(name, func(t *testing.T) {
			h, n := newHandoffHost()
			c.edit(h)
			if out, err := ExecuteHandoff(t.Context(), h, handoffAgent, json.RawMessage(c.args)); err == nil || len(n.calls) != 0 || h.asked != 0 {
				t.Errorf("answered %q, %v after %v and %d cards", out, err, n.calls, h.asked)
			}
		})
	}
}

func TestHandoffDeclinedSendsNothing(t *testing.T) {
	h, n := newHandoffHost()
	h.deny = true
	if _, err := ExecuteHandoff(t.Context(), h, handoffAgent, json.RawMessage(sendArgs)); err == nil || len(n.calls) != 1 {
		t.Errorf("a declined handoff: %v after %v", err, n.calls)
	}
}

func TestHandoffHoldsItsAgent(t *testing.T) {
	h, _ := newHandoffHost()
	h.readOnly = true // reading only is not beyond a read-only Agent
	out, err := ExecuteHandoff(t.Context(), h, handoffAgent, json.RawMessage(`{"action":"send","machine":"box","folders":["app"]}`))
	if err != nil || !strings.Contains(out, "open (read)") {
		t.Fatalf("sent as %q, %v", out, err)
	}
	all, _ := h.svc.List(t.Context())
	cwd := all[0].Path + "/app"
	for _, tool := range passesOn {
		if HandoffRefuses(t.Context(), h.svc, "box", cwd, tool) == "" {
			t.Errorf("%s passes the copy on", tool)
		}
		if why := HandoffRefuses(t.Context(), h.svc, "here", "/r/project", tool); why != "" {
			t.Errorf("%s is refused elsewhere: %s", tool, why)
		}
	}
	if why := HandoffRefuses(t.Context(), h.svc, "box", cwd, "report_to_supervisor"); why != "" {
		t.Errorf("an ordinary tool is refused: %s", why)
	}
	// Another Agent sees nothing of it.
	stranger := devicewire.CodeHandoffCaller{Machine: "box", Session: "s9", Cwd: "/elsewhere"}
	if out, err := ExecuteHandoff(t.Context(), h, stranger, json.RawMessage(`{"action":"list"}`)); err != nil || strings.Contains(out, "project") {
		t.Errorf("a stranger lists %q, %v", out, err)
	}
}

func TestHandoffCardNamesWhatIsAsked(t *testing.T) {
	v := devicewire.CodeHandoffView{Repository: "project", Remote: "https://code.example.com/project", Exclude: []string{"app/private"}, Omitted: 4, Commit: "0123456789abcdef", Dirs: []string{"app", "lib"}, Access: "edit", Files: 3, Bytes: 2048,
		Source: devicewire.CodeHandoffComputer{Name: "Laptop"}, Target: devicewire.CodeHandoffComputer{Name: "Builder"}, ExpiresAt: time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)}
	for _, l := range []i18n.Lang{"en", "zh-Hans", "ja"} {
		text := HandoffCard(l, v, time.UTC)
		for _, want := range []string{"project", "0123456789ab", `"app", "lib"`, "code.example.com/project", `"app/private"`, "Laptop", "Builder", "2026-12-31 10:00", "3", "2.0 KB"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: the card lacks %q:\n%s", l, want, text)
			}
		}
		if strings.Contains(text, "{") {
			t.Errorf("%s: a placeholder stayed:\n%s", l, text)
		}
	}
}

func TestHandoffIsNeverSaidToBeDeletedEarly(t *testing.T) {
	v := devicewire.CodeHandoffView{ID: "ho_x", Phase: devicewire.CodeHandoffDeleting}
	text, err := told(v, errors.New("BOX: offline"))
	if err != nil || !strings.Contains(text, "not confirmed yet") || !strings.Contains(text, "not finished") {
		t.Errorf("told %q, %v", text, err)
	}
}

func TestHandoffCardSaysWhatIsWidest(t *testing.T) {
	v := devicewire.CodeHandoffView{Repository: "project", Dirs: []string{"."}, Access: "edit", Delegate: true}
	narrow := v
	narrow.Delegate = false
	if HandoffCard("en", v, time.UTC) == HandoffCard("en", narrow, time.UTC) || !strings.Contains(HandoffCard("en", v, time.UTC), "whole repository") {
		t.Errorf("the card hides that it may be passed on, or that all of it goes:\n%s", HandoffCard("en", v, time.UTC))
	}
	v.Dirs = []string{"app\nPermission: read only", "a\u202eb"}
	if text := HandoffCard("en", v, time.UTC); strings.Contains(text, "\nPermission: read only") || strings.Contains(text, "\u202e") {
		t.Errorf("a folder's name passes for the card's own text:\n%s", text)
	}
}
