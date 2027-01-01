package archguard

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func plantedDBFiles() map[string][]byte {
	return map[string][]byte{
		"db.go": []byte(`package db

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type DB struct{}

func (d *DB) Alpha(ctx context.Context) wire.Envelope { return wire.Envelope{} }
func (d *DB) Beta(ctx context.Context) assistantwire.SessionRef { return assistantwire.SessionRef{} }
func (d *DB) helper(tx pgx.Tx) {}
func NewExecutor(d *DB) SQLHandle { return SQLHandle{} }

type SQLHandle struct{}
func (h SQLHandle) QueryRow() {}
`),
		"db_test.go": []byte(`package db

import "github.com/nwverse/persona/server/internal/proto"

func (d *DB) TestOnlyExported() proto.Session { return proto.Session{} }
`),
	}
}

func TestPlantedDBRootRatchets(t *testing.T) {
	baseFiles := plantedDBFiles()
	base, parseProblems := measureDBSurface(baseFiles)
	if len(parseProblems) != 0 {
		t.Fatalf("measure planted db: %v", parseProblems)
	}
	if base.methodCount != 2 {
		t.Fatalf("methodCount = %d, want 2 (ignoring unexported, non-DB receiver, and *_test.go)", base.methodCount)
	}
	if want := []string{"Alpha", "Beta"}; !slices.Equal(base.methods, want) {
		t.Fatalf("methods = %v, want %v", base.methods, want)
	}
	wantImports := []string{
		"github.com/nwverse/persona/sdk/go/wire",
		"internal/assistantwire",
	}
	if !slices.Equal(base.internalImports, wantImports) {
		t.Fatalf("internalImports = %v, want %v", base.internalImports, wantImports)
	}

	limits := map[string]int{dbExportedMethodsKey: 2}

	t.Run("compliant tree at baseline passes", func(t *testing.T) {
		if got := dbMethodProblems(base, limits, &base, limits); len(got) != 0 {
			t.Errorf("unexpected method problems: %v", got)
		}
		if got := dbImportProblems(base.internalImports, wantImports, base.internalImports, wantImports, true); len(got) != 0 {
			t.Errorf("unexpected import problems: %v", got)
		}
	})

	t.Run("shrinking methods and imports passes", func(t *testing.T) {
		shrunkFiles := map[string][]byte{
			"db.go": []byte(`package db

import "github.com/nwverse/persona/sdk/go/wire"

type DB struct{}
func (d *DB) Alpha() wire.Envelope { return wire.Envelope{} }
`),
		}
		shrunk, problems := measureDBSurface(shrunkFiles)
		if len(problems) != 0 {
			t.Fatal(problems)
		}
		if got := dbMethodProblems(shrunk, limits, &base, limits); len(got) != 0 {
			t.Errorf("shrinking methods failed: %v", got)
		}
		if got := dbImportProblems(shrunk.internalImports, wantImports, base.internalImports, wantImports, true); len(got) != 0 {
			t.Errorf("shrinking imports failed: %v", got)
		}
	})

	t.Run("adding exported *DB method fails with RULE/WHY/FIX", func(t *testing.T) {
		grownFiles := maps.Clone(baseFiles)
		grownFiles["extra.go"] = []byte("package db\n\nfunc (d *DB) Gamma() {}\n")
		grown, problems := measureDBSurface(grownFiles)
		if len(problems) != 0 {
			t.Fatal(problems)
		}
		got := dbMethodProblems(grown, limits, &base, limits)
		if len(got) != 1 {
			t.Fatalf("got %d problems, want 1: %v", len(got), got)
		}
		for _, want := range []string{"RULE db-root-methods", "WHY ", "FIX ", "GOOD ", "added: Gamma"} {
			if !strings.Contains(got[0], want) {
				t.Errorf("diagnostic missing %q:\n%s", want, got[0])
			}
		}
	})

	t.Run("raising baseline or growing above merge base fails", func(t *testing.T) {
		raisedLimits := map[string]int{dbExportedMethodsKey: 3}
		// Baseline raised even though count stayed at 2.
		got := dbMethodProblems(base, raisedLimits, &base, limits)
		if len(got) != 1 || !strings.Contains(got[0], "RULE db-root-methods") || !strings.Contains(got[0], "raised") {
			t.Fatalf("expected baseline-raise failure, got %v", got)
		}
		// Count grew above merge base even when baseline had slack.
		grownFiles := maps.Clone(baseFiles)
		grownFiles["extra.go"] = []byte("package db\n\nfunc (DB) Delta() {}\n")
		grown, _ := measureDBSurface(grownFiles)
		got = dbMethodProblems(grown, raisedLimits, &base, raisedLimits)
		if len(got) != 1 || !strings.Contains(got[0], "added: Delta") {
			t.Fatalf("expected merge-base failure for value-receiver DB method, got %v", got)
		}
	})

	t.Run("adding internal or wire import fails with RULE/WHY/FIX", func(t *testing.T) {
		grownFiles := maps.Clone(baseFiles)
		grownFiles["new_domain.go"] = []byte("package db\n\nimport _ \"github.com/nwverse/persona/server/internal/mailwire\"\n")
		grown, problems := measureDBSurface(grownFiles)
		if len(problems) != 0 {
			t.Fatal(problems)
		}
		got := dbImportProblems(grown.internalImports, wantImports, base.internalImports, wantImports, true)
		if len(got) != 1 {
			t.Fatalf("got %d problems, want 1: %v", len(got), got)
		}
		for _, want := range []string{"RULE db-root-imports", "internal/mailwire", "WHY ", "FIX ", "GOOD "} {
			if !strings.Contains(got[0], want) {
				t.Errorf("diagnostic missing %q:\n%s", want, got[0])
			}
		}
	})

	t.Run("adding line to allowlist or re-adding dropped import since merge base fails", func(t *testing.T) {
		extendedList := append(slices.Clone(wantImports), "internal/mailwire")
		got := dbImportProblems(base.internalImports, extendedList, base.internalImports, wantImports, true)
		if len(got) != 1 || !strings.Contains(got[0], "RULE db-root-imports") || !strings.Contains(got[0], "only loses lines") {
			t.Fatalf("expected allowlist-addition failure, got %v", got)
		}
		// Import absent at merge base reappears on a stale allowlist line.
		baseWithoutAssistant := []string{"github.com/nwverse/persona/sdk/go/wire"}
		got = dbImportProblems(base.internalImports, wantImports, baseWithoutAssistant, wantImports, true)
		if len(got) != 1 || !strings.Contains(got[0], "re-added import internal/assistantwire") {
			t.Fatalf("expected re-added import failure, got %v", got)
		}
	})
}
