package supervisionstore_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

type countingRepo struct {
	txCalls    atomic.Int32
	trackCalls atomic.Int32
}

func (r *countingRepo) Transaction(context.Context, func(pgx.Tx) error) error {
	r.txCalls.Add(1)
	return errors.New("unexpected directory transaction")
}

func (r *countingRepo) Tracks(context.Context) ([]db.Track, error) {
	r.trackCalls.Add(1)
	return nil, errors.New("unexpected tracks read")
}

func TestSupervisionRoleOfShortCircuitsWithoutDirectoryRead(t *testing.T) {
	ctx := t.Context()
	repo := &countingRepo{}
	var tracksCallbackCalls atomic.Int32
	cache := new(supervisionstore.Cache)
	d := supervisionstore.Open(repo, "main-conv", "bg-conv", nil).Shared(
		cache,
		[]string{"lead-conv"},
		func(_ context.Context, add func(string, string, string)) {
			tracksCallbackCalls.Add(1)
		},
		nil,
	)

	// Main, background, empty, and whitespace-invalid IDs must resolve with zero repo/tracks reads.
	for _, tc := range []struct {
		id   string
		want supervisionrole.Role
	}{
		{"main-conv", supervisionrole.RoleMain()},
		{"bg-conv", supervisionrole.RoleBackground()},
		{"", supervisionrole.RoleSide()},
		{" ", supervisionrole.RoleSide()},
	} {
		if got := d.SupervisionRoleOf(ctx, tc.id); got != tc.want {
			t.Fatalf("SupervisionRoleOf(%q) = %v, want %v", tc.id, got, tc.want)
		}
	}
	if repo.txCalls.Load() != 0 || repo.trackCalls.Load() != 0 || tracksCallbackCalls.Load() != 0 {
		t.Fatalf("expected 0 directory reads for main/background/empty, got tx=%d tracks=%d callback=%d",
			repo.txCalls.Load(), repo.trackCalls.Load(), tracksCallbackCalls.Load())
	}

	// When main and background are identical, main wins without touching the directory.
	same := supervisionstore.Open(repo, "shared-conv", "shared-conv", nil)
	if got := same.SupervisionRoleOf(ctx, "shared-conv"); got != supervisionrole.RoleMain() {
		t.Fatalf("SupervisionRoleOf(shared main/bg) = %v, want RoleMain", got)
	}
	if repo.txCalls.Load() != 0 {
		t.Fatalf("expected 0 repo tx calls for shared main/bg, got %d", repo.txCalls.Load())
	}

	// Non-main/background IDs still consult the directory to classify leaders and side conversations.
	if got := d.SupervisionRoleOf(ctx, "lead-conv"); got != supervisionrole.RoleLeader() {
		t.Fatalf("SupervisionRoleOf(lead-conv) = %v, want RoleLeader", got)
	}
	if repo.txCalls.Load() != 1 {
		t.Fatalf("expected 1 directory read for leader lookup, got tx=%d", repo.txCalls.Load())
	}
	if got := d.SupervisionRoleOf(ctx, "ordinary-side"); got != supervisionrole.RoleSide() {
		t.Fatalf("SupervisionRoleOf(ordinary-side) = %v, want RoleSide", got)
	}
}

func TestSpaceContextRole(t *testing.T) {
	d := supervisionstore.Open(nil, "example-main", "", nil).Shared(new(supervisionstore.Cache), nil, func(_ context.Context, add func(string, string, string)) {
		add("example-space", "example-lead", "Example supervisor")
		add("other-space", "other-lead", "Other supervisor")
	}, nil)
	for _, tc := range []struct{ slug, session, role, id, title string }{
		{"unassigned", "example-member", prompts.SpaceRoleMember, "", ""},
		{"example-space", "example-lead", prompts.SpaceRoleSupervisor, "", ""},
		{"example-space", "example-member", prompts.SpaceRoleMember, "example-lead", "Example supervisor"},
		{"example-space", "", prompts.SpaceRoleMember, "example-lead", "Example supervisor"},
		{"example-space", "other-lead", prompts.SpaceRoleMember, "example-lead", "Example supervisor"},
	} {
		role, id, title := d.SpaceContextRole(t.Context(), tc.slug, tc.session)
		if role != tc.role || id != tc.id || title != tc.title {
			t.Errorf("SpaceContextRole(%q,%q) = (%q,%q,%q), want (%q,%q,%q)", tc.slug, tc.session, role, id, title, tc.role, tc.id, tc.title)
		}
	}
}
