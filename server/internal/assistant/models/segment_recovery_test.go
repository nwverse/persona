package models

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// segmentHost has one switched conversation, "chat": its active segment runs in session "seg-2-sid".
type segmentHost struct {
	resetHost
	conv *db.LogicalConversation
	ran  string // the launcher the segment's session last ran on
}

func (h segmentHost) LogicalPickConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return h.conv, nil
}

func (h segmentHost) Session(_ context.Context, _, sid string) (proto.Session, bool) {
	return proto.Session{SessionID: sid, Assistant: true, Launcher: h.ran}, sid == "seg-2-sid"
}

// unreadStore fails every read of the managed launchers while unread is set.
type unreadStore struct {
	*platformtest.MemStore
	unread bool
}

func (s unreadStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if s.unread && key == LaunchersManagedKey {
		return false, errors.New("the managed launchers can't be read")
	}
	return s.MemStore.Setting(ctx, key, out)
}

// segmentLaunchers are the computer's launchers in these tests, by name: the agent each runs and its source.
var segmentLaunchers = map[string]proto.Launcher{
	"own":     {Name: "own", Agent: "claude", Source: "zshrc"},
	"same":    {Name: "same", Agent: "claude", Source: "zshrc"},
	"same2":   {Name: "same2", Agent: "claude", Source: "zshrc"},
	"other":   {Name: "other", Agent: "codex", Source: "zshrc"},
	"adapter": {Name: "adapter", Agent: "claude", Source: "adapter", Assistant: true, SupervisionPolicy: true}, // another process's transcript
}

// segmentCase is one send of the switched conversation, whose segment runs "own".
type segmentCase struct {
	listed      []string // what the computer lists
	hidden      []string
	managed     []string // Persona-managed launchers besides
	substitutes []string // the owner's recovery for own
	def, backup string   // the purpose's default and that one's backup
	follows     bool     // the conversation follows the default
	model       string   // the segment's pinned model
	asked       string   // the model this message names
	ran         string
	unread      bool // the managed launchers can't be read
}

func (tc segmentCase) component(t *testing.T) *Component {
	t.Helper()
	f := newFakeHub().withMachine()
	f.launcherList = []proto.Launcher{{Name: "claude"}}
	for _, n := range tc.listed {
		f.launcherList = append(f.launcherList, segmentLaunchers[n])
	}
	f.agentModels = map[string][]proto.AgentModel{"same": {{ID: "m-kept"}}, "same2": {{ID: "m-kept"}}}
	if tc.substitutes != nil {
		f.hello.Models.LauncherRecovery = map[string]assistantwire.LauncherRecovery{"server": {WaitSeconds: 1, Fallbacks: map[string][]string{"own": tc.substitutes}}}
	}
	managed := []StoredLauncher{}
	for _, n := range tc.managed {
		managed = append(managed, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: n, Agent: "claude", BaseURL: "https://" + n + ".example", APIKey: "example-key"}})
	}
	record := ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher." + tc.def}}
	if tc.backup != "" {
		record.Fallbacks = &[]assistantwire.PurposeFallbackBinding{{Provider: "launcher." + tc.backup}}
	}
	st := &platformtest.MemStore{} // written before the component reads any of it
	for key, v := range map[string]any{LaunchersManagedKey: managed, LaunchersHiddenKey: tc.hidden, ModelRecordKey("assistant"): record} {
		if err := st.PutSetting(t.Context(), key, v); err != nil {
			t.Fatal(err)
		}
	}
	c := newServiceOn(t, f, unreadStore{st, tc.unread})
	c.host = segmentHost{resetHost: resetHost{profileHost{f}}, conv: switchedLogicalConversation("server", "chat", "own", "claude", "claude", "shell:own", tc.model, ""), ran: tc.ran}
	return c
}

func segmentEngine(name string) (string, error) {
	if name == "other" {
		return "codex", nil
	}
	return "claude", nil // adapter runs it too: only its source tells it apart
}

// send is the launcher the message goes to and its params, or why it is not sent.
func (tc segmentCase) send(ctx context.Context, c *Component) (string, map[string]any, error) {
	p := map[string]any{"text": "continue"}
	if tc.asked != "" {
		p["model"] = tc.asked
	}
	launcher, _, err := c.ApplyLogicalSegmentDefault(ctx, "assistant", "server", "chat", "server",
		"own", "claude", "claude", "shell:own", tc.model, "high", "plan", "", tc.asked, false, tc.follows, p, segmentEngine)
	return launcher, p, err
}

func fastSegmentWaits(t *testing.T) {
	t.Helper()
	shortenM7(t, &launcherRecoverySecond, time.Millisecond)
	shortenM7(t, &launcherRecoveryPoll, time.Millisecond)
}

// A switched conversation whose launcher the computer doesn't list takes the owner's substitutes in their order, or is
// refused. It never takes the default: another account that nobody chose for it (#11839).
func TestSwitchedConversationWithoutItsLauncher(t *testing.T) {
	fastSegmentWaits(t)
	for name, tc := range map[string]struct {
		segmentCase
		want    string // the launcher it runs on
		model   any    // and its model
		note    string // what the note names, "" for none
		refusal string
	}{
		"listed":                            {segmentCase: segmentCase{listed: []string{"own", "same"}, def: "same", model: "m", substitutes: []string{"same"}}, want: "own"},
		"hidden":                            {segmentCase: segmentCase{listed: []string{"own", "same"}, hidden: []string{"own"}, def: "same", model: "m", substitutes: []string{"same"}}, want: "own"},
		"the first substitute":              {segmentCase: segmentCase{listed: []string{"same", "same2"}, def: "same", model: "m-kept", substitutes: []string{"same2", "same"}}, want: "same2", model: "m-kept", note: "same2"},
		"a substitute without its model":    {segmentCase: segmentCase{listed: []string{"same"}, def: "same", model: "m-gone", substitutes: []string{"same"}}, want: "same", note: "m-gone"},
		"a substitute has the asked model":  {segmentCase: segmentCase{listed: []string{"same"}, def: "same", model: "m-gone", asked: "m-kept", substitutes: []string{"same"}}, want: "same", model: "m-kept", note: "same"},
		"the default is another agent":      {segmentCase: segmentCase{listed: []string{"other", "same"}, def: "other", model: "m-kept", substitutes: []string{"same"}}, want: "same", model: "m-kept", note: "same"},
		"substitutes that can't go on":      {segmentCase: segmentCase{listed: []string{"other", "adapter", "same"}, def: "same", model: "m-kept", substitutes: []string{"own", "missing", "other", "adapter", "same"}}, want: "same", model: "m-kept", note: "same"},
		"only substitutes that can't go on": {segmentCase: segmentCase{listed: []string{"other", "adapter", "same"}, def: "same", model: "m", substitutes: []string{"other", "adapter"}}, refusal: "assistant-start.launcher_no_substitute"},
		"none configured":                   {segmentCase: segmentCase{listed: []string{"same"}, def: "same", model: "m"}, refusal: "assistant-start.launcher_no_substitute"},
		"none configured, a model asked":    {segmentCase: segmentCase{listed: []string{"same"}, def: "same", model: "m", asked: "m-kept"}, refusal: "assistant-start.launcher_no_substitute"},
		"none configured, no model pinned":  {segmentCase: segmentCase{listed: []string{"same"}, def: "same"}, refusal: "assistant-start.launcher_no_substitute"},
		"none, the default another agent":   {segmentCase: segmentCase{listed: []string{"other"}, def: "other", model: "m"}, refusal: "assistant-start.launcher_no_substitute"},
		"the managed launchers unread":      {segmentCase: segmentCase{listed: []string{"same"}, managed: []string{"own"}, def: "same", model: "m", substitutes: []string{"same"}, unread: true}, want: "own"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, note := WithLauncherNote(t.Context())
			got, p, err := tc.send(ctx, tc.component(t))
			if tc.refusal != "" {
				var refusal *i18n.Message
				if !errors.As(err, &refusal) || refusal.Key != tc.refusal || refusal.Args["launcher"] != "own" {
					t.Fatalf("on %q with %v (%v), want the refusal %s", got, p, err, tc.refusal)
				}
				return
			}
			if err != nil || got != tc.want || p["launcher"] != tc.want {
				t.Fatalf("on %q with %v (%v), want %s", got, p, err, tc.want)
			}
			if tc.want == "own" {
				if *note != "" {
					t.Fatalf("it runs on its own launcher, with the note %q", *note)
				}
				return
			}
			if p["model"] != tc.model || p["permission_mode"] != "plan" || p["effort"] == nil && tc.asked == "" {
				t.Errorf("sent with %v, want model %v and the segment's own effort and permission mode", p, tc.model)
			}
			if !strings.Contains(*note, tc.note) {
				t.Errorf("note %q does not name %s", *note, tc.note)
			}
		})
	}
}

// Only the first message waits for the launcher to come back. The segment keeps it, so it is used again once listed.
func TestSwitchedConversationOnASubstituteDoesNotWaitAgain(t *testing.T) {
	shortenM7(t, &launcherRecoverySecond, time.Minute) // a wait would outlast the message
	shortenM7(t, &launcherRecoveryPoll, time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tc := segmentCase{listed: []string{"same"}, def: "same", model: "m-kept", substitutes: []string{"same"}, ran: "same"}
	if got, p, err := tc.send(ctx, tc.component(t)); err != nil || got != "same" {
		t.Fatalf("the second message: on %q with %v (%v), want same without a wait", got, p, err)
	}
	tc.listed = []string{"same", "own"}
	if got, p, err := tc.send(ctx, tc.component(t)); err != nil || got != "own" {
		t.Fatalf("its launcher is back: on %q with %v (%v), want own", got, p, err)
	}
}

// A conversation that follows the default and runs on it takes the default's backup while the computer doesn't list the
// default, as one that never switched does. It has to follow the default, and the backup has to go on with its transcript.
func TestSwitchedConversationTakesTheDefaultsBackup(t *testing.T) {
	fastSegmentWaits(t)
	for name, tc := range map[string]struct {
		segmentCase
		want string // "" for a refusal
	}{
		"not listed":                   {segmentCase{listed: []string{"same"}, def: "own", backup: "same", follows: true}, "same"},
		"it runs":                      {segmentCase{listed: []string{"own", "same"}, def: "own", backup: "same", follows: true}, "own"},
		"the backup is another agent":  {segmentCase{listed: []string{"other"}, def: "own", backup: "other", follows: true}, ""},
		"the backup is an adapter's":   {segmentCase{listed: []string{"adapter"}, def: "own", backup: "adapter", follows: true}, ""},
		"the segment is on another":    {segmentCase{listed: []string{"same", "same2"}, def: "same2", backup: "same", follows: true}, ""},
		"it follows no default":        {segmentCase{listed: []string{"same"}, def: "own", backup: "same"}, ""},
		"it has a model of its own":    {segmentCase{listed: []string{"same"}, def: "own", backup: "same", follows: true, model: "m"}, ""},
		"no backup":                    {segmentCase{listed: []string{"same"}, def: "own", follows: true}, ""},
		"no backup but a substitute":   {segmentCase{listed: []string{"same2"}, def: "own", backup: "same", follows: true, substitutes: []string{"same2"}}, "same2"},
		"the managed launchers unread": {segmentCase{listed: []string{"same"}, managed: []string{"own"}, def: "own", backup: "same", follows: true, unread: true}, "own"},
	} {
		t.Run(name, func(t *testing.T) {
			got, p, err := tc.send(t.Context(), tc.component(t))
			if tc.want == "" {
				var refusal *i18n.Message
				if !errors.As(err, &refusal) || refusal.Key != "assistant-start.launcher_no_substitute" {
					t.Fatalf("on %q with %v (%v), want a refusal", got, p, err)
				}
				return
			}
			if err != nil || got != tc.want || p["launcher"] != tc.want {
				t.Fatalf("on %q with %v (%v), want %s", got, p, err, tc.want)
			}
		})
	}
}

// The same while the default is over its limit, and the next message is on the default again once it is not. A backup
// that can't go on with the conversation leaves it on the default, whose own words say that it is over its limit.
func TestSwitchedConversationWhileTheDefaultIsOverItsLimit(t *testing.T) {
	for backup, want := range map[string]string{"same": "same", "other": "own", "adapter": "own", "": "own"} {
		t.Run("backup "+backup, func(t *testing.T) {
			tc := segmentCase{listed: []string{"own", "same", "other", "adapter"}, def: "own", backup: backup, follows: true}
			c := tc.component(t)
			now := time.Now()
			c.PurposeHealthState().Now = func() time.Time { return now }
			for _, reply := range []string{"reply-1", "reply-2"} { // one alone does not count
				c.PurposeHealthState().RecordObservedFailure(PurposeHealthKey{Purpose: "assistant", Provider: "launcher.own"},
					assistantwire.PurposeFailureRateLimit, "upstream rate limited (429)", reply, now, nil)
				now = now.Add(5 * time.Second)
			}
			for range 2 {
				if got, p, err := tc.send(t.Context(), c); err != nil || got != want || p["launcher"] != want {
					t.Fatalf("on %q with %v (%v), want %s", got, p, err, want)
				}
			}
			now = now.Add(time.Hour)
			if got, p, err := tc.send(t.Context(), c); err != nil || got != "own" || p["launcher"] != "own" {
				t.Fatalf("the limit is over: on %q with %v (%v), want own", got, p, err)
			}
		})
	}
}

// The backup of a managed default stays in the conversation's private profile too: gw-key can't run here, and native
// claude can't read its transcript.
func TestSwitchedConversationTakesABackupInItsPrivateProfile(t *testing.T) {
	for backup, want := range map[string]string{"claude": "gw-key", "gw-b": "gw-b"} {
		c, _ := profileFixture(t)
		if err := c.PutSetting(t.Context(), ModelRecordKey("assistant"), ModelRecord{
			Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.gw-key"},
			Fallbacks: &[]assistantwire.PurposeFallbackBinding{{Provider: "launcher." + backup}},
		}); err != nil {
			t.Fatal(err)
		}
		p := map[string]any{"text": "continue"}
		got, _, err := c.ApplyLogicalSegmentDefault(t.Context(), "assistant", "server", "chat", "server",
			"gw-key", "claude", "claude", "gw-key", "", "", "", "", "", false, true, p, segmentEngine)
		if err != nil || got != want || p["launcher"] != want {
			t.Fatalf("with the backup %s: on %q with %v (%v), want %s", backup, got, p, err, want)
		}
	}
}

// Whatever the computer lists, the owner configured and the conversation follows: it runs on its own launcher while that
// is there or can't be judged, on the backup of the default it follows, or on the first substitute that can go on with
// it. Otherwise nothing is sent. Never on a launcher the owner configured for neither.
func TestSwitchedConversationRunsOnlyOnWhatTheOwnerChose(t *testing.T) {
	fastSegmentWaits(t)
	rapid.Check(t, func(rt *rapid.T) {
		some := func(names ...string) *rapid.Generator[[]string] {
			return rapid.SliceOfDistinct(rapid.SampledFrom(names), rapid.ID[string])
		}
		tc := segmentCase{
			listed:      some("own", "same", "same2", "other", "adapter").Draw(rt, "listed"),
			hidden:      some("own").Draw(rt, "hidden"),
			substitutes: some("own", "same", "same2", "other", "adapter", "missing").Draw(rt, "substitutes"),
			def:         rapid.SampledFrom([]string{"own", "same", "other"}).Draw(rt, "default"),
			backup:      rapid.SampledFrom([]string{"", "same2", "other"}).Draw(rt, "backup"),
			follows:     rapid.Bool().Draw(rt, "follows"),
			model:       rapid.SampledFrom([]string{"", "m-kept", "m-gone"}).Draw(rt, "model"),
			unread:      rapid.Bool().Draw(rt, "unread"),
		}
		canGoOn := func(n string) bool { return strings.HasPrefix(n, "same") && slices.Contains(tc.listed, n) }
		want := "" // refused
		switch i := slices.IndexFunc(tc.substitutes, canGoOn); {
		case tc.unread || slices.Contains(tc.listed, "own"):
			want = "own"
		case tc.follows && tc.model == "" && tc.def == "own" && canGoOn(tc.backup):
			want = tc.backup
		case i >= 0:
			want = tc.substitutes[i]
		}
		got, p, err := tc.send(t.Context(), tc.component(t))
		if want == "" {
			if err == nil {
				rt.Fatalf("%+v: on %q with %v, want a refusal", tc, got, p)
			}
		} else if err != nil || got != want || p["launcher"] != want {
			rt.Fatalf("%+v: on %q with %v (%v), want %s", tc, got, p, err, want)
		}
	})
}

// Clearing the model of a switched conversation writes another launcher only when its own is being removed, and then not
// over the owner's substitutes: the next message takes those.
func TestResetLogicalPickKeepsALauncherThatIsNotRemoved(t *testing.T) {
	for name, tc := range map[string]struct {
		segmentCase
		removed bool
		want    string
	}{
		"not listed":                          {segmentCase: segmentCase{listed: []string{"same"}, def: "same"}, want: "own"},
		"the managed launchers unread":        {segmentCase: segmentCase{listed: []string{"same"}, managed: []string{"own"}, def: "same", unread: true}, want: "own"},
		"unread while another one is removed": {segmentCase: segmentCase{listed: []string{"same"}, managed: []string{"own"}, def: "same", unread: true}, removed: true, want: "own"},
		"removed":                             {segmentCase: segmentCase{listed: []string{"same"}, def: "same"}, removed: true, want: "same"},
		"removed, with substitutes":           {segmentCase: segmentCase{listed: []string{"same", "same2"}, def: "same", substitutes: []string{"same2"}}, removed: true, want: "own"},
		"removed, the default another agent":  {segmentCase: segmentCase{listed: []string{"other"}, def: "other"}, removed: true, want: "own"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			c := tc.component(t)
			if tc.removed {
				ctx = withRemovedLauncherPrune(ctx)
			}
			if got := c.ResetLogicalPick(ctx, "assistant", false, "server", "server", "own", "claude", "claude", "shell:own", segmentEngine); got.Launcher != tc.want {
				t.Fatalf("wrote %+v, want launcher %s", got, tc.want)
			}
		})
	}
}
