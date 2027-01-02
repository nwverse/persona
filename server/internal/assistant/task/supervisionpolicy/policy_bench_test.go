package supervisionpolicy

// Hot-path benchmarks for supervision policy selection and param writing.
// The host is a stateless value (no call log, no counters), and every iteration
// uses the same immutable inputs or a fresh params map, so iterations carry no
// state into one another.

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type rapidPolicyBenchSettings struct{}

func (rapidPolicyBenchSettings) SupMain() string              { return main }
func (rapidPolicyBenchSettings) SupMainMachine() string       { return home }
func (rapidPolicyBenchSettings) SupMachine() string           { return home }
func (rapidPolicyBenchSettings) SupBackground() string        { return bg }
func (rapidPolicyBenchSettings) SupBackgroundMachine() string { return home }
func (rapidPolicyBenchSettings) SupPolicyFor(role supervisionrole.Role) string {
	return "policy " + word(role)
}

type rapidPolicyBenchHost struct {
	busy bool
}

func (h rapidPolicyBenchHost) Session(_ context.Context, machine, id string) (proto.Session, bool) {
	c := proto.Session{MachineID: machine, SessionID: id, Assistant: true}
	if h.busy {
		c.Status = proto.StatusWorking
	}
	return c, id != ""
}

func (rapidPolicyBenchHost) Settings(context.Context) Settings { return rapidPolicyBenchSettings{} }

func (rapidPolicyBenchHost) SupervisionRoleOf(context.Context, string) supervisionrole.Role {
	return supervisionrole.RoleSide()
}

func (rapidPolicyBenchHost) SideFacts(context.Context, string, string) (bool, bool, error) {
	return true, false, nil
}

func (rapidPolicyBenchHost) SameMachine(a, b string) bool { return a == b }

func (rapidPolicyBenchHost) DirectionTarget(context.Context, Settings, string) (string, bool) {
	return home, false
}

func (rapidPolicyBenchHost) BackgroundRole(context.Context, string, string) (bool, bool) {
	return false, false
}

func (rapidPolicyBenchHost) ConversationIdentity(context.Context, string, string) (ConversationIdentity, error) {
	return ConversationIdentity{}, nil
}

func (rapidPolicyBenchHost) RecordSupervisionRole(context.Context, string, string, supervisionrole.Role) error {
	return nil
}

func (rapidPolicyBenchHost) WorkingSupervisionRole(context.Context, string, string) (supervisionrole.Role, bool) {
	return supervisionrole.RoleSide(), false
}

func (rapidPolicyBenchHost) DirectionNotesForSend(_ context.Context, _ string, _ bool, role supervisionrole.Role) (string, supervisionrole.Role, error) {
	return "", role, nil
}

func (rapidPolicyBenchHost) NodeAnnounced(string, string) bool { return false }

func (rapidPolicyBenchHost) ToneRevision(context.Context) assistantwire.ToneRevision { return 0 }

func (rapidPolicyBenchHost) ResolveTone(context.Context, string, bool, tonecards.Session) (ToneResolution, bool) {
	return ToneResolution{}, true
}

func (rapidPolicyBenchHost) AgentCallTarget(context.Context, string, string, string, string) (AgentCallTarget, bool, error) {
	return AgentCallTarget{}, false, nil
}

var (
	rapidPolicyTextSink string
	rapidPolicyErrSink  error
)

func BenchmarkRapidSupervisionPolicyInstructions(b *testing.B) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		host rapidPolicyBenchHost
	}{
		{"idle_side", rapidPolicyBenchHost{}},
		{"busy_legacy", rapidPolicyBenchHost{busy: true}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			comp := New(tc.host)
			rapidPolicyTextSink, rapidPolicyErrSink = comp.Instructions(ctx, home, "side-1") // warm up prompt templates
			b.ReportAllocs()
			for b.Loop() {
				rapidPolicyTextSink, rapidPolicyErrSink = comp.Instructions(ctx, home, "side-1")
			}
			if rapidPolicyErrSink != nil || rapidPolicyTextSink == "" {
				b.Fatalf("Instructions = %q, %v", rapidPolicyTextSink, rapidPolicyErrSink)
			}
		})
	}
}

func BenchmarkRapidSupervisionPolicyPutInstructions(b *testing.B) {
	ctx := context.Background()
	comp := New(rapidPolicyBenchHost{})
	for _, tc := range []struct {
		name  string
		level string
	}{
		{"plain", ""},
		{"code_mode_read", string(assistantwire.CodeModeLevelRead)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			warm := map[string]any{
				"supervision_instructions": "stale",
				"supervision_role":         "main",
				"style_instructions":       "stale",
			}
			if err := comp.PutInstructions(ctx, home, "side-1", warm, nil, tc.level); err != nil { // warm up
				b.Fatalf("PutInstructions: %v", err)
			}
			b.ReportAllocs()
			for b.Loop() {
				p := map[string]any{
					"supervision_instructions": "stale",
					"supervision_role":         "main",
					"style_instructions":       "stale",
				}
				if err := comp.PutInstructions(ctx, home, "side-1", p, nil, tc.level); err != nil {
					b.Fatalf("PutInstructions: %v", err)
				}
				rapidPolicyTextSink, _ = p["supervision_instructions"].(string)
			}
			if rapidPolicyTextSink == "" {
				b.Fatal("PutInstructions left no policy")
			}
		})
	}
}
