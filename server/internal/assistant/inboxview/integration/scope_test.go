package integration_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// fakeScopeExtensions is an extension manager with one Inbox scope provider.
type fakeScopeExtensions struct {
	testScopeExt
	scopes   []modapi.InboxScope
	channels map[modapi.InboxScopeID][]modapi.InboxScopeChannel
	down     *bool
	asked    *int
}

func (f fakeScopeExtensions) ConnectorTool(string) bool { return false }

func (f fakeScopeExtensions) InboxScopes(context.Context) ([]modapi.InboxScope, []modapi.InboxScopeProvider) {
	if *f.down {
		return nil, []modapi.InboxScopeProvider{{ProviderID: "ext/agents", Provider: "Agents"}}
	}
	return f.scopes, nil
}

func (f fakeScopeExtensions) InboxScopeChannels(_ context.Context, id modapi.InboxScopeID) (modapi.InboxScope, []modapi.InboxScopeChannel, error) {
	*f.asked++
	if *f.down {
		return modapi.InboxScope{}, nil, errors.New("provider is restarting")
	}
	for _, sc := range f.scopes {
		if sc.ID == id {
			return sc, f.channels[id], nil
		}
	}
	return modapi.InboxScope{}, nil, modapi.ErrInboxScopeUnknown
}

// GET /api/v1/inbox/scopes lists the providers' scopes; ?scope narrows the list on the server and echoes the scope;
// an unknown scope is 404, a provider that cannot be asked 503 scope_unavailable with no list; the unscoped list is
// what it was.
func TestInboxScopedList(t *testing.T) {
	st := newReleaseMemStore()
	now := time.Now().Add(-time.Hour)
	for i, ch := range []*connectorwire.ThingChannel{
		{ID: "room-1", Kind: "group", Name: "Release room"},
		{ID: "room-2", Kind: "direct"},
		nil,
	} {
		thread := fmt.Sprintf("t%d", i+1)
		item := newItem("example:"+thread, now)
		item.Source = "example"
		item.Connector = &assistant.InboxConnector{Thread: thread, Channel: ch}
		seedItems(t, st, item)
	}

	const id = "ext/agents/agent:reviewer"
	down, asked := false, 0
	scope := modapi.InboxScope{ID: modapi.InboxScopeID(id), Name: "Reviewer", Provider: "Agents", ProviderID: "ext/agents"}
	ext := fakeScopeExtensions{scopes: []modapi.InboxScope{scope},
		channels: map[modapi.InboxScopeID][]modapi.InboxScopeChannel{modapi.InboxScopeID(id): {{Source: "example", ID: "room-1"}}}, down: &down, asked: &asked}
	mux := newReleaseService(st)
	mux.SetExtensions(ext)

	code, out := inboxCall(t, mux, "GET", "/api/v1/inbox/scopes", "")
	scopes, _ := out["scopes"].([]any)
	if code != 200 || len(scopes) != 1 || scopes[0].(map[string]any)["id"] != id || scopes[0].(map[string]any)["provider"] != "Agents" ||
		scopes[0].(map[string]any)["provider_id"] != "ext/agents" {
		t.Fatalf("scopes: %d %v", code, out)
	}
	if _, has := out["unavailable"]; has {
		t.Fatalf("every provider answered, yet one is unavailable: %v", out)
	}

	threads := func(out map[string]any) []string {
		var got []string
		for _, raw := range out["items"].([]any) {
			got = append(got, raw.(map[string]any)["connector"].(map[string]any)["thread"].(string))
		}
		return got
	}
	scoped := "/api/v1/inbox?sources=all&scope=" + url.QueryEscape(id)
	code, out = inboxCall(t, mux, "GET", scoped+"&since=anything", "")
	if got := threads(out); code != 200 || len(got) != 1 || got[0] != "t1" {
		t.Fatalf("scoped list: %d %v", code, got)
	}
	echo, _ := out["scope"].(map[string]any)
	if echo["id"] != id || echo["name"] != "Reviewer" || len(echo["channels"].([]any)) != 1 {
		t.Fatalf("scope echoed: %v", out["scope"])
	}
	if _, has := out["cursor"]; has {
		t.Fatal("a scoped list carried a cursor")
	}
	if _, has := out["triage"]; !has {
		t.Fatal("a scoped list has no triage")
	}

	// Asked again within the keeping time, the provider is not asked again.
	inboxCall(t, mux, "GET", scoped, "")
	if asked != 1 {
		t.Fatalf("the provider was asked %d times", asked)
	}

	code, out = inboxCall(t, mux, "GET", "/api/v1/inbox?sources=all", "")
	if got := threads(out); code != 200 || len(got) != 3 {
		t.Fatalf("unscoped list: %d %v", code, got)
	}
	if _, has := out["scope"]; has {
		t.Fatal("the unscoped list names a scope")
	}

	code, out = inboxCall(t, mux, "GET", "/api/v1/inbox?sources=all&scope="+url.QueryEscape("ext/agents/gone"), "")
	if code != 404 || out["items"] != nil {
		t.Fatalf("unknown scope: %d %v", code, out)
	}

	// A failure is not kept, and is never an empty or unfiltered list.
	down = true
	// Start with a cold cache and the same stored items. Both failed requests
	// and the subsequent recovery must go through this same service.
	mux = newReleaseService(st)
	mux.SetExtensions(ext)
	code, out = inboxCall(t, mux, "GET", scoped, "")
	if code != 503 || out["code"] != assistantwire.CodeInboxScopeUnavailable || out["items"] != nil {
		t.Fatalf("provider down: %d %v", code, out)
	}
	// The scope list names the provider that could not be asked, and that read is not kept either.
	code, out = inboxCall(t, mux, "GET", "/api/v1/inbox/scopes", "")
	gone, _ := out["unavailable"].([]any)
	if scopes, _ := out["scopes"].([]any); code != 200 || len(scopes) != 0 || len(gone) != 1 || gone[0].(map[string]any)["provider_id"] != "ext/agents" {
		t.Fatalf("scopes with the provider down: %d %v", code, out)
	}
	down = false
	if code, out = inboxCall(t, mux, "GET", "/api/v1/inbox/scopes", ""); code != 200 || len(out["scopes"].([]any)) != 1 || out["unavailable"] != nil {
		t.Fatalf("scopes after the provider came back: %d %v", code, out)
	}
	if code, out = inboxCall(t, mux, "GET", scoped, ""); code != 200 || len(threads(out)) != 1 {
		t.Fatalf("after the provider came back: %d %v", code, out)
	}
}

// Without an extension manager that offers scopes the route answers none, and a scope is unknown.
func TestInboxScopesWithoutProvider(t *testing.T) {
	mux := newReleaseService(nil)
	code, out := inboxCall(t, mux, "GET", "/api/v1/inbox/scopes", "")
	if scopes, ok := out["scopes"].([]any); code != 200 || !ok || len(scopes) != 0 {
		t.Fatalf("scopes: %d %v", code, out)
	}
	if code, _ := inboxCall(t, mux, "GET", "/api/v1/inbox?scope=a%2Fb%2Fc", ""); code != 404 {
		t.Fatalf("a scope without a provider: %d", code)
	}
}
