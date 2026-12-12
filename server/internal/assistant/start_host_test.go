//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// An agy task that names no host starts on the computer's Antigravity companion while that is connected, in the
// default host (a herdr pane) while it is not, and in the default host again when the companion the hub picked went
// away before the start reached it. A host the task names is kept; a companion it named that is away fails the start
// with the node's reason. Other launchers never get a host (#13447).
func TestTaskPlanStartHost(t *testing.T) {
	for _, tc := range []struct {
		name, launcher, host, role string
		channel                    string
		deflt                      string   // the user's default launcher (agent.new), "" for none
		pool                       []string // the launchers of the user's default balanced pool, nil for none
		tierHost                   *string
		launchers                  []proto.Launcher
		managed, refused           bool     // refused: task_plan refuses it (a node's persona entry is no launcher, #24899)
		says, key                  string   // what a refusal says, and its message's key
		away                       bool     // the node answers a start naming agy with agy_companion_offline
		want                       []string // each session.start's host
		launched                   string   // each session.start's launcher, when the case says
		noted                      string   // what the planned task's why says, when the case says
		failed                     string   // the task's error code
	}{
		{name: "companion connected", launcher: "agy", launchers: companionLaunchers(), want: []string{"agy"}},
		{name: "managed agy on companion", launcher: "agy-wrapper", managed: true, launchers: companionLaunchers(), want: []string{"agy"}},
		{name: "discovered agy wrapper", launcher: "agy-wrapper", launchers: agyWrapperLaunchers("path"), want: []string{""}},
		{name: "explicit shell channel", launcher: "agy-wrapper", channel: proto.ShellChannel("agy-wrapper"),
			launchers: agyWrapperLaunchers("zshrc"), want: []string{""}},
		{name: "persona source without managed provider", launcher: "agy-wrapper", launchers: agyWrapperLaunchers("persona"), refused: true},
		{name: "shell source", launcher: "agy-wrapper", launchers: agyWrapperLaunchers("shell"), want: []string{""}},
		{name: "shell shadows managed launcher", launcher: "agy-wrapper", managed: true, launchers: agyWrapperLaunchers("path"), want: []string{""}},
		{name: "no companion", launcher: "agy", launchers: paneLaunchers(), want: []string{""}},
		{name: "companion went away", launcher: "agy", launchers: companionLaunchers(), away: true, want: []string{"agy", ""}},
		{name: "named herdr", launcher: "agy", host: proto.EngineHerdr, launchers: companionLaunchers(), want: []string{"herdr"}},
		{name: "named companion", launcher: "agy", host: proto.HostAgy, launchers: companionLaunchers(), want: []string{"agy"}},
		{name: "named companion away", launcher: "agy", host: proto.HostAgy, launchers: companionLaunchers(), away: true,
			want: []string{"agy"}, failed: proto.CodeAgyCompanionOffline},
		// A task that names the companion and no launcher runs the companion's own launcher, not a default of another
		// kind the companion cannot run (#30253); a default that is an agy launcher stays.
		{name: "named companion without a launcher", host: proto.HostAgy, launchers: companionLaunchers(), want: []string{"agy"}, launched: "agy"},
		{name: "named companion over a claude default", host: proto.HostAgy, deflt: "claude", launchers: companionLaunchers(),
			want: []string{"agy"}, launched: "agy", noted: "Antigravity"},
		{name: "named companion keeps an agy default", host: proto.HostAgy, deflt: "agy-wrapper", managed: true, launchers: companionLaunchers(),
			want: []string{"agy"}, launched: "agy-wrapper"},
		{name: "named companion keeps an agy default pool", host: proto.HostAgy, pool: []string{"agy", "agy-wrapper"}, managed: true,
			launchers: companionLaunchers(), want: []string{"agy"}},
		{name: "named companion not connected", host: proto.HostAgy, deflt: "claude", launchers: paneLaunchers(), refused: true,
			key: "assistant-tasks.launcher_companion_none"},
		{name: "named companion with several launchers", host: proto.HostAgy, deflt: "claude", refused: true,
			key: "assistant-tasks.launcher_companion_several", says: "agy, agy-pro",
			launchers: append(companionLaunchers(), proto.Launcher{Name: "agy-pro", Agent: "agy", Source: "agy"})},
		{name: "claude", launcher: "claude", launchers: companionLaunchers(), want: []string{""}},
		{name: "preset herdr leader", launcher: "agy", role: roleLeader, tierHost: new(proto.EngineHerdr), launchers: companionLaunchers(), want: []string{"herdr"}},
		{name: "preset herdr worker", launcher: "agy", role: "worker", tierHost: new(proto.EngineHerdr), launchers: companionLaunchers(), want: []string{"herdr"}},
		{name: "named companion overrides preset", launcher: "agy", host: proto.HostAgy, role: roleLeader, tierHost: new(proto.EngineHerdr),
			launchers: companionLaunchers(), want: []string{"agy"}},
		{name: "other launcher bypasses preset", launcher: "claude", tierHost: new(proto.EngineHerdr), launchers: companionLaunchers(), want: []string{""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := readonlyTaskService(t)
				f.launcherList = tc.launchers
				if tc.away {
					f.refuseHost = map[string]error{proto.HostAgy: companionAwayErr}
				}
				ctx := context.Background()
				if tc.managed || tc.tierHost != nil || tc.deflt != "" || tc.pool != nil {
					st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
					s.setStore(func() Store { return st })
				}
				if tc.managed {
					managed := []models.StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: cmp.Or(tc.launcher, tc.deflt, "agy-wrapper"), Agent: "agy"}}}
					if err := s.models().PutSetting(ctx, models.LaunchersManagedKey, managed); err != nil {
						t.Fatal(err)
					}
				}
				if tc.deflt != "" {
					setModel(t, s, "agent.new", ModelBinding{Provider: "launcher." + tc.deflt})
				}
				if tc.pool != nil {
					var candidates []models.TierCandidate
					for _, l := range tc.pool {
						candidates = append(candidates, models.TierCandidate{Launcher: l})
					}
					putTierProfiles(t, s, "economy", map[string]models.ModelTier{"dev": {Launcher: tc.pool[0], Candidates: candidates, Balanced: true}}, nil)
				}
				task := readonlyTestTask("")
				task.Readonly, task.Launcher, task.Host = false, tc.launcher, tc.host
				task.Role, task.Channel = tc.role, tc.channel
				if tc.tierHost != nil {
					putTierProfiles(t, s, "economy", map[string]models.ModelTier{"agy-work": {Launcher: "agy", Host: tc.tierHost}}, nil)
					task.Tier = "agy-work"
				}
				if _, err := s.toolTaskPlan(ctx, "host-chat", readonlyTaskArgs(t, task)); tc.refused != (err != nil) ||
					tc.refused && (!strings.Contains(err.Error(), tc.launcher) || !strings.Contains(err.Error(), tc.says) ||
						tc.key != "" && !saidWith(err, tc.key) || len(startHosts(f)) != 0) {
					t.Fatalf("task_plan = %v, starts %q; want refused %v", err, startHosts(f), tc.refused)
				} else if tc.refused {
					if _, plans, _ := s.feed(ctx, "host-chat", time.Time{}); len(plans) != 0 {
						t.Fatalf("a refused task_plan left plans %v", plans)
					}
					return
				}
				p := readonlyFeedPlan(t, s, "host-chat")
				if p.Tasks[0].Host != tc.host {
					t.Fatalf("planned host = %q, want %q", p.Tasks[0].Host, tc.host)
				}
				if why := p.Tasks[0].Why; tc.noted != "" && (!strings.Contains(why, tc.noted) || !strings.Contains(why, tc.deflt)) {
					t.Fatalf("planned why = %q, want it to say %q and the default %q", why, tc.noted, tc.deflt)
				}
				if _, err := s.startPlan(ctx, p.ID, nil, false); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if got := startHosts(f); !slices.Equal(got, tc.want) {
					t.Fatalf("session.start hosts = %q, want %q", got, tc.want)
				}
				if got := startLaunchers(f); tc.launched != "" && slices.ContainsFunc(got, func(l string) bool { return l != tc.launched }) {
					t.Fatalf("session.start launchers = %q, want %q", got, tc.launched)
				}
				if got := startLaunchers(f); tc.pool != nil && slices.ContainsFunc(got, func(l string) bool { return !slices.Contains(tc.pool, l) }) {
					t.Fatalf("session.start launchers = %q, want the pool's %q", got, tc.pool)
				}
				if r := readonlyFeedPlan(t, s, "host-chat").Tasks[0].Resolved; tc.pool != nil && (r == nil || r.Preset != "dev") {
					t.Fatalf("resolved = %+v, want the default pool dev", r)
				}
				got := readonlyFeedPlan(t, s, "host-chat").Tasks[0]
				if got.ErrorCode != tc.failed || (tc.failed == "") != (got.Error == "") {
					t.Fatalf("task = %+v, want error code %q", got, tc.failed)
				}
				if got.Host != tc.host {
					t.Fatalf("the start changed the task's own host to %q", got.Host)
				}
			})
		})
	}
}

// A host no Agent starts in is refused when the task is planned, and so is a launcher the companion cannot run, since
// the companion runs nothing but agy (#30253): no task is created and nothing is started either way.
func TestTaskPlanRefusesHostsItCannotStartIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := readonlyTaskService(t)
		f.launcherList = companionLaunchers()
		ctx := context.Background()
		task := readonlyTestTask("")
		task.Readonly, task.Launcher, task.Host = false, "agy", "tmux"
		if _, err := s.toolTaskPlan(ctx, "host-chat", readonlyTaskArgs(t, task)); err == nil ||
			!strings.Contains(err.Error(), `host "tmux"`) || !strings.Contains(err.Error(), "agy") {
			t.Fatalf("unknown host: %v", err)
		}
		task.Launcher, task.Host = "claude", proto.HostAgy
		if _, err := s.toolTaskPlan(ctx, "host-chat", readonlyTaskArgs(t, task)); err == nil ||
			!strings.Contains(err.Error(), "runs only the Antigravity CLI") || !strings.Contains(err.Error(), "launcher claude") {
			t.Fatalf("claude on the companion: %v", err)
		}
		if _, plans, _ := s.feed(ctx, "host-chat", time.Time{}); len(plans) != 0 {
			t.Fatalf("a refused task_plan left plans %v", plans)
		}
		if hosts := startHosts(f); len(hosts) != 0 {
			t.Fatalf("a start went to the node: %q", hosts)
		}
	})
}

// agent_start takes the same host: an agy Agent that names none starts on the companion while it is connected, and
// in the default host when it is not or went away; a named host is kept, and one no Agent starts in is refused.
func TestAgentStartHost(t *testing.T) {
	for _, tc := range []struct {
		name, args string
		deflt      string // the user's default launcher (agent.new), "" for none
		usePreset  bool
		launchers  []proto.Launcher
		away       bool
		want       []string
		launched   string // each session.start's launcher, when the case says
	}{
		{name: "companion connected", args: `"launcher":"agy"`, launchers: companionLaunchers(), want: []string{"agy"}},
		{name: "shell wrapper with companion", args: `"launcher":"agy-wrapper"`, launchers: agyWrapperLaunchers("path"), want: []string{""}},
		{name: "no companion", args: `"launcher":"agy"`, launchers: paneLaunchers(), want: []string{""}},
		{name: "companion went away", args: `"launcher":"agy"`, launchers: companionLaunchers(), away: true, want: []string{"agy", ""}},
		{name: "named herdr", args: `"launcher":"agy","host":"herdr"`, launchers: companionLaunchers(), want: []string{"herdr"}},
		{name: "preset herdr", args: `"tier":"agy-work"`, usePreset: true, launchers: companionLaunchers(), want: []string{"herdr"}},
		{name: "named companion overrides preset", args: `"tier":"agy-work","host":"agy"`, usePreset: true, launchers: companionLaunchers(), want: []string{"agy"}},
		{name: "claude", args: `"launcher":"claude"`, launchers: companionLaunchers(), want: []string{""}},
		{name: "named companion without a launcher", args: `"host":"agy"`, launchers: companionLaunchers(), want: []string{"agy"}, launched: "agy"},
		{name: "named companion over a claude default", args: `"host":"agy"`, deflt: "claude", launchers: companionLaunchers(),
			want: []string{"agy"}, launched: "agy"},
		{name: "named companion keeps an agy default", args: `"host":"agy"`, deflt: "agy-wrapper", launchers: agyWrapperLaunchers("path"),
			want: []string{"agy"}, launched: "agy-wrapper"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var st Store
			if tc.usePreset || tc.deflt != "" {
				st = &memStore{}
			}
			s, f := newTaskServiceOn(t, st)
			f.launcherList = tc.launchers
			if tc.usePreset {
				putTierProfiles(t, s, "economy", map[string]models.ModelTier{"agy-work": {Launcher: "agy", Host: new(proto.EngineHerdr)}}, nil)
			}
			if tc.deflt != "" {
				setModel(t, s, "agent.new", ModelBinding{Provider: "launcher." + tc.deflt})
			}
			if tc.away {
				f.refuseHost = map[string]error{proto.HostAgy: companionAwayErr}
			}
			args := json.RawMessage(`{"machine":"box","cwd":"/code/app","prompt":"inspect the login flow",` + tc.args + `}`)
			if _, err := s.runTool(context.Background(), "server", "conv9", "agent_start", args); err != nil {
				t.Fatal(err)
			}
			if got := startHosts(f); !slices.Equal(got, tc.want) {
				t.Fatalf("session.start hosts = %q, want %q", got, tc.want)
			}
			if got := startLaunchers(f); tc.launched != "" && slices.ContainsFunc(got, func(l string) bool { return l != tc.launched }) {
				t.Fatalf("session.start launchers = %q, want %q", got, tc.launched)
			}
		})
	}
	s, f := newTaskService(t)
	f.launcherList = companionLaunchers()
	_, err := s.runTool(context.Background(), "server", "conv9", "agent_start",
		json.RawMessage(`{"machine":"box","cwd":"/code/app","prompt":"inspect","launcher":"agy","host":"tmux"}`))
	if err == nil || !strings.Contains(err.Error(), "no agent was started") || len(startHosts(f)) != 0 {
		t.Fatalf("unknown host: %v, starts %q", err, startHosts(f))
	}
	// Naming the companion without a launcher where it has none connected is refused before anything starts (#30253).
	f.launcherList = paneLaunchers()
	_, err = s.runTool(context.Background(), "server", "conv9", "agent_start",
		json.RawMessage(`{"machine":"box","cwd":"/code/app","prompt":"inspect","host":"agy"}`))
	if !saidWith(err, "assistant-tasks.launcher_companion_none") || !strings.Contains(err.Error(), "no agent was started") || len(startHosts(f)) != 0 {
		t.Fatalf("companion not connected: %v, starts %q", err, startHosts(f))
	}
}

// saidWith: err says the catalog's message key.
func saidWith(err error, key string) bool {
	var said *i18n.Message
	return errors.As(err, &said) && said.Key == key
}

// startLaunchers is the launcher each session.start f saw named.
func startLaunchers(f *fakeHub) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var launchers []string
	for _, start := range f.starts {
		launcher, _ := start["launcher"].(string)
		launchers = append(launchers, launcher)
	}
	return launchers
}

// A top-level agent session started via agent_start (origin="assistant_start") must stay visible
// as a root session in the sidebar instead of being tagged IsSubagent / folded under the assistant
// conversation, while genuine subagent origins (a2a, dispatch, spawned) still fold under their parent.
func TestAgentStartSessionNotFoldedAsSubagent(t *testing.T) {
	s, f := newTaskService(t)
	f.launcherList = []proto.Launcher{{Name: "cursor", Agent: "cursor"}}
	ctx := context.Background()

	out, err := s.runTool(ctx, "server", "conv-main", "agent_start",
		json.RawMessage(`{"machine":"box","cwd":"/code/app","prompt":"hello","launcher":"cursor"}`))
	if err != nil {
		t.Fatalf("agent_start: %v", err)
	}
	if !strings.Contains(out, "session s1") {
		t.Fatalf("unexpected agent_start output = %s", out)
	}
	startedID := "s1"

	rows := []proto.Session{{
		SessionID: startedID,
		Agent:     "cursor",
		Cwd:       "/code/app",
		Status:    proto.StatusDone,
	}}
	s.decorateSubagents(ctx, "box", rows)
	if rows[0].IsSubagent || rows[0].ParentSessionID != "" {
		t.Fatalf("agent_start session misclassified as subagent: IsSubagent=%v ParentSessionID=%q Origin=%q",
			rows[0].IsSubagent, rows[0].ParentSessionID, rows[0].SubagentOrigin())
	}
	if !rows[0].AgentIntroduced() {
		t.Fatalf("agent_start session lost AgentIntroduced provenance")
	}
	if _, ok := s.resolvedLaunchFor(ctx, "box", startedID); !ok {
		t.Fatalf("agent_start session lost resolvedLaunchFor entry")
	}

	// Genuine subagent origins still tag IsSubagent and ParentSessionID.
	rl, _ := s.resolvedLaunchFor(ctx, "box", startedID)
	s.recordCustodyResolvedLaunch(ctx, "box", "child-a2a", rl, launchCustodyMeta{
		ParentKind:    db.CustodyParentAgent,
		ParentMachine: "box",
		ParentSession: startedID,
		Origin:        proto.SubagentOriginA2A,
		A2ATaskID:     "task-1",
	})
	childRows := []proto.Session{{
		SessionID: "child-a2a",
		Agent:     "cursor",
		Cwd:       "/code/app",
		Status:    proto.StatusDone,
	}}
	s.decorateSubagents(ctx, "box", childRows)
	if !childRows[0].IsSubagent || childRows[0].ParentSessionID != startedID {
		t.Fatalf("a2a child session was not tagged as subagent: IsSubagent=%v ParentSessionID=%q",
			childRows[0].IsSubagent, childRows[0].ParentSessionID)
	}
}
