package botcard

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

var agySpec = proto.ExecutionSpec{Runtime: "agy", Channel: proto.NativeChannel("agy")}

func agyCatalog(level proto.CombinationLevel) assistantwire.ChatModelCatalog {
	return assistantwire.ChatModelCatalog{Choices: []proto.CombinationVerdict{{Spec: agySpec, Level: level}}}
}

func agyResolved() assistantwire.ChatResolved {
	return assistantwire.ChatResolved{Machine: "m1", Session: proto.Session{SessionID: "s1", Cwd: "/work"}}
}

func TestPlanAgyBuildsFixedParams(t *testing.T) {
	c := newCommandChat()
	c.devices[0].Home = "/home/desk"
	c.resolved = agyResolved()
	c.resolved.Session.Cwd = "~/proj"
	c.catalog = agyCatalog(proto.CombinationAllowed)

	d, params, refusal := PlanPinnedRuntime(t.Context(), i18n.En, c, c.resolved, "fix it", AgyRuntime)
	if refusal != "" {
		t.Fatalf("refusal: %q", refusal)
	}
	if d.ID != "m1" || params["machine_id"] != "m1" || params["host"] != proto.HostAgy ||
		params["launcher"] != "agy" || params["runtime"] != "agy" || params["cwd"] != "/home/desk/proj" ||
		params["prompt"] != "fix it" {
		t.Fatalf("plan %+v %+v", d, params)
	}
	q := c.query
	if q.Target != (assistantwire.ChatTarget{Kind: assistantwire.ChatPersona, MachineID: "m1"}) ||
		q.Target.SessionID != "" || q.IncludeListed || q.Lang != string(i18n.En) {
		t.Fatalf("machine-only catalog query expected, got %+v", q)
	}

	// A notice verdict (a substitution the launcher allows) plans the same pinned launch.
	c.catalog = agyCatalog(proto.CombinationNotice)
	if _, _, refusal = PlanPinnedRuntime(t.Context(), i18n.En, c, c.resolved, "fix it", AgyRuntime); refusal != "" {
		t.Fatalf("notice verdict refused: %q", refusal)
	}
}

func TestPlanAgyRefusals(t *testing.T) {
	for _, tc := range []struct {
		name       string
		missing    bool
		offline    bool
		catalog    assistantwire.ChatModelCatalog
		catalogErr error
		want       string
		lookup     bool
	}{
		{name: "missing machine", missing: true, want: card("no_such_machine")},
		{name: "offline", offline: true, want: i18n.T(i18n.En, "assistant-tasks.route_offline")},
		{name: "catalog error", catalogErr: errors.New("unreachable"), want: RuntimeUnavailable(i18n.En, AgyRuntime), lookup: true},
		{name: "no verdict", catalog: assistantwire.ChatModelCatalog{}, want: RuntimeUnavailable(i18n.En, AgyRuntime), lookup: true},
		{name: "blocked", catalog: agyCatalog(proto.CombinationBlocked), want: RuntimeUnavailable(i18n.En, AgyRuntime), lookup: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCommandChat()
			c.resolved = agyResolved()
			switch {
			case tc.missing:
				c.devices = nil
			case tc.offline:
				c.devices = []assistantwire.Device{{ID: "m1", Online: false}}
			}
			c.catalog, c.catalogErr = tc.catalog, tc.catalogErr
			_, _, refusal := PlanPinnedRuntime(t.Context(), i18n.En, c, c.resolved, "fix it", AgyRuntime)
			if refusal != tc.want {
				t.Fatalf("refusal %q, want %q", refusal, tc.want)
			}
			if (c.query.Target.MachineID != "") != tc.lookup {
				t.Fatalf("catalog lookup=%v, query=%+v", tc.lookup, c.query)
			}
		})
	}
}

func TestCommandAgyStartsFreshSession(t *testing.T) {
	c := newCommandChat()
	c.resolved = agyResolved()
	c.catalog = agyCatalog(proto.CombinationAllowed)

	got := c.say(t, "/agy fix the flaky test")
	if !strings.Contains(got, "/work") || !strings.Contains(got, "Desk") {
		t.Fatalf("start reply: %q", got)
	}
	if want := []string{"once", "apply", "start m1", "follow", "route"}; !slices.Equal(c.did, want) {
		t.Fatalf("order %q, want %q", c.did, want)
	}
	if c.applyKind != "agent.new" || c.applyCalls != 1 {
		t.Fatalf("apply kind=%q calls=%d", c.applyKind, c.applyCalls)
	}
	if c.started["host"] != proto.HostAgy || c.started["launcher"] != "agy" || c.started["runtime"] != "agy" ||
		c.started["session_id"] != nil || c.started["permission_mode"] != nil || c.started["prompt"] != "fix the flaky test" {
		t.Fatalf("start params %+v", c.started)
	}
	if len(c.routes) != 1 || c.routes[0] != (assistantwire.ChatTarget{Kind: assistantwire.ChatAgent, MachineID: "m1", SessionID: "new"}) {
		t.Fatalf("routes %+v", c.routes)
	}
	if len(c.follows) != 1 || c.follows[0].SessionID != "new" || !c.follows[0].Head {
		t.Fatalf("follows %+v", c.follows)
	}
}

func TestCommandAgyPrefersReplyTarget(t *testing.T) {
	c := newCommandChat()
	c.resolved = agyResolved() // the current route: m1
	c.catalog = agyCatalog(proto.CombinationAllowed)
	// The quoted message belongs to conversation A on m2, while the current route is B (m1).
	c.replyFound = true
	c.replyTarget = assistantwire.ChatTarget{Kind: assistantwire.ChatPersona, MachineID: "m2", SessionID: "old-a"}
	c.replyResolved = assistantwire.ChatResolved{Machine: "m2", Session: proto.Session{SessionID: "old-a", Cwd: "/project-a"}}

	got := c.say(t, "/agy fix it")
	if !strings.Contains(got, "Big Box") {
		t.Fatalf("reply did not name the reply-target computer: %q", got)
	}
	if c.replyCalls != 1 || c.query.Target.MachineID != "m2" || c.started["machine_id"] != "m2" || c.started["cwd"] != "/project-a" {
		t.Fatalf("used current route: query=%+v started=%+v", c.query.Target, c.started)
	}
	if len(c.routes) != 1 || c.routes[0].MachineID != "m2" {
		t.Fatalf("route %+v", c.routes)
	}
}

func TestCommandAgyReplyTargetErrorDoesNotFallBack(t *testing.T) {
	c := newCommandChat()
	c.resolved = agyResolved()
	c.catalog = agyCatalog(proto.CombinationAllowed)
	c.replyFound = true
	c.replyErr = errors.New("the conversation is gone")

	if got := c.say(t, "/agy fix it"); got != "the conversation is gone" {
		t.Fatalf("fail-closed reply: %q", got)
	}
	if len(c.started) != 0 || len(c.routes)+len(c.follows) != 0 || len(c.did) != 0 {
		t.Fatalf("must not start on the current route: did=%q started=%v routes=%+v", c.did, c.started, c.routes)
	}
}

func TestCommandAgyWithoutReplyAnchorUsesCurrentRoute(t *testing.T) {
	c := newCommandChat()
	c.resolved = agyResolved()
	c.catalog = agyCatalog(proto.CombinationAllowed)
	c.replyFound = false

	got := c.say(t, "/agy fix it")
	if !strings.Contains(got, "/work") || c.started["machine_id"] != "m1" {
		t.Fatalf("current route fallback failed: %q %+v", got, c.started)
	}
	if c.replyCalls != 1 {
		t.Fatalf("reply lookup=%d", c.replyCalls)
	}
}

func TestCommandAgyUsageAndSwitch(t *testing.T) {
	c := newCommandChat()
	if got := c.say(t, "/agy   "); got != AgyUsage(i18n.En) || len(c.did) != 0 {
		t.Fatalf("usage %q did=%q", got, c.did)
	}
	if handled, _, err := c.run(t, assistantwire.FeishuFeatures{Main: true}, "/agy fix it"); !handled || err != nil ||
		len(c.said) != 1 || c.said[0] != card("agents_off") || len(c.did) != 0 {
		t.Fatalf("agents off: handled=%v err=%v said=%q did=%q", handled, err, c.said, c.did)
	}
}

func TestCommandAgyRefusals(t *testing.T) {
	t.Run("offline", func(t *testing.T) {
		c := newCommandChat()
		c.resolved = agyResolved()
		c.resolved.Machine = "m3"
		got := c.say(t, "/agy fix it")
		if got != i18n.T(i18n.En, "assistant-tasks.route_offline") || len(c.did) != 0 {
			t.Fatalf("offline: %q did=%q", got, c.did)
		}
	})
	t.Run("catalog unavailable", func(t *testing.T) {
		c := newCommandChat()
		c.resolved = agyResolved()
		got := c.say(t, "/agy fix it")
		if got != RuntimeUnavailable(i18n.En, AgyRuntime) || len(c.did) != 0 {
			t.Fatalf("unavailable: %q did=%q", got, c.did)
		}
	})
	t.Run("apply model error", func(t *testing.T) {
		c := newCommandChat()
		c.resolved = agyResolved()
		c.catalog = agyCatalog(proto.CombinationAllowed)
		c.applyErr = errors.New("no launcher")
		got := c.say(t, "/agy fix it")
		if got != card("cannot_start", i18n.Args{"error": "no launcher"}) {
			t.Fatalf("apply error: %q", got)
		}
		if !slices.Equal(c.did, []string{"once", "apply"}) {
			t.Fatalf("did %q", c.did)
		}
	})
	t.Run("substitution is refused after apply", func(t *testing.T) {
		c := newCommandChat()
		c.resolved = agyResolved()
		c.catalog = agyCatalog(proto.CombinationNotice)
		c.applyModel = func(_ string, params map[string]any) error {
			params["launcher"] = "claude"
			return nil
		}
		got := c.say(t, "/agy fix it")
		if got != RuntimeUnavailable(i18n.En, AgyRuntime) {
			t.Fatalf("substitution: %q", got)
		}
		if !slices.Equal(c.did, []string{"once", "apply"}) || len(c.started) != 0 {
			t.Fatalf("did %q started=%v", c.did, c.started)
		}
	})
	t.Run("start error", func(t *testing.T) {
		c := newCommandChat()
		c.resolved = agyResolved()
		c.catalog = agyCatalog(proto.CombinationAllowed)
		c.startErr = errors.New("node gone")
		got := c.say(t, "/agy fix it")
		if got != card("cannot_start", i18n.Args{"error": "node gone"}) {
			t.Fatalf("start error: %q", got)
		}
		if len(c.routes)+len(c.follows) != 0 {
			t.Fatalf("routes=%+v follows=%+v", c.routes, c.follows)
		}
	})
	t.Run("target abort", func(t *testing.T) {
		c := newCommandChat()
		c.targetErr = fmt.Errorf("%w: gone", ErrCommandAborted)
		if handled, _, err := c.run(t, everything, "/agy fix it"); !handled || !errors.Is(err, ErrCommandAborted) || len(c.said) != 0 {
			t.Fatalf("abort: handled=%v err=%v said=%q", handled, err, c.said)
		}
	})
}

func TestCommandAgyTargetErrorReplies(t *testing.T) {
	c := newCommandChat()
	c.targetErr = errors.New("the conversation is gone")
	if got := c.say(t, "/agy fix it"); got != "the conversation is gone" || len(c.did) != 0 {
		t.Fatalf("target error: %q did=%q", got, c.did)
	}
}

func TestCommandAgyReplyTargetAborted(t *testing.T) {
	c := newCommandChat()
	c.replyFound = true
	c.replyErr = ErrCommandAborted
	handled, _, err := c.run(t, everything, "/agy fix it")
	if !handled || !errors.Is(err, ErrCommandAborted) {
		t.Fatalf("handled=%v err=%v, want ErrCommandAborted", handled, err)
	}
	if len(c.said) != 0 || len(c.did) != 0 {
		t.Fatalf("abort must not reply or start: said=%q did=%q", c.said, c.did)
	}
}
