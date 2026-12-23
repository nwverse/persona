package integration_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A visitor's turn the manager or their computer refuses reaches the channel's extension as a text for the visitor, over
// the manager's own connection: a launcher that cannot hold their session, a computer too old, one that answers that the
// session is someone else's, and records that cannot be read. Nothing in it names the owner's computer, launcher or session.
func TestVisitorsRefusedTurnIsAnsweredWithAReasonForThem(t *testing.T) {
	w := newVisitorWorld(t)
	w.hub.fleetTestHub.mu.Lock()
	w.hub.launchers["server"] = append(w.hub.launchers["server"], proto.Launcher{Name: "opencode", Source: "opencode", Agent: "opencode", Assistant: true,
		PermissionModes: proto.PermissionModeSetOf("default", "bypassPermissions")})
	w.hub.fleetTestHub.mu.Unlock()
	must(t, w.db.PutSetting(t.Context(), "execution.discovered_opt_in", map[string]any{"initialized": true, "version": 1, "enabled": []proto.DiscoveredOptInEntry{
		{Machine: "server", Launcher: "opencode", Enabled: true}}}))
	devices := busDevices{stale410Devices{menuDevices{&fleetTestDevices{hub: w.hub.fleetTestHub}}}, w.hub}
	on := func(launcher string) {
		must(t, w.db.PutSetting(t.Context(), models.ModelRecordKey(models.PurposeLarkxGuest), models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher." + launcher}}))
	}
	mismatch := &rpc.Error{Code: "visitor_session_mismatch", Message: "session owner-main on server belongs to another conversation"}
	for _, c := range []struct {
		name, launcher, key string
		devices             assistant.Devices
		setup               func()
	}{
		{"a launcher that cannot hold it", "opencode", "_launcher", piVisitorDevices{devices}, nil},
		{"a computer too old", "claude", "_outdated", noVisitorIsolationBusDevices{busDevices: devices, old: "server"}, nil},
		{"a computer that says it is someone else's", "claude", "", piVisitorDevices{devices}, func() {
			w.hub.on(nil, func(method, _ string) error {
				return map[bool]error{true: mismatch}[method == assistant.DeviceAssistantSend]
			})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			on(c.launcher)
			if c.setup != nil {
				c.setup()
			}
			peer := overBusWithDevices(w, c.devices)
			for lang, question := range map[i18n.Lang]string{i18n.En: "How is the project?", i18n.ZhHans: "项目怎么样了？", i18n.Ja: "プロジェクトはどうですか？"} {
				sender := "ou_" + string(lang) + c.key
				err := peer.Call(t.Context(), assistantwire.MethodLarkxDMGuest, assistantwire.LarkxDMGuestTurn{
					RequestID: assistantwire.LarkxDMRequestID("req_" + sender), MessageID: "om_1", ChatID: assistantwire.LarkxDMRequestChatID("oc_" + sender), SenderID: assistantwire.LarkxDMSenderID(sender),
					Question: question, Mode: "auto", Review: "rules", FullSession: true, MaxAnswer: 500, IdleHours: 24, ExpiresAt: time.Now().Add(time.Hour)}, nil)
				var told *rpc.Error
				if !errors.As(err, &told) || told.Code != "guest_start_refused" || told.Message != i18n.T(lang, "assistant-feishu.larkx_dm_start_refused"+c.key) {
					t.Errorf("%s: told %v", lang, err)
					continue
				}
				raw, _ := json.Marshal(told)
				if slices.ContainsFunc([]string{"server", "owner-main", c.launcher + `"`, "claude", "/home", "picks its own", "capability"}, func(private string) bool { return strings.Contains(string(raw), private) }) {
					t.Errorf("%s: the answer names something of the owner's: %s", lang, raw)
				}
			}
		})
	}
}
