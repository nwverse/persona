package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/proto"
)

// testPassword is a made-up password; the tests check it never shows up where it must not.
const testPassword = "hunter2-SECRET-xyz"

// secretArgs is a secret_run call on the computer "Mac mini" (id mac).
const secretArgs = `{"machine":"Mac mini","purpose":"Install the launch daemon for the backup job",` +
	`"commands":["sudo -S -k -p '' launchctl bootstrap system /Library/LaunchDaemons/com.example.backup.plist","echo done && true"]}`

type fakeDevices struct {
	ports.Devices
	base *platformtest.FakeBase
}

func (f fakeDevices) Has(id string) bool {
	_, ok := f.base.Device(context.Background(), id)
	return ok
}

func (f fakeDevices) Summary(id string) (devices.Summary, bool) {
	d, ok := f.base.Device(context.Background(), id)
	if !ok {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: d.ID, Name: d.Name}, true
}

type failingGuestStore struct {
	err error
}

func (s failingGuestStore) Setting(context.Context, string, any) (bool, error) { return false, s.err }
func (s failingGuestStore) PutSetting(context.Context, string, any) error      { return s.err }

func newGuestPort(t *testing.T, st meetingsessionapp.SettingsStore) *meetingbook.Port {
	t.Helper()
	svc := meetingbook.New(meetingbook.NewDeps(st, time.Now, func(m string) string { return m }, func(a, b string) bool { return a == b }, func(error) {}))
	p := meetingbook.NewPort(func() *meetingsessionapp.Service { return svc }, nil)
	return &p
}

// fakeHost is the secret cards' Host in their tests: the platform's fake base, whose devices are the assistant's
// computer "server" and the target "mac" and whose calls reach a node on mac that answers secret.run, and the answers
// the cards ask of the rest of the assistant. Each card it is asked to put up is kept and answered with answer.
type fakeHost struct {
	*platformtest.FakeBase
	ownerWait, handoffWait, runWait time.Duration
	refs                            models.LauncherSecrets
	devs                            ports.Devices
	guests                          *meetingbook.Port

	mu       sync.Mutex
	answer   proto.Resolution // how each card is answered (newFakeHost: declined)
	approver string           // the vouched device that claimed a hand-off card; "" for none
	checkErr error            // what the node answers a check; nil: it can run
	cards    []proto.Interaction
	checks   int
	runs     []proto.SecretRunParams
	typed    []string // each run's password as the node got it
}

var _ Host = (*fakeHost)(nil)

func newFakeHost(t *testing.T) *fakeHost {
	base := platformtest.NewBase(t)
	h := &fakeHost{
		FakeBase:    base,
		ownerWait:   5 * time.Hour,
		handoffWait: 3 * time.Minute,
		runWait:     7 * time.Minute,
		devs:        fakeDevices{base: base},
		guests:      newGuestPort(t, &platformtest.MemStore{}),
	}
	no := false
	h.answer = proto.Resolution{Allow: &no}
	h.SetDevices(assistantwire.Device{ID: "server", Name: "Server", Online: true},
		assistantwire.Device{ID: "mac", Name: "Mac mini", Online: true})
	h.HandleCalls(func(_ context.Context, target, method string, params any) (any, error) {
		p, _ := params.(proto.SecretRunParams)
		if target != "mac" || method != proto.MethodSecretRun {
			t.Errorf("call %s %s, want secret.run on mac", target, method)
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if p.Check {
			h.checks++
			return map[string]bool{"ok": h.checkErr == nil}, h.checkErr
		}
		h.runs = append(h.runs, p)
		h.typed = append(h.typed, string(p.Password))
		results := make([]proto.SecretRunResult, len(p.Commands))
		for i, c := range p.Commands {
			results[i] = proto.SecretRunResult{Command: c, Output: "ok"}
		}
		return proto.SecretRunAnswer{Results: results}, nil
	})
	return h
}

func (h *fakeHost) collaborators() Option {
	return WithCollaborators(
		func() ports.Devices { return h.devs },
		func() models.LauncherSecrets { return h.refs },
		func() *meetingbook.Port { return h.guests },
		func() time.Duration { return h.ownerWait },
		func() time.Duration { return h.handoffWait },
		func() time.Duration { return h.runWait },
	)
}

// secrets is the component on h, made as the root makes it: on each use, with the approvals the caller keeps.
func (h *fakeHost) secrets(book *Approvals) *Component { return New(h, book, h.collaborators()) }

// run calls secret_run with args from the assistant's conversation and reads its outcome.
func (h *fakeHost) run(t *testing.T, args string) (secretRunOutcome, string) {
	t.Helper()
	text, err := h.secrets(&Approvals{}).Run(t.Context(), "server", "s1", json.RawMessage(args))
	if err != nil {
		t.Fatalf("secret_run: %v", err)
	}
	var out secretRunOutcome
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("outcome %q: %v", text, err)
	}
	return out, text
}

// seen is what the cards did through h: the cards put up, the node's checks and its runs.
func (h *fakeHost) seen() ([]proto.Interaction, int, []proto.SecretRunParams) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]proto.Interaction(nil), h.cards...), h.checks, append([]proto.SecretRunParams(nil), h.runs...)
}

func (h *fakeHost) AskSecretForm(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cards = append(h.cards, ix)
	return h.answer, nil
}

func (h *fakeHost) HandoffApprover(string) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.approver, h.approver != ""
}

func (h *fakeHost) VerifySession(ctx context.Context, machine, sid string, _ bool) (proto.Session, bool, bool, error) {
	row, ok := h.Session(ctx, machine, sid)
	return row, ok, !ok, nil
}

func (h *fakeHost) AssistantCaller(context.Context, string, string) bool { return false }

// The password card goes up through the Host with the Host's waits, and the commands run on the target's node with
// the password the user typed, which the outcome never holds.
func TestRunPutsTheCardOnTheHostAndRunsOnItsNode(t *testing.T) {
	h := newFakeHost(t)
	yes := true
	h.answer = proto.Resolution{Allow: &yes, Values: map[string]string{secretRunField: testPassword}}
	out, text := h.run(t, secretArgs)
	cards, checks, runs := h.seen()
	if len(cards) != 1 || checks != 1 || len(runs) != 1 {
		t.Fatalf("%d cards, %d checks, %d runs; want one each", len(cards), checks, len(runs))
	}
	ix := cards[0]
	if ix.ToolName != proto.SecretRunTool || ix.ExpiresAt.Sub(ix.CreatedAt) != h.ownerWait ||
		ix.SeenTTLSeconds != int(h.runWait.Seconds()) {
		t.Fatalf("card %s lives %v unseen and %ds seen, want %v and %v", ix.ToolName, ix.ExpiresAt.Sub(ix.CreatedAt),
			ix.SeenTTLSeconds, h.ownerWait, h.runWait)
	}
	h.mu.Lock()
	typed := h.typed[0]
	h.mu.Unlock()
	if typed != testPassword || len(runs[0].Commands) != 2 || runs[0].Commands[1] != "echo done && true" {
		t.Fatalf("run %+v with %q: want the two commands and the password the user typed", runs[0], typed)
	}
	if strings.Trim(string(runs[0].Password), "\x00") != "" {
		t.Fatal("the password handed to the node was not zeroed once the run was over")
	}
	if out.Status != secretRan || strings.Contains(text, testPassword) {
		t.Fatalf("outcome %s", text)
	}
}

// storageFake is the provider extensions' values as the 1Password store reaches them: an op provider that describes,
// prepares and commits a write, keeping the phases it was asked.
type storageFake struct {
	models.LauncherSecrets
	mu     sync.Mutex
	phases []string
	err    error // the provider's failure, from the first phase
}

func (f *storageFake) SecretProviderOf(string) (extension.SecretProvider, bool) {
	return extension.SecretProvider{Extension: "onepassword", Name: "1Password"}, true
}

func (f *storageFake) StoreSecret(_ context.Context, _ extension.SecretProvider, in wire.SecretStoreParams, _ string) (wire.SecretStoreResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.phases = append(f.phases, in.Phase)
	if f.err != nil {
		return wire.SecretStoreResult{}, f.err
	}
	out := wire.SecretStoreResult{Target: in.Target, VaultName: "Dev"}
	switch in.Phase {
	case "prepare":
		out.Key, out.KeyID = "recipient-key", "single-use"
	case "commit":
		out.References = map[string]string{"credential": "op://vault/item/credential"}
	}
	return out, nil
}

// The approved write is kept in the approvals the caller hands New, not in the component, which the root makes on
// each use: a commit on another component over the same approvals finds it, once, and only from the session that
// asked.
func TestApprovalsOutliveTheComponent(t *testing.T) {
	h := newFakeHost(t)
	h.SetHello(assistantwire.Hello{SecretHandoffGate: true})
	h.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "writer", Title: "Write test"},
		proto.Session{MachineID: "mac", SessionID: "other", Title: "Another"})
	h.refs = &storageFake{}
	yes := true
	h.answer, h.approver = proto.Resolution{Allow: &yes}, "phone"
	target := wire.SecretStoreTarget{Operation: "create", Vault: "Dev", Title: "Test item", Category: "API_CREDENTIAL",
		Fields: []wire.SecretStoreField{{Name: "credential", Type: "CONCEALED"}}}
	prepare, _ := json.Marshal(storeToolArgs{Phase: "prepare", Target: target})
	commit, _ := json.Marshal(storeToolArgs{Phase: "commit", Target: target, KeyID: "single-use", Sealed: "encrypted"})
	var book Approvals
	if res := h.secrets(&book).Store(t.Context(), "mac", "writer", prepare, false); res.IsError {
		t.Fatalf("prepare: %+v", res)
	}
	if res := h.secrets(&book).Store(t.Context(), "mac", "other", commit, false); !res.IsError {
		t.Fatalf("another session committed the write: %+v", res)
	}
	if res := h.secrets(&book).Store(t.Context(), "mac", "writer", commit, false); res.IsError ||
		!strings.Contains(res.Content[0].Text, "op://vault/item/credential") {
		t.Fatalf("commit: %+v", res)
	}
	if res := h.secrets(&book).Store(t.Context(), "mac", "writer", commit, false); !res.IsError {
		t.Fatalf("the write was committed twice: %+v", res)
	}
	if cards, _, _ := h.seen(); len(cards) != 1 || cards[0].ToolName != proto.SecretHandoffTool ||
		cards[0].SeenTTLSeconds != int(h.handoffWait.Seconds()) || cards[0].ExpiresAt.Sub(cards[0].CreatedAt) != h.ownerWait {
		t.Fatalf("cards %+v: want one hand-off card with the Host's waits", cards)
	}
}

// An approval on the hand-off card that no device the hub vouched for claimed (the Host's HandoffApprover answers
// none) writes nothing: the provider only described the target, and the tool answers declined.
func TestStoreWritesNothingWithoutAVouchedApprover(t *testing.T) {
	h := newFakeHost(t)
	h.SetHello(assistantwire.Hello{SecretHandoffGate: true})
	h.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "writer", Title: "Write test"})
	f := &storageFake{}
	h.refs = f
	yes := true
	h.answer = proto.Resolution{Allow: &yes}
	prepare, _ := json.Marshal(storeToolArgs{Phase: "prepare", Target: wire.SecretStoreTarget{Operation: "create", Vault: "Dev",
		Title: "Test item", Category: "API_CREDENTIAL", Fields: []wire.SecretStoreField{{Name: "credential", Type: "CONCEALED"}}}})
	res := h.secrets(&Approvals{}).Store(t.Context(), "mac", "writer", prepare, false)
	f.mu.Lock()
	defer f.mu.Unlock()
	if !res.IsError || res.ErrorKind != proto.ToolErrorDeclined || len(f.phases) != 1 || f.phases[0] != "describe" {
		t.Fatalf("unvouched approval: %+v after the provider's %v; want declined after describe only", res, f.phases)
	}
}

// TestNilCollaboratorsFailClosed locks down construction with no options, a nil option, WithCollaborators(all nil),
// getters returning nil, non-positive card waits, and partial missing collaborators (missing devices, missing refs,
// missing guest book). Every unwired security boundary must fail closed without panicking or bypassing approval/guest
// checks, and dynamic card-wait getters must observe runtime updates.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()
	target := wire.SecretStoreTarget{
		Operation: "create",
		Vault:     "Dev",
		Title:     "Fail closed",
		Category:  "API_CREDENTIAL",
		Fields:    []wire.SecretStoreField{{Name: "credential", Type: "CONCEALED"}},
	}
	prepareRaw, _ := json.Marshal(storeToolArgs{Phase: "prepare", Target: target})

	newReadyHost := func(t *testing.T) (*fakeHost, *storageFake) {
		t.Helper()
		h := newFakeHost(t)
		h.SetHello(assistantwire.Hello{SecretHandoffGate: true})
		h.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "writer", Title: "Write test"})
		f := &storageFake{}
		h.refs = f
		yes := true
		h.answer, h.approver = proto.Resolution{Allow: &yes}, "phone"
		return h, f
	}

	variants := []struct {
		name  string
		build func(h *fakeHost) *Component
	}{
		{
			name:  "no options",
			build: func(h *fakeHost) *Component { return New(h, &Approvals{}) },
		},
		{
			name:  "nil option",
			build: func(h *fakeHost) *Component { return New(h, &Approvals{}, nil) },
		},
		{
			name: "all nil collaborators",
			build: func(h *fakeHost) *Component {
				return New(h, &Approvals{}, WithCollaborators(nil, nil, nil, nil, nil, nil))
			},
		},
		{
			name: "getters returning nil and non-positive waits",
			build: func(h *fakeHost) *Component {
				return New(h, &Approvals{}, WithCollaborators(
					func() ports.Devices { return nil },
					func() models.LauncherSecrets { return nil },
					func() *meetingbook.Port { return nil },
					func() time.Duration { return -time.Second },
					func() time.Duration { return 0 },
					func() time.Duration { return -time.Minute },
				))
			},
		},
	}

	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			h, provider := newReadyHost(t)
			c := tc.build(h)
			if c.knowsMachine("mac") {
				t.Fatal("knowsMachine(mac) = true with nil devices, want false")
			}
			if got := c.machineName("mac"); got != "mac" {
				t.Fatalf("machineName(mac) = %q with nil devices, want raw id", got)
			}
			if got := c.machineName(""); got != "" {
				t.Fatalf("machineName(\"\") = %q, want empty", got)
			}
			if c.refs() != nil {
				t.Fatal("refs() != nil with nil refs collaborator")
			}
			if guest, err := c.isGuestSession(ctx, "mac", "writer"); err == nil || guest {
				t.Fatalf("isGuestSession = (%v, %v), want (false, error)", guest, err)
			}
			if c.ownerCardMaxWait() != 0 || c.handoffCardWait() != 0 || c.runCardWait() != 0 {
				t.Fatalf("waits = (%v, %v, %v), want all zero", c.ownerCardMaxWait(), c.handoffCardWait(), c.runCardWait())
			}

			// Store must fail closed as unavailable before invoking the provider or putting up a card.
			res := c.Store(ctx, "mac", "writer", prepareRaw, false)
			if !res.IsError || res.ErrorKind != proto.ToolErrorUnavailable {
				t.Fatalf("Store = %+v, want ToolErrorUnavailable", res)
			}
			provider.mu.Lock()
			phases := append([]string(nil), provider.phases...)
			provider.mu.Unlock()
			if len(phases) != 0 {
				t.Fatalf("provider called despite nil collaborators: %v", phases)
			}

			// Run with zero waits must not panic and must produce an immediately-expired card with 0 SeenTTLSeconds.
			h.answer = proto.Resolution{Dismiss: true}
			text, err := c.Run(ctx, "server", "s1", json.RawMessage(secretArgs))
			if err != nil {
				t.Fatalf("Run with nil collaborators: %v", err)
			}
			var out secretRunOutcome
			if err := json.Unmarshal([]byte(text), &out); err != nil {
				t.Fatalf("unmarshal Run outcome: %v", err)
			}
			if out.Status != secretExpired {
				t.Fatalf("Run status with 0 waits = %q, want %q", out.Status, secretExpired)
			}
			cards, _, runs := h.seen()
			if len(cards) != 1 || cards[0].SeenTTLSeconds != 0 || !cards[0].ExpiresAt.Equal(cards[0].CreatedAt) || len(runs) != 0 {
				t.Fatalf("cards=%+v runs=%d; want one immediately expired card and zero runs", cards, len(runs))
			}
		})
	}

	t.Run("missing devices refuses secret_store even with valid refs and guest book", func(t *testing.T) {
		h, provider := newReadyHost(t)
		h.devs = nil
		res := h.secrets(&Approvals{}).Store(ctx, "mac", "writer", prepareRaw, false)
		if !res.IsError || res.ErrorKind != proto.ToolErrorUnavailable {
			t.Fatalf("Store without devices = %+v, want ToolErrorUnavailable", res)
		}
		provider.mu.Lock()
		defer provider.mu.Unlock()
		if len(provider.phases) != 0 {
			t.Fatalf("provider called without devices: %v", provider.phases)
		}
	})

	t.Run("missing refs refuses secret_store even with valid devices and guest book", func(t *testing.T) {
		h, _ := newReadyHost(t)
		h.refs = nil
		res := h.secrets(&Approvals{}).Store(ctx, "mac", "writer", prepareRaw, false)
		if !res.IsError || res.ErrorKind != proto.ToolErrorUnavailable {
			t.Fatalf("Store without refs = %+v, want ToolErrorUnavailable", res)
		}
	})

	t.Run("missing guest book refuses secret_store fail-closed before provider", func(t *testing.T) {
		h, provider := newReadyHost(t)
		h.guests = nil
		res := h.secrets(&Approvals{}).Store(ctx, "mac", "writer", prepareRaw, false)
		if !res.IsError || res.ErrorKind != proto.ToolErrorUnavailable || !strings.Contains(res.Content[0].Text, "guest status") {
			t.Fatalf("Store without guest book = %+v, want ToolErrorUnavailable mentioning guest status", res)
		}
		provider.mu.Lock()
		defer provider.mu.Unlock()
		if len(provider.phases) != 0 {
			t.Fatalf("provider called without guest book: %v", provider.phases)
		}
	})

	t.Run("zero owner wait refuses secret_store approval as expired", func(t *testing.T) {
		h, provider := newReadyHost(t)
		h.ownerWait = 0
		h.handoffWait = 0
		res := h.secrets(&Approvals{}).Store(ctx, "mac", "writer", prepareRaw, false)
		if !res.IsError || res.ErrorKind != proto.ToolErrorUnanswered {
			t.Fatalf("Store with zero owner wait = %+v, want ToolErrorUnanswered", res)
		}
		provider.mu.Lock()
		defer provider.mu.Unlock()
		if len(provider.phases) != 1 || provider.phases[0] != "describe" {
			t.Fatalf("provider phases = %v, want describe only (no prepare after expired card)", provider.phases)
		}
	})

	t.Run("dynamic wait getters reflect live updates", func(t *testing.T) {
		h, _ := newReadyHost(t)
		ownerW, handoffW, runW := 2*time.Hour, 4*time.Minute, 6*time.Minute
		c := New(h, &Approvals{}, WithCollaborators(
			func() ports.Devices { return h.devs },
			func() models.LauncherSecrets { return h.refs },
			func() *meetingbook.Port { return h.guests },
			func() time.Duration { return ownerW },
			func() time.Duration { return handoffW },
			func() time.Duration { return runW },
		))
		if c.ownerCardMaxWait() != 2*time.Hour || c.handoffCardWait() != 4*time.Minute || c.runCardWait() != 6*time.Minute {
			t.Fatalf("initial waits = (%v, %v, %v)", c.ownerCardMaxWait(), c.handoffCardWait(), c.runCardWait())
		}
		ownerW, handoffW, runW = 90*time.Millisecond, 30*time.Second, 45*time.Second
		if c.ownerCardMaxWait() != 90*time.Millisecond || c.handoffCardWait() != 30*time.Second || c.runCardWait() != 45*time.Second {
			t.Fatalf("updated waits = (%v, %v, %v)", c.ownerCardMaxWait(), c.handoffCardWait(), c.runCardWait())
		}
	})

	t.Run("guest book read error fails closed", func(t *testing.T) {
		h, provider := newReadyHost(t)
		h.guests = newGuestPort(t, failingGuestStore{err: errors.New("store read failed")})
		res := h.secrets(&Approvals{}).Store(ctx, "mac", "writer", prepareRaw, false)
		if !res.IsError || res.ErrorKind != proto.ToolErrorUnavailable {
			t.Fatalf("Store with failing guest store = %+v, want ToolErrorUnavailable", res)
		}
		provider.mu.Lock()
		defer provider.mu.Unlock()
		if len(provider.phases) != 0 {
			t.Fatalf("provider called with failing guest store: %v", provider.phases)
		}
	})
}
