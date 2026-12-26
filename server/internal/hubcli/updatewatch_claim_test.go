package hubcli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/upgrade"
)

// TestClaimWatchRollbackOrdinaryChecksJournal is P2-1: an ordinary (non-controlled) update still passes through
// CheckRollback("") instead of returning nil unconditionally. A missing journal is the normal no-attempt case and
// passes; an unreadable/damaged journal or any active controlled attempt (below or across the commit fence) fails
// closed; a retired resolved attempt no longer owns the program group and passes.
func TestClaimWatchRollbackOrdinaryChecksJournal(t *testing.T) {
	t.Parallel()

	t.Run("no journal passes", func(t *testing.T) {
		t.Parallel()
		journal := upgrade.InstallStateAt(t.TempDir())
		if err := claimWatchRollback(journal, ""); err != nil {
			t.Fatalf("ordinary update without a journal must pass: %v", err)
		}
	})

	t.Run("damaged journal fails closed", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		journal := upgrade.InstallStateAt(root)
		if err := os.MkdirAll(filepath.Join(root, "controlled-upgrade"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "controlled-upgrade", "attempt.json"), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := claimWatchRollback(journal, "")
		if !errors.Is(err, upgrade.ErrInstallState) {
			t.Fatalf("damaged journal err = %v, want ErrInstallState", err)
		}
	})

	t.Run("unreadable journal fails closed", func(t *testing.T) {
		t.Parallel()
		if os.Geteuid() == 0 {
			t.Skip("root bypasses directory permissions")
		}
		root := t.TempDir()
		dir := filepath.Join(root, "controlled-upgrade")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "attempt.json"), []byte(`{"version":1}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		err := claimWatchRollback(upgrade.InstallStateAt(root), "")
		if !errors.Is(err, upgrade.ErrInstallState) {
			t.Fatalf("unreadable journal err = %v, want ErrInstallState", err)
		}
	})

	for _, phase := range []string{"prepared", "quiesced", "rolling_back", "may_commit", "committed", "commit_unknown"} {
		t.Run("active "+phase+" fails closed", func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			journal := upgrade.InstallStateAt(root)
			intent, err := upgrade.NewSwitchIntent(upgrade.NewCandidateID(), filepath.Join(root, "backup"),
				[]string{"hub"}, []string{filepath.Join(root, "personad.prev")})
			if err != nil {
				t.Fatal(err)
			}
			id, err := journal.Begin(intent)
			if err != nil {
				t.Fatal(err)
			}
			switch phase {
			case "quiesced":
				// MarkQuiesced requires a nonempty cutover plan, which the external test package cannot build;
				// publish the same phase the transition would. CheckRollback treats every active phase alike.
				path := journal.DiagnosticPath()
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var record map[string]any
				if err := json.Unmarshal(raw, &record); err != nil {
					t.Fatal(err)
				}
				record["phase"] = "quiesced"
				updated, err := json.MarshalIndent(record, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, append(updated, '\n'), 0o600); err != nil {
					t.Fatal(err)
				}
			case "rolling_back":
				if _, err := journal.ClaimRollback(id); err != nil {
					t.Fatal(err)
				}
			case "may_commit", "committed", "commit_unknown":
				if err := journal.MarkMayCommit(id); err != nil {
					t.Fatal(err)
				}
				switch phase {
				case "committed":
					if err := journal.RecordCommitted(id); err != nil {
						t.Fatal(err)
					}
				case "commit_unknown":
					if err := journal.RecordCommitUnknown(id); err != nil {
						t.Fatal(err)
					}
				}
			}
			err = claimWatchRollback(journal, "")
			if !errors.Is(err, upgrade.ErrInstallState) {
				t.Fatalf("ordinary claim against active %s attempt err = %v, want ErrInstallState", phase, err)
			}
		})
	}

	t.Run("retired resolved attempt passes", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		journal := upgrade.InstallStateAt(root)
		intent, err := upgrade.NewSwitchIntent(upgrade.NewCandidateID(), filepath.Join(root, "backup"),
			[]string{"hub"}, []string{filepath.Join(root, "personad.prev")})
		if err != nil {
			t.Fatal(err)
		}
		id, err := journal.Begin(intent)
		if err != nil {
			t.Fatal(err)
		}
		// A commit confirmation retires the attempt through Resolve without a rollback receipt.
		if err := journal.MarkMayCommit(id); err != nil {
			t.Fatal(err)
		}
		if err := journal.RecordCommitted(id); err != nil {
			t.Fatal(err)
		}
		if err := journal.Resolve(id); err != nil {
			t.Fatal(err)
		}
		if err := claimWatchRollback(journal, ""); err != nil {
			t.Fatalf("retired attempt must not block an ordinary update: %v", err)
		}
	})

	t.Run("controlled attempt still uses fenced claim", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		journal := upgrade.InstallStateAt(root)
		intent, err := upgrade.NewSwitchIntent(upgrade.NewCandidateID(), filepath.Join(root, "backup"),
			[]string{"hub"}, []string{filepath.Join(root, "personad.prev")})
		if err != nil {
			t.Fatal(err)
		}
		id, err := journal.Begin(intent)
		if err != nil {
			t.Fatal(err)
		}
		if err := journal.MarkMayCommit(id); err != nil {
			t.Fatal(err)
		}
		if err := journal.RecordCommitted(id); err != nil {
			t.Fatal(err)
		}
		if err := claimWatchRollback(journal, id.String()); !errors.Is(err, upgrade.ErrInstallState) {
			t.Fatalf("fence-crossed controlled claim err = %v, want ErrInstallState", err)
		}
	})
}

// legacyClaimWatchRollback is the gate as it was before the shared recovery decision (#42316). It is the reference of
// TestClaimWatchRollbackMatchesLegacy: do not edit it with the code.
func legacyClaimWatchRollback(journal upgrade.InstallState, attempt string) error {
	if attempt == "" {
		return journal.CheckRollback("")
	}
	id, err := upgrade.ParseAttemptID(attempt)
	if err != nil {
		return upgrade.ErrInstallState
	}
	verdict, err := journal.ClaimRollback(id)
	if err != nil {
		return errors.Join(upgrade.ErrInstallState, err)
	}
	if verdict == upgrade.RollbackBlocked() {
		return upgrade.ErrInstallState
	}
	return nil
}

func TestClaimWatchRollbackMatchesLegacy(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"absent", "damaged", "prepared", "quiesced", "rolling_back", "may_commit", "committed", "commit_unknown", "resolved"} {
		for _, binding := range []string{"ordinary", "matching", "other", "invalid"} {
			t.Run(phase+"/"+binding, func(t *testing.T) {
				t.Parallel()
				root := t.TempDir()
				journal := upgrade.InstallStateAt(root)
				path := filepath.Join(root, "controlled-upgrade", "attempt.json")
				attempt := map[string]string{"matching": "00112233445566778899aabbccddeeff", "other": "0123456789abcdef0123456789abcdef", "invalid": "x"}[binding]
				var start []byte
				switch phase {
				case "absent":
				case "damaged":
					start = []byte("{")
				default:
					intent, err := upgrade.NewSwitchIntent(upgrade.NewCandidateID(), filepath.Join(root, "backup"), []string{"hub"}, []string{filepath.Join(root, "prev")})
					if err != nil {
						t.Fatal(err)
					}
					id, err := journal.Begin(intent)
					if err != nil {
						t.Fatal(err)
					}
					if binding == "matching" {
						attempt = id.String()
					}
					raw, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					var record map[string]any
					if err := json.Unmarshal(raw, &record); err != nil {
						t.Fatal(err)
					}
					record["phase"] = phase
					if phase == "may_commit" || phase == "committed" || phase == "commit_unknown" {
						record["block_reason"] = phase
					}
					if start, err = json.Marshal(record); err != nil {
						t.Fatal(err)
					}
				}
				run := func(claim func(upgrade.InstallState, string) error) (bool, bool, string) {
					if start != nil {
						if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(path, start, 0o600); err != nil {
							t.Fatal(err)
						}
					}
					err := claim(journal, attempt)
					after, _ := os.ReadFile(path)
					return err == nil, errors.Is(err, upgrade.ErrInstallState), string(after)
				}
				granted, held, after := run(legacyClaimWatchRollback)
				nowGranted, nowHeld, nowAfter := run(claimWatchRollback)
				if granted != nowGranted || held != nowHeld || after != nowAfter {
					t.Fatalf("legacy granted=%t held=%t\n%s\ncurrent granted=%t held=%t\n%s", granted, held, after, nowGranted, nowHeld, nowAfter)
				}
			})
		}
	}
}
