//go:build !persona_without_lark && !persona_core_only

package syncsucc_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr/botguard"
	"github.com/nwverse/persona/server/internal/extmgr/syncsucc"
)

// Exercise the actual PostgreSQL commit. A failed test or a graceful rollback in
// the helper must never count as an abrupt exit at the requested boundary.
func TestBotTransferCrash(t *testing.T) {
	if stop := os.Getenv("BOT_TRANSFER_STOP"); stop != "" {
		var url string
		if err := json.NewDecoder(os.Stdin).Decode(&url); err != nil {
			t.Fatal(err)
		}
		st, err := db.Open(t.Context(), url, db.ManagerSet)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		changeBot(t, st, func(at string) {
			if stop != at {
				return
			}
			p, err := os.FindProcess(os.Getpid())
			if err != nil {
				t.Fatal(err)
			}
			os.Stdout.WriteString("reached " + at + "\n")
			if err = p.Kill(); err != nil {
				t.Fatal(err)
			}
		})
		t.Fatal("missed crash point")
	}
	st := successorStore(t)
	if err := st.PutSetting(t.Context(), "bots.feishu.state", json.RawMessage(`{"current":{"kind":"main"},"seen":["once"],"cards":{"old":{}}}`)); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"transfer", "return"} {
		for _, stop := range []string{"before", "locked", "converted", "written", "committed"} {
			t.Run(dir+"/"+stop, func(t *testing.T) {
				held := st.hand(t)
				cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestBotTransferCrash$")
				cmd.Env = []string{"BOT_TRANSFER_STOP=" + stop, "PERSONA_LOCAL_NODE=0", "HOME=" + t.TempDir()}
				url, _ := json.Marshal(st.url)
				cmd.Stdin = strings.NewReader(string(url))
				out, err := cmd.CombinedOutput()
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != -1 || !strings.Contains(string(out), "reached "+stop) {
					t.Fatalf("helper at %s: %v %s", stop, err, out)
				}
				got := st.hand(t)
				if stop == "committed" {
					if got.Owner == held.Owner || got.Generation != held.Generation+1 {
						t.Fatalf("owner did not change once: %v", got)
					}
				} else if got != held {
					t.Fatalf("partial commit: %v -> %v", held, got)
				}
				var shared struct {
					Seen map[string][]string
					Asks []any
				}
				var native struct {
					Seen  []string
					Cards map[string]any
				}
				var prefs map[string]struct{ Target json.RawMessage }
				for key, dst := range map[string]any{"channels.state": &shared, "channels": &prefs, "bots.feishu.state": &native} {
					if _, err := st.Setting(t.Context(), key, dst); err != nil {
						t.Fatal(err)
					}
				}
				assigned := got.Owner == capabilitywire.OwnerExtension
				if assigned != (got.Extension == "lark") || assigned != (len(prefs["feishu"].Target) > 0) || assigned != slices.Equal(shared.Seen["feishu"], []string{"once"}) || !slices.Equal(native.Seen, []string{"once"}) {
					t.Fatalf("torn owner and chat: %v %+v %+v", got, shared, native)
				}
				if (dir == "transfer" && stop != "committed") != (len(native.Cards) > 0) {
					t.Fatal("wrong card generation")
				}
			})
			if t.Failed() {
				return
			}
		}
	}
}

func changeBot(t *testing.T, st *db.DB, cut func(string)) {
	ctx := t.Context()
	rule := syncsucc.NewRule(capabilitywire.SuccessorDecl{
		Capability:     "lark.bot",
		Point:          "channel",
		ExtensionID:    "lark",
		ContributionID: channel.Feishu,
	})
	held, err := st.CapabilityTenure(ctx, "lark.bot")
	if err != nil {
		t.Fatal(err)
	}
	to := capabilitywire.OwnerExtension
	if held.Owner == to {
		to = capabilitywire.OwnerBuiltin
	}
	_, _, convert, err := botport.PrepareTransfer(ctx, nil, func(context.Context) (string, error) { return "lark", nil })
	if err != nil {
		t.Fatal(err)
	}
	plan := func(raw map[string]json.RawMessage, owner capabilitywire.Owner, next func() (int64, error)) (map[string]any, error) {
		values, err := convert(raw, owner, next)
		if err == nil {
			cut("converted")
		}
		return values, err
	}
	cut("before")
	_, err = rule.Switch(ctx, st, "channel", held, to, func(tx pgx.Tx) error {
		cut("locked")
		if err := botguard.Move(ctx, st, plan, to, "cli_example")(tx); err != nil {
			return err
		}
		cut("written")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cut("committed")
}
