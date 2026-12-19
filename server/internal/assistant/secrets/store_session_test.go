package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// storeLookupHost keeps the real card/provider fakes but replaces session
// lookup so Store's rejection and error-kind mapping can be observed.
type storeLookupHost struct {
	*fakeHost
	lookup lookupFake
}

func (h *storeLookupHost) ListedSession(machine, session string) (proto.Session, bool) {
	return h.lookup.ListedSession(machine, session)
}

func (h *storeLookupHost) Sessions(ctx context.Context, machine string) ([]proto.Session, error) {
	return h.lookup.Sessions(ctx, machine)
}

func (h *storeLookupHost) ProbeSession(ctx context.Context, machine, session string) (bool, bool) {
	return h.lookup.ProbeSession(ctx, machine, session)
}

func (h *storeLookupHost) CheckSessionLedger(ctx context.Context, machine, session string) (proto.Session, bool, error) {
	return h.lookup.CheckSessionLedger(ctx, machine, session)
}

func storePrepareArgs(t *testing.T) json.RawMessage {
	t.Helper()
	target := wire.SecretStoreTarget{Operation: "create", Vault: "Dev", Title: "Lookup test", Category: "API_CREDENTIAL",
		Fields: []wire.SecretStoreField{{Name: "credential", Type: "CONCEALED"}}}
	raw, err := json.Marshal(storeToolArgs{Phase: "prepare", Target: target})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func newStoreLookupHost(t *testing.T) (*storeLookupHost, *storageFake) {
	t.Helper()
	base := newFakeHost(t)
	base.SetHello(assistantwire.Hello{SecretHandoffGate: true})
	provider := &storageFake{}
	base.refs = provider
	return &storeLookupHost{fakeHost: base}, provider
}

func TestStoreRejectsUnknownAndUncertainSessionsBeforeProvider(t *testing.T) {
	for _, tc := range []struct {
		name        string
		probeAbsent bool
		sessionsErr error
		wantKind    string
		wantText    string
	}{
		{name: "unknown", probeAbsent: true, wantText: "known local Agent session"},
		{name: "probe timeout", wantKind: proto.ToolErrorUnavailable, wantText: "retry in a moment"},
		{name: "index gap", probeAbsent: true, sessionsErr: errors.New("index unavailable"), wantKind: proto.ToolErrorUnavailable, wantText: "retry in a moment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, provider := newStoreLookupHost(t)
			h.lookup.probeAbsent = tc.probeAbsent
			h.lookup.sessionsErr = tc.sessionsErr
			res := New(h, &Approvals{}).Store(t.Context(), "mac", "caller", storePrepareArgs(t), false)
			if !res.IsError || res.ErrorKind != tc.wantKind {
				t.Fatalf("Store = %+v, want error kind %q", res, tc.wantKind)
			}
			if text := res.Content[0].Text; !strings.Contains(text, tc.wantText) {
				t.Fatalf("error text %q missing %q", text, tc.wantText)
			}
			provider.mu.Lock()
			defer provider.mu.Unlock()
			if len(provider.phases) != 0 {
				t.Fatalf("provider called before session verification: %v", provider.phases)
			}
		})
	}
}

func TestStoreAcceptsNodeAttestedFilteredSession(t *testing.T) {
	h, provider := newStoreLookupHost(t)
	h.lookup.ledgerOK = true
	ctx := assistantwire.WithVerifiedSecretStoreCaller(t.Context(), "managed-launcher-session")
	res := New(h, &Approvals{}).Store(ctx, "mac", "managed-launcher-session", storePrepareArgs(t), false)
	if !res.IsError || strings.Contains(res.Content[0].Text, "known local Agent session") {
		t.Fatalf("attested caller did not reach the approval gate: %+v", res)
	}
	provider.mu.Lock()
	defer provider.mu.Unlock()
	if len(provider.phases) != 1 || provider.phases[0] != "describe" {
		t.Fatalf("provider phases = %v, want describe after verification", provider.phases)
	}
}
