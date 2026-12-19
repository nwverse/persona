package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// lookupFake answers only the session-presence calls. Host's other methods
// remain nil because these tests stop before cards, providers and guests.
type lookupFake struct {
	Host
	listed      map[string]proto.Session
	sessions    []proto.Session
	sessionsErr error
	exists      bool
	existsErr   error
	list        []proto.Session
	listErr     error
	calls       []string
}

func (h *lookupFake) ListedSession(_, session string) (proto.Session, bool) {
	row, ok := h.listed[session]
	return row, ok
}

func (h *lookupFake) Sessions(context.Context, string) ([]proto.Session, error) {
	return h.sessions, h.sessionsErr
}

func (h *lookupFake) Call(ctx context.Context, _, method string, params, out any) error {
	h.calls = append(h.calls, method)
	if err := ctx.Err(); err != nil {
		return err
	}
	var value any
	var err error
	switch method {
	case "sessions.exists":
		err = h.existsErr
		value = map[string]any{"exists": h.exists}
	case "sessions.list":
		err = h.listErr
		value = map[string]any{"sessions": h.list}
	default:
		err = errors.New("unexpected node method " + method)
	}
	if err != nil {
		return err
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func TestResolveCallerSessionKnownForEveryLocalLauncher(t *testing.T) {
	for _, agent := range []string{"claude", "codex", "agy", "external-launcher"} {
		t.Run(agent, func(t *testing.T) {
			row := proto.Session{MachineID: "mac", SessionID: "live-" + agent, Agent: agent, Title: "Managed by " + agent}
			h := &lookupFake{listed: map[string]proto.Session{row.SessionID: row}}
			got, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", row.SessionID, false)
			if !known || uncertain || got.SessionID != row.SessionID {
				t.Fatalf("resolve = (%+v, known=%v, uncertain=%v), want %s", got, known, uncertain, row.SessionID)
			}
			if len(h.calls) != 0 {
				t.Fatalf("cached session made node calls %v", h.calls)
			}
		})
	}
}

func TestResolveCallerSessionAliasAndUniquePrefix(t *testing.T) {
	primary := proto.Session{MachineID: "mac", SessionID: "01234567-89ab-cdef-0123-456789abcdef"}
	primary.SetAliases([]string{"agy-conversation-1"})
	for _, id := range []string{"agy-conversation-1", "01234567"} {
		t.Run(id, func(t *testing.T) {
			h := &lookupFake{sessions: []proto.Session{primary}}
			_, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", id, false)
			if !known || uncertain {
				t.Fatalf("id %q: known=%v uncertain=%v, want known", id, known, uncertain)
			}
		})
	}
}

func TestResolveCallerSessionAmbiguousPrefixFailsClosed(t *testing.T) {
	h := &lookupFake{sessions: []proto.Session{
		{MachineID: "mac", SessionID: "01234567-aaaa"},
		{MachineID: "mac", SessionID: "01234567-bbbb"},
	}}
	_, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", "01234567", false)
	if known || uncertain {
		t.Fatalf("ambiguous prefix: known=%v uncertain=%v, want authoritative rejection", known, uncertain)
	}
}

func TestResolveCallerSessionNodeHitCoversCacheGap(t *testing.T) {
	h := &lookupFake{exists: true, sessionsErr: errors.New("logical index unavailable")}
	got, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", "node-live", false)
	if !known || uncertain || got.SessionID != "node-live" {
		t.Fatalf("node hit = (%+v, known=%v, uncertain=%v)", got, known, uncertain)
	}
}

func TestResolveCallerSessionAttestationCoversFilteredAndUnpushedSession(t *testing.T) {
	h := &lookupFake{sessionsErr: errors.New("session list unavailable"), existsErr: errors.New("stale inventory")}
	ctx := assistantwire.WithVerifiedSecretStoreCaller(t.Context(), "managed-launcher-session")
	got, known, uncertain := New(h, &Approvals{}).resolveCallerSession(ctx, "mac", "managed-launcher-session", false)
	if !known || uncertain || got.SessionID != "managed-launcher-session" {
		t.Fatalf("attested caller = (%+v, known=%v, uncertain=%v)", got, known, uncertain)
	}
	if len(h.calls) != 0 {
		t.Fatalf("attested caller made node calls %v", h.calls)
	}

	// An attestation for one id never authorizes another id.
	_, known, uncertain = New(h, &Approvals{}).resolveCallerSession(ctx, "mac", "forged-session", false)
	if known || !uncertain {
		t.Fatalf("mismatched attestation: known=%v uncertain=%v, want uncertain fail-closed", known, uncertain)
	}
}

func TestResolveCallerSessionArchivedOnlyRowDoesNotPass(t *testing.T) {
	row := proto.Session{MachineID: "mac", SessionID: "archived-caller", Archived: true}
	h := &lookupFake{sessions: []proto.Session{row}}
	_, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", row.SessionID, false)
	if known || uncertain {
		t.Fatalf("archive-only row: known=%v uncertain=%v, want fail-closed rejection", known, uncertain)
	}
}

func TestResolveCallerSessionUnknownIsConfirmedAbsent(t *testing.T) {
	h := &lookupFake{}
	_, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", "not-registered", false)
	if known || uncertain {
		t.Fatalf("unknown session: known=%v uncertain=%v, want stable rejection", known, uncertain)
	}
}

func TestResolveCallerSessionTransientFailuresAreUncertain(t *testing.T) {
	t.Run("probe timeout", func(t *testing.T) {
		h := &lookupFake{existsErr: errors.New("timeout waiting for node")}
		_, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", "live", false)
		if known || !uncertain {
			t.Fatalf("probe error: known=%v uncertain=%v, want unavailable", known, uncertain)
		}
	})
	t.Run("index read failure after absence", func(t *testing.T) {
		h := &lookupFake{sessionsErr: errors.New("logical index unavailable")}
		_, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", "logical-root", false)
		if known || !uncertain {
			t.Fatalf("index error: known=%v uncertain=%v, want unavailable", known, uncertain)
		}
	})
}

func TestResolveCallerSessionOlderNodeListFallback(t *testing.T) {
	unknownMethod := &rpc.Error{Code: "unknown_method", Message: "unknown method sessions.exists"}
	row := proto.Session{MachineID: "mac", SessionID: "older-node-live"}
	t.Run("hit", func(t *testing.T) {
		h := &lookupFake{existsErr: unknownMethod, list: []proto.Session{row}}
		got, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", row.SessionID, false)
		if !known || uncertain || got.SessionID != row.SessionID {
			t.Fatalf("list fallback = (%+v, known=%v, uncertain=%v)", got, known, uncertain)
		}
	})
	t.Run("list failure", func(t *testing.T) {
		h := &lookupFake{existsErr: unknownMethod, listErr: errors.New("node busy")}
		_, known, uncertain := New(h, &Approvals{}).resolveCallerSession(t.Context(), "mac", row.SessionID, false)
		if known || !uncertain {
			t.Fatalf("failed list fallback: known=%v uncertain=%v, want unavailable", known, uncertain)
		}
	})
}
