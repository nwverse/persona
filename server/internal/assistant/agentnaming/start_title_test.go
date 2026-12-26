package agentnaming

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTabNameStartAndStartTitleHelpers(t *testing.T) {
	rtSess := proto.Session{SessionID: "t3code-thr-9", SourceKind: proto.SourceRuntime, Title: "T3 Generated Title"}
	if got := TabNameStart("box", rtSess, "fix-the-build", "Fix the build"); got != (assistantwire.AgentTabNameStart{}) {
		t.Fatalf("TabNameStart(SourceRuntime) = %+v, want empty", got)
	}
	desktopSess := proto.Session{SessionID: "desk-1", SourceKind: proto.SourceClaudeDesktop}
	if got := TabNameStart("box", desktopSess, "fix-the-build", "Fix the build"); got != (assistantwire.AgentTabNameStart{}) {
		t.Fatalf("TabNameStart(SourceClaudeDesktop) = %+v, want empty", got)
	}
	orcaSess := proto.Session{SessionID: "s1", SpaceKind: "orca", SlotID: "tab1", TabID: "tab1", SlotName: "inspect-the-failure"}
	if got := TabNameStart("box", orcaSess, "requested", "Inspect"); got.ExpectedTabName != "inspect-the-failure" || got.TabID != "tab1" {
		t.Fatalf("TabNameStart(orca) = %+v, want expected inspect-the-failure / tab1", got)
	}

	p1 := map[string]any{"tab_name": "persona"}
	SetExplicitStartTitle(p1, "  修复 T3 Code 标题同步  ")
	if p1["title"] != "修复 T3 Code 标题同步" || p1["title_placeholder"] != false {
		t.Fatalf("SetExplicitStartTitle = %v", p1)
	}
	p1Slug := map[string]any{"tab_name": "fix-login"}
	SetExplicitStartTitle(p1Slug, "fix-login")
	if p1Slug["title"] != "fix-login" || p1Slug["title_placeholder"] != false {
		t.Fatalf("SetExplicitStartTitle slug = %v", p1Slug)
	}
	p2 := map[string]any{"tab_name": "persona"}
	SetExplicitStartTitle(p2, "   ")
	if _, ok := p2["title"]; ok {
		t.Fatalf("SetExplicitStartTitle blank wrote title: %v", p2)
	}
	if _, ok := p2["title_placeholder"]; ok {
		t.Fatalf("SetExplicitStartTitle blank wrote title_placeholder: %v", p2)
	}

	p3 := map[string]any{"tab_name": "inspect-login", "title": "inspect-login"}
	SetStartTitleOrPlaceholder(p3, "")
	if p3["title_placeholder"] != true || p3["title"] != "inspect-login" {
		t.Fatalf("SetStartTitleOrPlaceholder empty = %v", p3)
	}
	p4 := map[string]any{"tab_name": "inspect-login", "title": "inspect-login"}
	SetStartTitleOrPlaceholder(p4, "  登录超时排查  ")
	if p4["title"] != "登录超时排查" || p4["title_placeholder"] != false {
		t.Fatalf("SetStartTitleOrPlaceholder explicit = %v", p4)
	}
	p5 := map[string]any{"tab_name": "fix-login", "title": "fix-login"}
	SetStartTitleOrPlaceholder(p5, "fix-login")
	if p5["title"] != "fix-login" || p5["title_placeholder"] != false {
		t.Fatalf("SetStartTitleOrPlaceholder explicit slug = %v", p5)
	}
}
