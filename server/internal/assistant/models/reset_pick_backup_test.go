package models

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// resetHost is profileHost with the computer a pick is made on.
type resetHost struct{ profileHost }

func (resetHost) ConversationMachine(_ context.Context, _, machine string) string { return machine }

// Clearing the pick of a switched conversation that follows the default never writes the default's backup: a backup
// stands in while the default is away or over its limit, and written into the conversation it would stay after the
// default comes back. A removed launcher does not come back: its conversations go to whatever the default runs on now.
func TestResetLogicalPickNeverWritesABackupOfTheDefault(t *testing.T) {
	for name, tc := range map[string]struct {
		listed     []string
		limited    bool // the default is over its limit
		segment    string
		want       string
		wantPruned string // the same while the segment's launcher is being removed
	}{
		"the default it runs is not listed": {listed: []string{"shell-backup"}, segment: "shell-main", want: "shell-main", wantPruned: "shell-backup"},
		"it runs another one":               {listed: []string{"shell-backup", "shell-other"}, segment: "shell-other", want: "shell-other", wantPruned: "shell-backup"},
		"the default is over its limit":     {listed: []string{"shell-main", "shell-backup", "shell-other"}, limited: true, segment: "shell-other", want: "shell-main", wantPruned: "shell-backup"},
		"the default runs":                  {listed: []string{"shell-main", "shell-backup", "shell-other"}, segment: "shell-other", want: "shell-main", wantPruned: "shell-main"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f := newFakeHub().withMachine()
			f.launcherList = []proto.Launcher{{Name: "claude"}}
			for _, n := range tc.listed {
				f.launcherList = append(f.launcherList, proto.Launcher{Name: n, Source: "zshrc", Agent: "claude"})
			}
			c := newTestService(t, f)
			c.host = resetHost{profileHost{f}}
			backups := []assistantwire.PurposeFallbackBinding{{Provider: "launcher.shell-backup"}}
			if err := c.PutSetting(ctx, ModelRecordKey("assistant"), ModelRecord{
				Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.shell-main"}, Fallbacks: &backups,
			}); err != nil {
				t.Fatal(err)
			}
			if tc.limited {
				for i, reply := range []string{"reply-1", "reply-2"} { // one alone does not count
					c.PurposeHealthState().RecordObservedFailure(PurposeHealthKey{Purpose: "assistant", Provider: "launcher.shell-main"},
						assistantwire.PurposeFailureRateLimit, "upstream rate limited (429)", reply, time.Now().Add(time.Duration(i-1)*5*time.Second), nil)
				}
			}
			engine := func(string) (string, error) { return "claude", nil }
			got := c.ResetLogicalPick(ctx, "assistant", true, "server", "server", tc.segment, "claude", "claude", "shell:"+tc.segment, engine)
			if got.Launcher != tc.want {
				t.Errorf("reset wrote %s, want %s", got.Launcher, tc.want)
			}
			got = c.ResetLogicalPick(withRemovedLauncherPrune(ctx), "assistant", true, "server", "server", tc.segment, "claude", "claude", "shell:"+tc.segment, engine)
			if got.Launcher != tc.wantPruned {
				t.Errorf("reset while its launcher is removed wrote %s, want %s", got.Launcher, tc.wantPruned)
			}
		})
	}
}
