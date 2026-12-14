package supervisors_test

import (
	s "github.com/nwverse/persona/server/internal/assistant/supervisors"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"slices"
	"testing"
)

type hops []string

func (h *hops) VisitConversationID(id s.ConversationID) { *h = append(*h, id.Wire()) }
func TestSupervisorPolicy(t *testing.T) {
	id := func(raw string) s.ConversationID { return outcome.Must("test", s.ParseConversationID(raw)) }
	main, lead, side, bg := id("main-1"), id("lead-space-1"), id("side-1"), id("background-1")
	alpha := outcome.Must("test", s.ParseSpace("space-alpha"))
	beta := outcome.Must("test", s.ParseSpace("space-beta"))
	seat := outcome.Must("test", s.NewSeat(lead, s.ScopeSpace()))
	for _, tc := range []struct {
		self  s.ConversationID
		role  s.Role
		want  []string
		other bool
	}{
		{main, s.RoleMain(), []string{"main-1"}, true},
		{lead, s.RoleLeader(), []string{"lead-space-1", "main-1"}, true},
		{bg, s.RoleBackground(), []string{"background-1", "main-1"}, false},
		{side, s.RoleSide(), []string{"side-1", "lead-space-1", "main-1"}, false},
	} {
		role := s.RoleOf(tc.self, main, bg, opt.Some(seat))
		var got hops
		s.EscalationChain(role, tc.self, lead, main).Accept(&got)
		if role != tc.role || !slices.Equal(got, tc.want) || role.CanGovern(tc.self, alpha, s.NewTarget(alpha, main, main)) != tc.other {
			t.Fatalf("%v: %v", tc.self, got)
		}
		if s.ValidateAssign(seat, role, alpha, alpha).IsOk() != (role == s.RoleSide()) {
			t.Fatal("reserved or occupied role")
		}
	}
	if s.ValidateAssign(seat, s.RoleSide(), beta, alpha).IsOk() || s.RoleLeader().CanGovern(lead, alpha, s.NewTarget(beta, lead, lead)) {
		t.Fatal("cross-space authority")
	}
	var home s.Space
	var work s.Target
	var absent s.ConversationID
	if !s.RoleSide().CanGovern(side, alpha, s.NewTarget(alpha, side, lead)) || !s.RoleLeader().CanGovern(lead, home, work) {
		t.Fatal("owned or adoptable work")
	}
	var got hops
	s.EscalationChain(s.RoleSide(), side, absent, main).Accept(&got)
	if !slices.Equal(got, []string{"side-1", "main-1"}) {
		t.Fatal(got)
	}
}
