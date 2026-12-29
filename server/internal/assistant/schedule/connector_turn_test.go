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
		{Items: page.Items, TurnOrigin: &proto.TurnOrigin{Complete: true, Opening: &user, UserItems: []proto.Item{user, remote}}},
	} {
		if localConnectorTurn(bad) {
			t.Fatalf("accepted untrusted turn %+v", bad)
		}
	}
}
