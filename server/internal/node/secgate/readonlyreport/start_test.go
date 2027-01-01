package readonlyreport

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/node/machineops"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestReadOnlyCodexArgumentsRejectConflicts(t *testing.T) {
	launch := NewLaunch(new(machineops.ManagedLaunchers), t.TempDir(), "", nil)
	for _, args := range [][]string{
		{"--full-auto"}, {"--dangerously-bypass-approvals-and-sandbox"}, {"--yolo"}, {"--approve-for-me"},
		{"--sandbox", "workspace-write"}, {"--sandbox=workspace-write"},
		{"-s", "workspace-write"}, {"-sworkspace-write"}, {"-s=workspace-write"},
		{"--ask-for-approval", "never"}, {"--ask-for-approval=never"},
		{"-a", "never"}, {"-anever"}, {"-a=never"},
		{"-c", "sandbox_mode=workspace-write"}, {"--config=default_permissions=:workspace"},
		{"-c", "approval_policy=on-request"}, {"-c", "permissions.custom.network.enabled=false"},
	} {
		t.Run(args[0], func(t *testing.T) {
			argv := append([]string{"codex"}, args...)
			original := slices.Clone(argv)
			if _, err := launch.CodexArgs("codex", argv, "plan"); err == nil {
				t.Fatalf("read-only start accepted conflicting arguments: %q", argv)
			} else {
				var refused *rpc.Error
				var data struct{ Delivered string }
				if !errors.As(err, &refused) || refused.Code != "readonly_unsupported" || json.Unmarshal(refused.Data, &data) != nil || data.Delivered != "none" {
					t.Fatalf("conflict: %v (%v)", err, data)
				}
			}
			if !slices.Equal(argv, original) {
				t.Fatalf("validation changed launcher arguments: %q", argv)
			}
			for _, mode := range []string{"", "default", "acceptEdits", "bypassPermissions"} {
				got, err := launch.CodexArgs("codex", argv, mode)
				if err != nil || !slices.Equal(got, original) {
					t.Fatalf("mode %q changed launcher arguments: %q (%v)", mode, got, err)
				}
			}
		})
	}
}
