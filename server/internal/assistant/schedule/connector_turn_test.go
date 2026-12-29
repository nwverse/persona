package schedule

import (
	"testing"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCallerRolesUnreadableSchedule(t *testing.T) {
	st := newSettingsFaultStore()
	st.setFailRead(TasksKey)
	c := newServiceOnST(t, newFakeHubST().withMachine(), st)
	if c.InteractiveConnectorTurn(t.Context(), "box", "main") || st.readCount(TasksKey) == 0 {
		t.Fatal("an unreadable schedule cannot establish an interactive turn")
	}
	st.setFailRead("")
	setTasks(c, Task{ID: "sample", RunSessionID: "main"})
	if c.InteractiveConnectorTurn(t.Context(), "box", "main") {
		t.Fatal("task-owned conversation was trusted")
	}
}

func TestCallerRolesChannelInOwnerConversation(t *testing.T) {
	user := proto.Item{Role: "user", Kind: proto.KindText, Text: "Update the list"}
	remote := user
	remote.ClientMsgID = channel.ClientMsgID(channel.Feishu, "topic")
	page := proto.TurnOriginPage{Items: []proto.Item{user}}
	if !localConnectorTurn(page) {
		t.Fatal("ordinary user turn refused")
	}
	for _, bad := range []proto.TurnOriginPage{
		{}, {Items: page.Items, Partial: true}, {Items: page.Items, Fallback: true},
		{Items: []proto.Item{remote}},
		{Items: page.Items, TurnOrigin: &proto.TurnOrigin{Complete: true, Opening: &remote, UserItems: []proto.Item{user}}},
		{Items: page.Items, TurnOrigin: &proto.TurnOrigin{Complete: true, UserItems: []proto.Item{user}}},
		{Items: page.Items, TurnOrigin: &proto.TurnOrigin{Complete: true, Opening: &user, UserItems: []proto.Item{user, remote}}},
	} {
		if localConnectorTurn(bad) {
			t.Fatalf("accepted untrusted turn %+v", bad)
		}
	}
}

func TestCallerRolesRecheckCachedTurn(t *testing.T) {
	host := &anchorReadHost{}
	c := New(host)
	c.sched.Loaded = true
	ctx := t.Context()
	owner := proto.Item{Role: "user", Kind: proto.KindText, Text: "Update the list"}
	unknown, _ := c.WithTurn(ctx, "box", "main")
	host.page.Items = []proto.Item{owner}
	if c.InteractiveConnectorTurn(unknown, "box", "main") || host.reads != 1 {
		t.Fatal("a cached unknown turn must stay untrusted")
	}
	interactive, _ := c.WithTurn(ctx, "box", "main")
	if !c.InteractiveConnectorTurn(interactive, "box", "main") || host.reads != 3 {
		t.Fatal("an interactive turn requires one fresh check of the channel markers")
	}
	host.page.Items[0].ClientMsgID = channel.ClientMsgID(channel.Feishu, "topic")
	if c.InteractiveConnectorTurn(interactive, "box", "main") {
		t.Fatal("a cached interactive turn cannot authorize a channel message")
	}
	host.page.Items = []proto.Item{owner}
	c.NoteCleanRound("main", "task")
	if c.InteractiveConnectorTurn(interactive, "box", "main") {
		t.Fatal("a cached interactive turn cannot authorize a scheduled round")
	}
	scheduled, _ := c.WithTurn(ctx, "box", "main")
	c.EndRound("box", "main", "task")
	if c.InteractiveConnectorTurn(scheduled, "box", "main") {
		t.Fatal("ending a scheduled round must not upgrade its cached provenance")
	}
}
