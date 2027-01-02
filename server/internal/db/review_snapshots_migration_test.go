package db

import (
	"io/fs"
	"slices"
	"strings"
	"testing"
)

func TestReviewSnapshotsPR2MigrationIntegrity(t *testing.T) {
	entries, err := fs.ReadDir(migrations, "migrations/hub")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() {
			names = append(names, e.Name())
		}
	}
	const baseName = "20261204091445_review_snapshots.sql"
	const pr2Name = "20261204101500_review_snapshots_pr2.sql"
	baseIdx := slices.Index(names, baseName)
	pr2Idx := slices.Index(names, pr2Name)
	if baseIdx < 0 || pr2Idx < 0 {
		t.Fatalf("expected both %s (%d) and %s (%d) in hub migrations", baseName, baseIdx, pr2Name, pr2Idx)
	}
	if pr2Idx <= baseIdx {
		t.Fatalf("expected %s after %s in sorted order", pr2Name, baseName)
	}

	raw, err := fs.ReadFile(migrations, "migrations/hub/"+pr2Name)
	if err != nil {
		t.Fatal(err)
	}
	sqlText := string(raw)
	for _, want := range []string{
		"ALTER TABLE review_comments",
		"ADD COLUMN IF NOT EXISTS quote_text text NOT NULL DEFAULT '' CHECK (octet_length(quote_text) <= 4096)",
		"ADD COLUMN IF NOT EXISTS quote_prefix text NOT NULL DEFAULT '' CHECK (octet_length(quote_prefix) <= 1024)",
		"ADD COLUMN IF NOT EXISTS quote_suffix text NOT NULL DEFAULT '' CHECK (octet_length(quote_suffix) <= 1024)",
		"ADD COLUMN IF NOT EXISTS quote_start integer",
		"ADD COLUMN IF NOT EXISTS quote_end integer",
		"ADD COLUMN IF NOT EXISTS invite_id text NOT NULL DEFAULT ''",
		"ADD COLUMN IF NOT EXISTS invite_label text NOT NULL DEFAULT '' CHECK (length(invite_label) <= 40)",
		"ADD COLUMN IF NOT EXISTS digested_at timestamptz",
		"CREATE INDEX IF NOT EXISTS review_comments_undigested",
		"WHERE digested_at IS NULL",
		"CREATE TABLE IF NOT EXISTS review_snapshot_invites",
		"snapshot_id text NOT NULL REFERENCES review_snapshots(id) ON DELETE CASCADE",
		"reviewer_label text NOT NULL CHECK (length(reviewer_label) BETWEEN 1 AND 40)",
		"bypass_passcode boolean NOT NULL DEFAULT true",
		"CREATE INDEX IF NOT EXISTS review_snapshot_invites_snapshot",
	} {
		if !strings.Contains(sqlText, want) {
			t.Fatalf("migration %s missing %q", pr2Name, want)
		}
	}
	if strings.Count(sqlText, "(") != strings.Count(sqlText, ")") {
		t.Fatalf("migration %s has unbalanced parentheses", pr2Name)
	}

	const centerName = "20261205160000_review_center_foundation.sql"
	centerIdx := slices.Index(names, centerName)
	if centerIdx <= pr2Idx {
		t.Fatalf("expected %s after %s in sorted order", centerName, pr2Name)
	}
	centerRaw, err := fs.ReadFile(migrations, "migrations/hub/"+centerName)
	if err != nil {
		t.Fatal(err)
	}
	centerSQL := string(centerRaw)
	for _, want := range []string{
		"ADD COLUMN IF NOT EXISTS supersedes_snapshot_id",
		"ALTER COLUMN reviewer_id DROP NOT NULL",
		"ADD COLUMN IF NOT EXISTS author_role",
		"ADD COLUMN IF NOT EXISTS visibility",
		"ADD COLUMN IF NOT EXISTS section_label",
		"ADD COLUMN IF NOT EXISTS resolution_status",
		"CREATE TABLE IF NOT EXISTS review_comment_events",
	} {
		if !strings.Contains(centerSQL, want) {
			t.Fatalf("migration %s missing %q", centerName, want)
		}
	}
	if strings.Count(centerSQL, "(") != strings.Count(centerSQL, ")") {
		t.Fatalf("migration %s has unbalanced parentheses", centerName)
	}
}
