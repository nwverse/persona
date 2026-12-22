package mcpcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// DefaultCodexStartupWait bounds the wait before a turn. It is longer than the
// startup_timeout_sec the node gives Codex, so Codex's own verdict arrives first.
const DefaultCodexStartupWait = 65 * time.Second

const codexStartupNotification = "mcpServer/startupStatus/updated"

// MissingSpaceTools returns the required Space tools absent from tools, bare or prefixed.
func MissingSpaceTools(tools []string) []string {
	return toolfold.MissingSpaceTools(tools, PersonaToolPrefix)
}

// Unavailable says why a conversation cannot start a turn with its Persona tools.
type Unavailable struct {
	// reason is "startup_failed", "startup_timeout" or "missing_tools".
	reason  string
	missing []string
	detail  string
}

func (u *Unavailable) Error() string {
	if len(u.missing) > 0 {
		return u.reason + ": " + strings.Join(u.missing, ", ")
	}
	return u.reason + ": " + u.detail
}

// Event is the structured log line of this failure.
func (u *Unavailable) Event(runtime string, space bool) string {
	return fmt.Sprintf("event=persona_mcp_unavailable runtime=%s space=%t reason=%s missing=%s detail=%q",
		runtime, space, u.reason, strings.Join(u.missing, ","), u.detail)
}

// Caller sends one request to the Codex app-server.
type Caller func(ctx context.Context, method string, params, out any) error

// CodexStartup tracks the Persona MCP server of one Codex app-server connection.
// Its zero value is unarmed and never blocks: the connection configured no such server.
type CodexStartup struct {
	// wait overrides DefaultCodexStartupWait.
	wait time.Duration

	mu      sync.Mutex
	armed   bool
	space   bool
	logf    func(string, ...any)
	ready   bool
	status  string
	detail  string
	changed chan struct{}
}

// Arm marks the connection as one whose thread was given the Persona MCP server.
// space requires the Space tools; logf receives the structured events.
func (s *CodexStartup) Arm(space bool, logf func(string, ...any)) {
	s.mu.Lock()
	s.armed, s.space, s.logf = true, space, logf
	s.mu.Unlock()
}

// StartTurn sends turn/start only once the Persona tools are there.
func (s *CodexStartup) StartTurn(ctx context.Context, thread string, call Caller, params, out any) error {
	if err := s.Await(ctx, thread, call); err != nil {
		var u *Unavailable
		if !errors.As(err, &u) {
			return err
		}
		s.mu.Lock()
		space, logf := s.space, s.logf
		s.mu.Unlock()
		if logf != nil {
			logf("%s", u.Event("codex", space))
		}
		return errors.New(i18n.T(i18n.From(ctx), "node-codex-assistant.persona_tools_unavailable", i18n.Args{"reason": u.Error()}))
	}
	return call(ctx, "turn/start", params, out)
}

// Observe records an app-server notification and logs a Persona startup failure.
func (s *CodexStartup) Observe(method string, params json.RawMessage) {
	if method != codexStartupNotification {
		return
	}
	var p struct {
		Name   string `json:"name"`
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	if json.Unmarshal(params, &p) != nil || p.Name != "persona" {
		return
	}
	failed := p.Status == "failed" || p.Status == "cancelled"
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.detail = p.Status, p.Error
	if failed {
		s.ready = false
		if s.logf != nil {
			s.logf("event=persona_mcp_status runtime=codex status=%s space=%t detail=%q", p.Status, s.space, p.Error)
		}
	}
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
}

func (s *CodexStartup) snapshot() (status, detail string, changed <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.changed == nil {
		s.changed = make(chan struct{})
	}
	return s.status, s.detail, s.changed
}

type codexServerStatus struct {
	Name          string                     `json:"name"`
	RuntimeStatus string                     `json:"runtimeStatus"`
	Tools         map[string]json.RawMessage `json:"tools"`
	ToolsError    string                     `json:"toolsError"`
}

// Await returns once the Persona MCP server of thread is ready, reloading a failed
// server once. In a Space it also requires the Space tools in the listed catalog.
func (s *CodexStartup) Await(ctx context.Context, thread string, call Caller) error {
	s.mu.Lock()
	armed, space, ready, wait := s.armed, s.space, s.ready, s.wait
	s.mu.Unlock()
	if !armed || ready {
		return nil
	}
	if wait <= 0 {
		wait = DefaultCodexStartupWait
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	reloaded := false
	for {
		var res struct {
			Data []codexServerStatus `json:"data"`
		}
		// Codex answers this once the thread's server has finished starting.
		listErr := call(ctx, "mcpServerStatus/list", map[string]any{
			"threadId": thread, "serverName": "persona", "detail": "toolsAndAuthOnly"}, &res)
		status, detail, changed := s.snapshot()
		var server codexServerStatus
		if i := slices.IndexFunc(res.Data, func(v codexServerStatus) bool { return v.Name == "persona" }); listErr == nil && i >= 0 {
			server = res.Data[i]
		}
		var missing []string
		if len(server.Tools) > 0 && space {
			names := make([]string, 0, len(server.Tools))
			for name := range server.Tools {
				names = append(names, name)
			}
			missing = MissingSpaceTools(names)
		}
		failed := server.RuntimeStatus == "failed" || server.RuntimeStatus == "cancelled" || server.ToolsError != "" ||
			len(server.Tools) == 0 && (status == "failed" || status == "cancelled")
		switch {
		case failed && !reloaded:
			reloaded = true
			if err := call(ctx, "config/mcpServer/reload", nil, nil); err != nil {
				return &Unavailable{reason: "startup_failed", detail: firstText(server.ToolsError, detail, err.Error())}
			}
			// Codex reported the old failure before it answered the reload.
			s.mu.Lock()
			s.status, s.detail = "", ""
			s.mu.Unlock()
			_, _, changed = s.snapshot()
		case failed:
			return &Unavailable{reason: "startup_failed", detail: firstText(server.ToolsError, detail)}
		case len(missing) > 0:
			return &Unavailable{reason: "missing_tools", missing: missing}
		// An app-server without the status list still reports readiness by notification.
		case len(server.Tools) > 0 || listErr != nil && status == "ready":
			s.mu.Lock()
			s.ready = true
			s.mu.Unlock()
			return nil
		}
		select {
		case <-changed:
		case <-time.After(time.Second):
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			return &Unavailable{reason: "startup_timeout", detail: firstText(detail, "status="+status)}
		}
	}
}

func firstText(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
