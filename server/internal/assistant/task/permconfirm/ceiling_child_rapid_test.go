package permconfirm

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// Whatever the caller and the request are, a child that may start does no more than its caller may now: one of a
// read-only or planning caller is named plan mode. What was admitted and still fits is never refused.
func TestRapidChildStaysWithinItsCaller(t *testing.T) {
	check := func(t rapid.TB, parent string, ro bool, limit, capability, admitted, sent string, named, namesMode bool) {
		params := map[string]any{}
		if named {
			params["permission_mode"] = sent
		}
		err := CheckChildParams(proto.Session{PermissionMode: parent}, assistantwire.ResolvedLaunchWire{Capability: limit}, ro, nil, namesMode,
			assistantwire.ResolvedLaunchWire{Capability: capability, LegacyMode: admitted}, params)

		readonlyCaller := ro || limit == "readonly"
		restricted := readonlyCaller || parent == proto.ModePlan
		rank, known := dispatchcap.PermissionModeRank(admitted)
		parentRank, listed := dispatchcap.PermissionModeRank(parent)
		if err == nil {
			switch {
			case named && sent != admitted || !named && namesMode:
				t.Fatal("started in a mode that was not admitted")
			case restricted && (!named || sent != proto.ModePlan):
				t.Fatal("nothing holds the child of a restricted caller")
			case readonlyCaller && capability != "readonly":
				t.Fatal("a read-only caller started a child that may write")
			case listed && rank > parentRank || limit == "workspace" && capability == "full":
				t.Fatal("the child may do more than its caller")
			}
			return
		}
		fits := known && (named && sent == admitted || !named && !namesMode) && (!listed || rank <= parentRank) &&
			(limit != "workspace" || capability != "full")
		if fits && !restricted {
			t.Fatalf("refused a child within its caller: %v", err)
		}
		if fits && named && admitted == proto.ModePlan && (!readonlyCaller || capability == "readonly") {
			t.Fatalf("refused a plan mode child of a restricted caller: %v", err)
		}
	}

	// A read-only child on an Agent that takes no mode, from a caller that is read-only whatever its session row says.
	check(t, proto.ModeBypass, true, "", "readonly", proto.ModePlan, "", false, false)

	rapid.Check(t, func(t *rapid.T) {
		modes := rapid.SampledFrom([]string{"", "unknown", proto.ModePlan, proto.ModeDefault, "acceptEdits", "auto", proto.ModeBypass})
		admitted := modes.Draw(t, "admitted")
		sent := admitted
		if rapid.Bool().Draw(t, "other mode sent") {
			sent = modes.Draw(t, "sent")
		}
		check(t, modes.Draw(t, "parent"), rapid.Bool().Draw(t, "read-only"),
			rapid.SampledFrom([]string{"", "readonly", "workspace", "full"}).Draw(t, "limit"),
			rapid.SampledFrom([]string{"readonly", "workspace", "full"}).Draw(t, "capability"),
			admitted, sent, rapid.Bool().Draw(t, "named"), rapid.Bool().Draw(t, "launcher takes it"))
	})
}
