package codexhistory

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
)

func writeZstRollout(t *testing.T, path, content string) {
	t.Helper()
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	if err := os.WriteFile(path, enc.EncodeAll([]byte(content), nil), 0o600); err != nil {
		t.Fatal(err)
	}
}

func sessionMetaLine(id, parent string) string {
	if parent != "" {
		return fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"parent_thread_id":%q,"cwd":"/tmp"}}`+"\n", id, parent)
	}
	return fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":"/tmp"}}`+"\n", id)
}

func TestVerifyOpaqueRolloutAbsentErrorsAndMatches(t *testing.T) {
	const (
		rawTarget = "11111111-2222-4333-8444-555555555555"
		rawOther  = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	)
	legacy := filepath.Join(t.TempDir(), ".codex-legacy")
	home := filepath.Join(t.TempDir(), ".codex-ext")
	id := codexhome.SourceID(home, rawTarget, legacy)

	// Absent home directory is confirmed absent.
	if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, id, nil); !absent || exists {
		t.Fatalf("absent home = (absent=%t, exists=%t), want (true, false)", absent, exists)
	}

	// Non-directory home fails closed.
	if err := os.WriteFile(home, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, id, nil); absent || !exists {
		t.Fatalf("non-dir home = (absent=%t, exists=%t), want (false, true)", absent, exists)
	}
	if err := os.Remove(home); err != nil {
		t.Fatal(err)
	}

	// Empty readable home confirms absent.
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, id, nil); !absent || !exists {
		t.Fatalf("empty home = (absent=%t, exists=%t), want (true, true)", absent, exists)
	}

	// Unreadable sessions (non-dir ENOTDIR) fails closed even though home root is stat-able.
	sessionsPath := filepath.Join(home, "sessions")
	if err := os.WriteFile(sessionsPath, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, id, nil); absent || !exists {
		t.Fatalf("non-dir sessions = (absent=%t, exists=%t), want (false, true)", absent, exists)
	}
	if err := os.Remove(sessionsPath); err != nil {
		t.Fatal(err)
	}

	// Unreadable archived_sessions (non-dir ENOTDIR) fails closed.
	archivedPath := filepath.Join(home, "archived_sessions")
	if err := os.WriteFile(archivedPath, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, id, nil); absent || !exists {
		t.Fatalf("non-dir archived_sessions = (absent=%t, exists=%t), want (false, true)", absent, exists)
	}
	if err := os.Remove(archivedPath); err != nil {
		t.Fatal(err)
	}

	// Unrelated readable rollout with real session_meta passes; matching rollout in sessions/ or archived_sessions/ fails closed.
	dayDir := filepath.Join(sessionsPath, "2026", "01", "01")
	if err := os.MkdirAll(dayDir, 0o700); err != nil {
		t.Fatal(err)
	}
	otherFile := filepath.Join(dayDir, "rollout-2026-01-01T00-00-00-"+rawOther+".jsonl")
	if err := os.WriteFile(otherFile, []byte(sessionMetaLine(rawOther, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, id, nil); !absent || !exists {
		t.Fatalf("unrelated rollout = (absent=%t, exists=%t), want (true, true)", absent, exists)
	}

	targetFile := filepath.Join(dayDir, "rollout-2026-01-01T00-00-01-"+rawTarget+".jsonl")
	if err := os.WriteFile(targetFile, []byte(sessionMetaLine(rawTarget, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, id, nil); absent || !exists {
		t.Fatalf("matching sessions rollout = (absent=%t, exists=%t), want (false, true)", absent, exists)
	}
	if err := os.Remove(targetFile); err != nil {
		t.Fatal(err)
	}

	// Real zstd-compressed archived rollout: unrelated passes, matching fails closed, corrupt fails closed.
	if err := os.MkdirAll(archivedPath, 0o700); err != nil {
		t.Fatal(err)
	}
	archivedOther := filepath.Join(archivedPath, "rollout-2026-01-01T00-00-00-"+rawOther+".jsonl.zst")
	writeZstRollout(t, archivedOther, sessionMetaLine(rawOther, ""))
	if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, id, nil); !absent || !exists {
		t.Fatalf("unrelated zst archived rollout = (absent=%t, exists=%t), want (true, true)", absent, exists)
	}
	if err := os.Remove(archivedOther); err != nil {
		t.Fatal(err)
	}

	archivedTarget := filepath.Join(archivedPath, "rollout-2026-01-01T00-00-01-"+rawTarget+".jsonl.zst")
	writeZstRollout(t, archivedTarget, sessionMetaLine(rawTarget, ""))
	if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, id, nil); absent || !exists {
		t.Fatalf("matching zst archived rollout = (absent=%t, exists=%t), want (false, true)", absent, exists)
	}
	if err := os.Remove(archivedTarget); err != nil {
		t.Fatal(err)
	}

	corruptZst := filepath.Join(archivedPath, "rollout-2026-01-01T00-00-02-"+rawOther+".jsonl.zst")
	if err := os.WriteFile(corruptZst, []byte("not-valid-zstd"), 0o600); err != nil {
		t.Fatal(err)
	}
	if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, id, nil); absent || !exists {
		t.Fatalf("corrupt zst rollout = (absent=%t, exists=%t), want (false, true)", absent, exists)
	}
	if err := os.Remove(corruptZst); err != nil {
		t.Fatal(err)
	}

	// Permission-denied subdirectories and rollout files fail closed on Unix non-root.
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		if err := os.Chmod(dayDir, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dayDir, 0o700) })
		if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, id, nil); absent || !exists {
			t.Fatalf("chmod 000 dayDir = (absent=%t, exists=%t), want (false, true)", absent, exists)
		}
		if err := os.Chmod(dayDir, 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.Chmod(otherFile, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(otherFile, 0o600) })
		if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, id, nil); absent || !exists {
			t.Fatalf("chmod 000 rollout file = (absent=%t, exists=%t), want (false, true)", absent, exists)
		}
		if err := os.Chmod(otherFile, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// Round 2 P0 #2: Stop proof must read real rollout headers without consulting MetaCache negative
// entries, trust valid header thread identity over continuation filename prefixes, and fail closed
// on read errors, truncated/corrupt headers, or indeterminate continuation files.
func TestVerifyOpaqueRolloutAbsentStrictHeadersContinuationAndNegativeCache(t *testing.T) {
	const (
		rawParent = "11111111-2222-4333-8444-555555555555"
		rawChild  = "22222222-3333-4444-8555-666666666666"
		rawOther  = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	)
	legacy := filepath.Join(t.TempDir(), ".codex-legacy")
	home := filepath.Join(t.TempDir(), ".codex-ext")
	dayDir := filepath.Join(home, "sessions", "2026", "01", "01")
	if err := os.MkdirAll(dayDir, 0o700); err != nil {
		t.Fatal(err)
	}
	parentID := codexhome.SourceID(home, rawParent, legacy)
	childID := codexhome.SourceID(home, rawChild, legacy)
	otherID := codexhome.SourceID(home, rawOther, legacy)

	// 1. Continuation file with valid child header: authoritative identity is rawChild, NOT rawParent.
	contPath := filepath.Join(dayDir, "rollout-2026-01-01T00-00-00-"+rawParent+"_"+rawChild+".jsonl")
	if err := os.WriteFile(contPath, []byte(sessionMetaLine(rawChild, rawParent)), 0o600); err != nil {
		t.Fatal(err)
	}
	// Poison a MetaCache with a negative entry at the exact same (size, mtime) to confirm strict
	// stop verification never trusts ordinary metadata negative caching.
	st, err := os.Stat(contPath)
	if err != nil {
		t.Fatal(err)
	}
	cache := NewMetaCache()
	cache.KeepNegative(contPath, st.Size(), st.ModTime())
	if _, _, ok := cache.Inspect(contPath, rawParent, st, time.Now(), 0); ok {
		t.Fatal("precondition failed: expected negative MetaCache entry to hide continuation file")
	}

	if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, childID, nil); absent || !exists {
		t.Fatalf("continuation matching child header = (absent=%t, exists=%t), want (false, true)", absent, exists)
	}
	if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, parentID, nil); !absent || !exists {
		t.Fatalf("continuation with valid child header must not match parent prefix: got (absent=%t, exists=%t), want (true, true)", absent, exists)
	}
	if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, otherID, nil); !absent || !exists {
		t.Fatalf("continuation for unrelated probe = (absent=%t, exists=%t), want (true, true)", absent, exists)
	}

	// 2. Continuation file with missing/non-session_meta header is indeterminate -> fail closed for all IDs.
	if err := os.WriteFile(contPath, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, probe := range []string{childID, parentID, otherID} {
		if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, probe, nil); absent || !exists {
			t.Fatalf("indeterminate continuation without session_meta for %s = (absent=%t, exists=%t), want (false, true)", probe, absent, exists)
		}
	}

	// 3. Continuation file with truncated (in-progress, no newline) header -> fail closed.
	if err := os.WriteFile(contPath, []byte(`{"type":"session_meta","payload":{"id":"`+rawChild), 0o600); err != nil {
		t.Fatal(err)
	}
	if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, childID, nil); absent || !exists {
		t.Fatalf("truncated continuation header = (absent=%t, exists=%t), want (false, true)", absent, exists)
	}
	if err := os.Remove(contPath); err != nil {
		t.Fatal(err)
	}

	// 4. Plain filename whose real header names a different thread: header wins over filename.
	plainMismatch := filepath.Join(dayDir, "rollout-2026-01-01T00-00-01-"+rawOther+".jsonl")
	if err := os.WriteFile(plainMismatch, []byte(sessionMetaLine(rawChild, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, childID, nil); absent || !exists {
		t.Fatalf("plain rollout whose header names child = (absent=%t, exists=%t), want (false, true)", absent, exists)
	}
	if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, otherID, nil); !absent || !exists {
		t.Fatalf("plain rollout whose header proves child must not match filename other: got (absent=%t, exists=%t), want (true, true)", absent, exists)
	}

	// 5. Truncated / corrupt plain rollout fails closed (even when filename is unrelated).
	if err := os.WriteFile(plainMismatch, []byte("not-json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, childID, nil); absent || !exists {
		t.Fatalf("corrupt plain rollout = (absent=%t, exists=%t), want (false, true)", absent, exists)
	}
	if err := os.WriteFile(plainMismatch, []byte(`{"type":"session_meta"`), 0o600); err != nil {
		t.Fatal(err)
	}
	if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, childID, nil); absent || !exists {
		t.Fatalf("truncated plain rollout = (absent=%t, exists=%t), want (false, true)", absent, exists)
	}

	// 6. Round 3 P0 #2: Valid JSON session_meta with malformed non-identity field (e.g. cwd: 123)
	// must still extract real payload.id instead of falling back to the unrelated plain filename.
	malformedCwd := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":123}}`+"\n", rawChild)
	if err := os.WriteFile(plainMismatch, []byte(malformedCwd), 0o600); err != nil {
		t.Fatal(err)
	}
	if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, childID, nil); absent || !exists {
		t.Fatalf("session_meta with malformed cwd matching child = (absent=%t, exists=%t), want (false, true)", absent, exists)
	}
	if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, otherID, nil); !absent || !exists {
		t.Fatalf("session_meta with malformed cwd proving child must not match filename other: got (absent=%t, exists=%t), want (true, true)", absent, exists)
	}

	// 7. Round 3 P0 #2: session_meta with missing, non-string, or non-UUID payload.id, non-string
	// type, or non-object JSON literal (null) must fail closed without falling back to plain filename.
	for _, bad := range []string{
		`{"type":"session_meta","payload":{}}` + "\n",
		`{"type":"session_meta","payload":{"id":123}}` + "\n",
		`{"type":"session_meta","payload":{"id":"not-a-uuid"}}` + "\n",
		`{"type":"session_meta","payload":null}` + "\n",
		`{"type":123,"payload":{"id":"` + rawChild + `"}}` + "\n",
		"null\n",
	} {
		if err := os.WriteFile(plainMismatch, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if absent, exists := VerifyOpaqueRolloutAbsent(home, legacy, childID, nil); absent || !exists {
			t.Fatalf("malformed header %q = (absent=%t, exists=%t), want (false, true)", bad, absent, exists)
		}
	}
}
