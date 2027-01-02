package panebind_test

// Trigger-based property checks for the W9-A6 rules sunk into panebind.
// They use no time.Sleep and run with a small check budget so -race stays fast.

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestRapidChannelEnvHashOrderIndependent(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 12).Draw(t, "keys")
		env := map[string]string{}
		for i := 0; i < n; i++ {
			k := rapid.StringMatching(`[A-Z_]{2,12}`).Draw(t, "k") + strconv.Itoa(i)
			v := rapid.StringMatching(`[A-Za-z0-9_./:-]{0,24}`).Draw(t, "v")
			env[k] = v
		}
		h1 := panebind.ChannelEnvHash(env)
		h2 := panebind.ChannelEnvHash(env)
		if h1 != h2 || len(h1) != 12 {
			t.Fatalf("hash not stable/bounded: %q %q", h1, h2)
		}
		for k := range env {
			without := make(map[string]string, len(env)-1)
			for kk, vv := range env {
				if kk != k {
					without[kk] = vv
				}
			}
			if len(without) > 0 && panebind.ChannelEnvHash(without) == h1 {
				t.Fatalf("hash unchanged after dropping %q", k)
			}
			break
		}
	})
}

func TestRapidProcLocksRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		major := uint32(rapid.IntRange(0, 1024).Draw(t, "major"))
		minor := uint32(rapid.IntRange(0, 1024).Draw(t, "minor"))
		ino := uint64(rapid.IntRange(1, 1<<40).Draw(t, "ino"))
		pid := rapid.SampledFrom([]int{-1, 1, rapid.IntRange(2, 65535).Draw(t, "pid")}).Draw(t, "holderPID")
		otherPID := rapid.IntRange(65536, 131071).Draw(t, "otherPID")
		line := fmt.Sprintf("123: FLOCK ADVISORY WRITE %d %x:%x:%d 0 EOF\n", pid, major, minor, ino)
		secondLine := fmt.Sprintf("124: FLOCK ADVISORY WRITE %d %x:%x:%d 0 EOF\n", otherPID, major, minor, ino)
		waiter := fmt.Sprintf("125: -> FLOCK ADVISORY WRITE 999 %x:%x:%d 0 EOF\n", major, minor, ino)
		readLock := fmt.Sprintf("126: FLOCK ADVISORY READ 888 %x:%x:%d 0 EOF\n", major, minor, ino)
		posixLock := fmt.Sprintf("127: POSIX ADVISORY WRITE 777 %x:%x:%d 0 EOF\n", major, minor, ino)
		badPID := fmt.Sprintf("128: FLOCK ADVISORY WRITE notapid %x:%x:%d 0 EOF\n", major, minor, ino)

		file, gotPID, ok := panebind.LockedFileWithPID([]byte(line))
		if !ok {
			t.Fatalf("valid lock line rejected: %q", line)
		}
		wantFile := panebind.NewLockFile(major, minor, ino)
		if file != wantFile || gotPID != pid {
			t.Fatalf("LockedFileWithPID = (%+v, %d), want (%+v, %d)", file, gotPID, wantFile, pid)
		}
		if f2, ok2 := panebind.LockedFile([]byte(line)); !ok2 || f2 != file {
			t.Fatalf("LockedFile = (%+v, %v), want (%+v, true)", f2, ok2, file)
		}
		if !panebind.LocksHasDevIno([]byte(line), major, minor, ino) {
			t.Fatal("LocksHasDevIno missed the parsed lock")
		}
		held := panebind.LocksHeld([]byte(line))
		if !held[wantFile] {
			t.Fatal("LocksHeld did not contain the lock")
		}

		// Non-held / non-FLOCK / non-WRITE / malformed lines must be rejected by LockedFileWithPID.
		for _, bad := range []string{waiter, readLock, posixLock, badPID} {
			if _, _, ok := panebind.LockedFileWithPID([]byte(bad)); ok {
				t.Fatalf("non-qualifying /proc/locks line accepted: %q", bad)
			}
		}

		// LockHoldersForFile collects only matching FLOCK WRITE holders in snapshot order and ignores noise.
		snapshot := []byte(waiter + readLock + line + posixLock + badPID + secondLine)
		holders := panebind.LockHoldersForFile(snapshot, wantFile)
		if !slices.Equal(holders, []int{pid, otherPID}) {
			t.Fatalf("LockHoldersForFile = %v, want [%d %d]", holders, pid, otherPID)
		}
		otherFile := panebind.NewLockFile(major, minor, ino+1)
		if got := panebind.LockHoldersForFile(snapshot, otherFile); len(got) != 0 {
			t.Fatalf("LockHoldersForFile(unmatched) = %v, want empty", got)
		}
	})
}

func TestRapidDirectForegroundAndSharedRawInvariants(t *testing.T) {
	const (
		parentID = "11111111-2222-4333-8444-555555555551"
		subID    = "aaaaaaaa-2222-4333-8444-555555555552"
		nestedID = "bbbbbbbb-2222-4333-8444-555555555553"
		normalID = "cccccccc-2222-4333-8444-555555555554"
	)
	root := t.TempDir()
	write := func(id, content string) {
		p := filepath.Join(root, "brain", id, filepath.FromSlash(panebind.TranscriptPath))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(parentID, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"parent"}`+"\n")
	write(normalID, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"normal"}`+"\n")
	write(subID, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", parentID))
	write(nestedID, fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=%s"}`+"\n", subID))

	openBrain := func(dir, id string) (*os.Root, error) {
		r, err := os.OpenRoot(dir)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return r.OpenRoot(filepath.Join("brain", id))
	}
	baseEnv := panebind.NewEnv(
		func(string) string { return root },
		func(_, parent string) (bool, map[string]bool) {
			switch parent {
			case parentID:
				return true, map[string]bool{subID: true}
			case subID:
				return true, map[string]bool{nestedID: true}
			default:
				return false, nil
			}
		},
		openBrain,
	)

	rapid.Check(t, func(t *rapid.T) {
		paneDirect := rapid.Bool().Draw(t, "paneDirect")
		otherDirect := rapid.Bool().Draw(t, "otherDirect")
		conv := rapid.SampledFrom([]string{parentID, normalID, subID, nestedID}).Draw(t, "conv")
		isSubOnDisk := conv == subID || conv == nestedID

		// Invariant 1 (exactly-one-direct-owner): AllowSharedRaw holds iff the conversation is a
		// built-in subagent on disk and strictly one of the two panes holds its direct foreground lock.
		wantAllow := isSubOnDisk && (paneDirect != otherDirect)
		if got := baseEnv.AllowSharedRaw(root, conv, paneDirect, otherDirect); got != wantAllow {
			t.Fatalf("AllowSharedRaw(conv=%s, paneDirect=%v, otherDirect=%v) = %v, want %v",
				conv, paneDirect, otherDirect, got, wantAllow)
		}

		// Invariant 2 (direct-foreground override across probe, reconcile, hook, nested parent, and cleared):
		env := baseEnv.WithDirectForeground(func(dir, c string) bool {
			return paneDirect && dir == root && c == subID
		})
		kind, sender := env.ProbeConversationWithSender(root, subID)
		if paneDirect {
			if kind != panebind.TranscriptNormal || sender != "" {
				t.Fatalf("direct foreground ProbeConversationWithSender = (%v, %q), want (TranscriptNormal, \"\")", kind, sender)
			}
			if got := env.ResolveSubagentParent(root, nestedID); got != subID {
				t.Fatalf("nested subagent parent under direct foreground subID = %q, want %q", got, subID)
			}
			if act, _ := panebind.DecideSubagentHook(env.InspectHookSubagent(subID, parentID, parentID), subID, parentID, parentID); act != panebind.HookNormal {
				t.Fatalf("direct foreground hook action = %v, want HookNormal", act)
			}
			if env.IsSubagentOfCleared(subID, map[string]bool{parentID: true}) {
				t.Fatal("direct foreground subID suppressed by cleared parentID")
			}
			if !env.IsSubagentOfCleared(subID, map[string]bool{subID: true}) {
				t.Fatal("direct foreground subID not suppressed when subID itself is cleared")
			}
			boundStart := rapid.SampledFrom([]panebind.Binding{{}, panebind.NewBinding(parentID, true, panebind.RawReports{})}).Draw(t, "boundStart")
			rep := panebind.NewRawReports(subID, rapid.SampledFrom([]string{"", subID}).Draw(t, "hookForDirect"))
			next, res, keep := env.ReconcileReports(rep, boundStart, nil)
			if res != subID || keep || !next.Verified() || next.VerifiedFor() != rep {
				t.Fatalf("direct foreground ReconcileReports(rep=%+v, bound=%+v) = (%+v, %q, keep=%v), want verified %q",
					rep, boundStart, next, res, keep, subID)
			}
		} else {
			if kind != panebind.TranscriptSubagent || sender != parentID {
				t.Fatalf("background subID ProbeConversationWithSender = (%v, %q), want (TranscriptSubagent, %q)", kind, sender, parentID)
			}
			if got := env.ResolveSubagentParent(root, nestedID); got != parentID {
				t.Fatalf("nested subagent parent without direct foreground = %q, want %q", got, parentID)
			}
			if !env.IsSubagentOfCleared(subID, map[string]bool{parentID: true}) {
				t.Fatal("background subID not suppressed by cleared parentID")
			}
			rep := panebind.NewRawReports(subID, rapid.SampledFrom([]string{"", parentID}).Draw(t, "hookForBg"))
			next, res, _ := env.ReconcileReports(rep, panebind.NewBinding(parentID, true, panebind.RawReports{}), nil)
			if res != parentID || !next.Verified() || next.VerifiedFor() != rep {
				t.Fatalf("background subID ReconcileReports(rep=%+v) = (%+v, %q), want verified %q", rep, next, res, parentID)
			}
		}
	})
}

func TestRapidPresenceConversationDisambiguation(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		id1 := rapid.StringMatching(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`).Draw(t, "id1")
		id2 := rapid.StringMatching(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`).Draw(t, "id2")
		if id1 == id2 {
			id2 = "00000000-0000-4000-8000-" + strings.Repeat("0", 11) + "1"
		}
		one := []string{"/x/presence/" + id1 + ".lock"}
		if got := panebind.PresenceConversation(one); got != id1 {
			t.Fatalf("single lock = %q want %q", got, id1)
		}
		two := []string{"/x/presence/" + id1 + ".lock", "/x/presence/" + id2 + ".lock"}
		if got := panebind.PresenceConversation(two); got != "" {
			t.Fatalf("two distinct locks = %q want empty", got)
		}
	})
}

func TestRapidIndexAfterBoundaries(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		seqs := rapid.SliceOfN(rapid.IntRange(0, 1000), 1, 40).Draw(t, "seqs")
		sorted := append([]int(nil), seqs...)
		for i := 1; i < len(sorted); i++ {
			for j := i; j > 0 && sorted[j] < sorted[j-1]; j-- {
				sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
			}
		}
		items := make([]proto.Item, len(sorted))
		for i, s := range sorted {
			items[i] = proto.Item{Seq: s}
		}
		at := rapid.IntRange(-1, 1001).Draw(t, "at")
		if panebind.Index(items, at) != firstIndex(sorted, at, true) {
			t.Fatalf("Index mismatch at %d seqs=%v", at, sorted)
		}
		if panebind.After(items, at) != firstIndex(sorted, at, false) {
			t.Fatalf("After mismatch at %d seqs=%v", at, sorted)
		}
	})
}

func firstIndex(sorted []int, at int, ge bool) int {
	for i, s := range sorted {
		if ge && s >= at {
			return i
		}
		if !ge && s > at {
			return i
		}
	}
	return len(sorted)
}
