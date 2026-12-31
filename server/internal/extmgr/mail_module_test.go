package extmgr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/conformance/mailtest"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/secretkey"
)

type programFixture = mailtest.Fixture

func openTestMail(t *testing.T, dir string, rows mailwire.Store) *programFixture {
	t.Helper()
	return mailtest.Open(t, dir, rows, secretkey.NewWithFallback(filepath.Join(dir, "secret.key")))
}

func testMail(t *testing.T) *programFixture {
	return openTestMail(t, t.TempDir(), &mailRows{})
}

// The registry fixture uses the standalone extensions/mail tool catalog and the
// real host gate.
type mailFixture struct{ h *Manager }

func (mailFixture) ID() string   { return mailID }
func (mailFixture) Name() string { return "邮件" }
func (mailFixture) Manifest() connector.Manifest {
	m := mailManifest()
	m.InboxSwitch = true
	m.Proxy = false
	m.Capabilities = []connector.Capability{connector.CapTools, connector.CapActions, connector.CapArchive}
	return m
}
func (mailFixture) tools(writes bool) []proto.Tool {
	src, _ := mailtest.Tools()
	var tools []proto.Tool
	for _, tl := range src {
		if isMailAction(tl.Name) == writes {
			tools = append(tools, tl)
		}
	}
	return tools
}
func (c mailFixture) Tools() []proto.Tool   { return c.tools(false) }
func (c mailFixture) Actions() []proto.Tool { return c.tools(true) }
func (c mailFixture) Call(ctx context.Context, name string, args json.RawMessage) (string, error) {
	return c.h.mail.(*programFixture).CallTool(ctx, name, args)
}
func (c mailFixture) CallJSON(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, bool, error) {
	return c.h.mail.CallJSON(ctx, name, args)
}
func (c mailFixture) Describe(ctx context.Context, name string, args json.RawMessage) (connector.Action, string, error) {
	return describeMail(ctx, c.h.mail, name, args)
}
func (c mailFixture) DoRef(ctx context.Context, name string, args json.RawMessage) (connector.DoResult, error) {
	return c.h.applyMail(ctx, c.h.mail, name, args)
}
func (c mailFixture) Do(ctx context.Context, name string, args json.RawMessage) (string, error) {
	result, err := c.DoRef(ctx, name, args)
	return result.Text, err
}

// mailRows keeps a test's mail accounts in memory (the mail_accounts table) and no settings.
func (m *mailRows) Setting(context.Context, string, any) (bool, error) { return false, nil }
func (m *mailRows) PutSetting(context.Context, string, any) error      { return nil }

type unknownMailAccount string

func (u unknownMailAccount) Error() string {
	return `The mail account "` + string(u) + `" isn't connected to this assistant any more.`
}
func (unknownMailAccount) Code() string    { return "mail_account_unknown" }
func (unknownMailAccount) HTTPStatus() int { return http.StatusNotFound }

// Without the mail module (persona_without_mail, persona_core_only, or a missing installation) mail is absent: its
// routes answer 404, no mail_* tool reaches the agents or the assistant, and persona_settings has no mail.accounts.
func TestManagerWithoutMail(t *testing.T) {
	h := newTestManager(t)
	h.mail = h.mailClient(nil)
	h.connectors = connector.NewRegistry(nil)
	h.registerConfiguredConnectors()
	for _, assistant := range []bool{false, true} {
		for _, tl := range toolsForAgents(t, h, assistant) {
			if strings.HasPrefix(tl.Name, "mail_") {
				t.Errorf("assistant %v is offered %s without mail", assistant, tl.Name)
			}
		}
	}
	if h.connectors.Get("mail") != nil {
		t.Error("the mail connector is registered without mail")
	}
	for _, s := range h.selfSettings(context.Background()) {
		if strings.HasPrefix(s.key, "mail.") {
			t.Errorf("persona_settings lists %s without mail", s.key)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/mail/accounts", nil)
	if code, body := callReq(t, h.routes(), req, h.cfg.Token); code != http.StatusNotFound {
		t.Errorf("GET /api/v1/mail/accounts without mail: %d %v, want 404", code, body)
	}
}

func (h *Manager) registerConnectors() {
	if h.mail != nil {
		if err := h.addConnector(mailFixture{h: h}); err != nil {
			h.logf("mail fixture: %v", err)
		}
	}
	h.registerConfiguredConnectors()
}

func registerMailFixture(t *testing.T, h *Manager) {
	t.Helper()
	h.connectors = connector.NewRegistry(nil)
	if err := h.addConnector(mailFixture{h: h}); err != nil {
		t.Fatal(err)
	}
}
