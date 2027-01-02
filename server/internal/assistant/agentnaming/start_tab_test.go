package agentnaming

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAsyncAgentTitleBudgetCoversColdStart(t *testing.T) {
	if agentTitleAsyncTimeout < 25*time.Second {
		t.Fatalf("agentTitleAsyncTimeout = %s, want >= 25s to cover a cold launcher and the first reasoning turn",
			agentTitleAsyncTimeout)
	}
	if agentTabLaterTimeout < agentTitleAsyncTimeout+5*time.Second {
		t.Fatalf("agentTabLaterTimeout = %s must leave at least 5s after the %s model budget",
			agentTabLaterTimeout, agentTitleAsyncTimeout)
	}
	if tabNameSyncTimeout != 8*time.Second {
		t.Fatalf("tabNameSyncTimeout = %s, must stay 8s for the synchronous agents.tab_name/autoname paths",
			tabNameSyncTimeout)
	}
}

// startNamingFixture answers agent.title through the real models component. gate, when non-nil, holds the answer open
// until released; requested records the prompts so the language assertions stay at the protocol boundary.
func startNamingFixture(t *testing.T, reply string, gate <-chan struct{}, entered ...chan struct{}) (*Component, *fakeHubAN1, *[][]byte) {
	t.Helper()
	var mu sync.Mutex
	var requested [][]byte
	var firstRequest sync.Once
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		firstRequest.Do(func() {
			if len(entered) > 0 && entered[0] != nil {
				close(entered[0])
			}
		})
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		requested = append(requested, raw)
		mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
		namingReplyAN1(w, reply)
	}))
	t.Cleanup(model.Close)
	f := &fakeHubAN1{sessions: map[string][]proto.Session{"box": nil}}
	f.hello.Assistant.MachineID = "box"
	f.hello.Models.AI = ai.Config{BaseURL: model.URL, APIKey: "fixture", Model: "processing"}
	b := platformtest.NewBase(t)
	h := hostAN1{fakeHost: fakeHost{b}, hub: f}
	m := models.New(&modelsHostAN1{service: h})
	return New(h, WithCollaborators(nil, func() *models.Component { return m }, nil, nil, nil)), f, &requested
}

func waitStartNaming(t *testing.T, c *Component) {
	t.Helper()
	done := make(chan struct{})
	go func() { c.NamingPasses().Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("background start naming did not finish")
	}
}

func TestAsyncAgentTabNameSlowModelRenames(t *testing.T) {
	oldSync, oldAsync := tabNameSyncTimeout, agentTitleAsyncTimeout
	tabNameSyncTimeout = 30 * time.Millisecond
	agentTitleAsyncTimeout = 5 * time.Second
	t.Cleanup(func() {
		tabNameSyncTimeout, agentTitleAsyncTimeout = oldSync, oldAsync
	})
	gate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	c, f, _ := startNamingFixture(t, "Async Cold Name", gate)
	c.NameAgentTabLater(assistantwire.AgentTabNameStart{MachineID: "box", SessionID: "s1", TabID: "w1:t1",
		ExpectedTabName: "inspect-the-failure", NameFrom: "Inspect the failure"})
	time.AfterFunc(120*time.Millisecond, release)
	waitStartNaming(t, c)
	f.mu.Lock()
	calls := append([]assistantwire.DeviceCall(nil), f.calls...)
	f.mu.Unlock()
	var rename *assistantwire.DeviceCall
	for i := range calls {
		if calls[i].Method == assistantwire.DeviceSessionRenameTabIfCurrent {
			rename = &calls[i]
		}
	}
	if rename == nil {
		t.Fatalf("calls = %v, want one guarded rename after the slow model", calls)
	}
	var params map[string]any
	_ = json.Unmarshal(rename.Params, &params)
	if params["session_id"] != "s1" || params["tab_id"] != "w1:t1" ||
		params["expected_tab_name"] != "inspect-the-failure" || params["tab_name"] != "Async Cold Name" {
		t.Fatalf("guarded rename = %v", params)
	}
	if got := c.DisplayName("box", proto.Session{SessionID: "s1"}); got != "Async Cold Name" {
		t.Fatalf("display title after the guarded rename = %q", got)
	}
}

func TestAsyncAgentTabNameTimeoutSkipsRename(t *testing.T) {
	oldAsync, oldJob := agentTitleAsyncTimeout, agentTabLaterTimeout
	agentTitleAsyncTimeout = 60 * time.Millisecond
	agentTabLaterTimeout = 5 * time.Second
	t.Cleanup(func() { agentTitleAsyncTimeout, agentTabLaterTimeout = oldAsync, oldJob })
	entered, gate := make(chan struct{}), make(chan struct{})
	c, f, _ := startNamingFixture(t, "Never Used", gate, entered)
	c.NameAgentTabLater(assistantwire.AgentTabNameStart{MachineID: "box", SessionID: "s1", TabID: "w1:t1",
		ExpectedTabName: "inspect-the-failure", NameFrom: "Inspect the failure"})
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the naming model was not called")
	}
	waitStartNaming(t, c)
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if call.Method == assistantwire.DeviceSessionRenameTabIfCurrent {
			t.Fatalf("a timed-out naming call must not rename: %v", f.calls)
		}
	}
}

func TestAgentTabNamingLanguagesAndPrefix(t *testing.T) {
	for _, tc := range []struct{ prompt, reply, wantLang, want string }{
		{"[体验测试] 复测：只读列出 ~/persona-test-hub 的文件…", "只读列出测试目录的文件", "Chinese", "[体验测试] 只读列出测试目录的文件"},
		{"[体验测试] 复测：只读列出 ~/persona-test-hub 的文件…", "list-test-hub-files", "Chinese", ""},
		{"[Test] List files in ~/persona-test-hub", "List test hub files", "English", "[Test] List test hub files"},
		{"[体験テスト] ~/persona-test-hub のファイルを一覧表示", "テストディレクトリのファイル一覧", "Japanese", "[体験テスト] テストディレクトリのファイル一覧"},
	} {
		c, f, requested := startNamingFixture(t, tc.reply, nil)
		c.NameAgentTabLater(assistantwire.AgentTabNameStart{MachineID: "box", SessionID: "s1", TabID: "w1:t1", ExpectedTabName: "persona", NameFrom: tc.prompt})
		waitStartNaming(t, c)
		var request struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if len(*requested) != 1 || json.Unmarshal((*requested)[0], &request) != nil || len(request.Messages) != 1 ||
			!strings.Contains(request.Messages[0].Content, "<title_language>"+tc.wantLang+"</title_language>") {
			t.Fatalf("prompt=%q asked=%s wantLang=%q", tc.prompt, *requested, tc.wantLang)
		}
		if got := c.DisplayName("box", proto.Session{SessionID: "s1"}); got != tc.want {
			t.Fatalf("prompt=%q reply=%q display=%q want=%q", tc.prompt, tc.reply, got, tc.want)
		}
		f.mu.Lock()
		renames := 0
		var renameParams map[string]any
		for _, call := range f.calls {
			if call.Method == assistantwire.DeviceSessionRenameTabIfCurrent {
				renames++
				_ = json.Unmarshal(call.Params, &renameParams)
			}
		}
		f.mu.Unlock()
		if tc.want != "" && (renames != 1 || renameParams["tab_id"] != "w1:t1" || renameParams["tab_name"] != tc.want) {
			t.Fatalf("prompt=%q renames=%d params=%v", tc.prompt, renames, renameParams)
		}
	}
}

func TestLateTabNameDoesNotOverwriteManualRename(t *testing.T) {
	entered, gate := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	t.Cleanup(release)
	c, f, _ := startNamingFixture(t, "Async Login", gate, entered)
	current := "inspect-the-failure"
	guarded := 0
	f.renameTab = func(params map[string]any) error {
		guarded++
		if current != params["expected_tab_name"] {
			return errors.New("the tab name changed")
		}
		current = params["tab_name"].(string)
		return nil
	}
	c.NameAgentTabLater(assistantwire.AgentTabNameStart{MachineID: "box", SessionID: "s1", TabID: "w1:t1",
		ExpectedTabName: "inspect-the-failure", NameFrom: "Inspect the failure"})
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("the naming model was not called")
	}
	f.mu.Lock()
	current = "owner-chosen-title"
	f.mu.Unlock()
	release()
	waitStartNaming(t, c)
	f.mu.Lock()
	defer f.mu.Unlock()
	if current != "owner-chosen-title" || guarded != 1 || f.unguardedRenames != 0 {
		t.Fatalf("late name overwrote the owner's title: current = %q, guarded = %d, unguarded = %d", current, guarded, f.unguardedRenames)
	}
}

func TestLateTabNameWaitsForStartedTab(t *testing.T) {
	entered, gate := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	t.Cleanup(release)
	c, f, _ := startNamingFixture(t, "Async Login", gate, entered)
	f.sessions["box"] = nil
	gets := 0
	f.beforeSessionGet = func() {
		gets++
		if gets >= 2 {
			f.sessions["box"] = []proto.Session{{SessionID: "s1", SpaceKind: "herdr", SlotID: "w1:t1", SlotName: "inspect-the-failure"}}
		}
	}
	c.NameAgentTabLater(assistantwire.AgentTabNameStart{MachineID: "box", SessionID: "s1",
		ExpectedTabName: "inspect-the-failure", NameFrom: "Inspect the failure"})
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("the naming model was not called")
	}
	release()
	waitStartNaming(t, c)
	f.mu.Lock()
	defer f.mu.Unlock()
	renames := 0
	var params map[string]any
	for _, call := range f.calls {
		if call.Method == assistantwire.DeviceSessionRenameTabIfCurrent {
			renames++
			_ = json.Unmarshal(call.Params, &params)
		}
	}
	if gets < 2 || renames != 1 {
		t.Fatalf("session reads = %d, calls = %v", gets, f.calls)
	}
	if params["tab_id"] != "w1:t1" || params["expected_tab_name"] != "inspect-the-failure" || params["tab_name"] != "Async Login" {
		t.Fatalf("guarded rename = %v", params)
	}
}

func TestOrcaStartTabNamedLater(t *testing.T) {
	entered, gate := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	t.Cleanup(release)
	c, f, _ := startNamingFixture(t, "Async Login", gate, entered)
	listed := proto.Session{SessionID: "s1", SpaceKind: "orca", SlotID: "tab1", TabID: "tab1", SlotName: "inspect-the-failure"}
	start := TabNameStart("box", proto.Session{SessionID: "s1", SpaceKind: "orca"}, "inspect-the-failure", "Inspect the failure")
	if start.ExpectedTabName != "inspect-the-failure" || start.TabID != "" {
		t.Fatalf("start = %+v", start)
	}
	if got := TabNameStart("box", listed, "requested", "x"); got.ExpectedTabName != "inspect-the-failure" || got.TabID != "tab1" {
		t.Fatalf("an Orca tab's own label is the expected name: %+v", got)
	}
	f.sessions["box"] = nil
	gets := 0
	f.beforeSessionGet = func() {
		gets++
		if gets >= 2 {
			f.sessions["box"] = []proto.Session{listed}
		}
	}
	c.NameAgentTabLater(start)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("the naming model was not called")
	}
	release()
	waitStartNaming(t, c)
	f.mu.Lock()
	defer f.mu.Unlock()
	renames := 0
	var params map[string]any
	for _, call := range f.calls {
		if call.Method == assistantwire.DeviceSessionRenameTabIfCurrent {
			renames++
			_ = json.Unmarshal(call.Params, &params)
		}
	}
	if renames != 1 {
		t.Fatalf("renames = %v", f.calls)
	}
	if params["tab_id"] != "tab1" || params["expected_tab_name"] != "inspect-the-failure" || params["tab_name"] != "Async Login" {
		t.Fatalf("guarded rename of the Orca tab = %v", params)
	}
}
