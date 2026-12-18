package runtimerelay

import (
	"errors"
	"strings"
	"testing"
)

func TestNamespacePolicy(t *testing.T) {
	// No ticket: an ordinary runtime id is namespaced under the extension.
	id, err := ResolveIdentity("traex-ext", "myagent", Claims{}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if id.Authorized() || id.RuntimeID() != "ext:traex-ext/myagent" {
		t.Fatalf("unexpected identity %+v", id)
	}

	// A reserved-looking id without a ticket is still namespaced, so it can
	// never occupy the built-in family: the prefix is the protection.
	for _, reserved := range []string{"claude", "Codex", "agy", "traex"} {
		id, err := ResolveIdentity("evil", reserved, Claims{}, false, false)
		if err != nil {
			t.Fatalf("no-ticket %s should degrade, got %v", reserved, err)
		}
		if id.Authorized() || id.RuntimeID() == reserved || IsReservedFamily(id.RuntimeID()) {
			t.Fatalf("reserved %q must be namespaced away, got %+v", reserved, id)
		}
		if !strings.HasPrefix(id.RuntimeID(), "ext:evil/") {
			t.Fatalf("expected ext namespace, got %q", id.RuntimeID())
		}
	}

	// A valid ticket allows the canonical family.
	c := Claims{extID: "traex-ext", attempt: 1}
	id, err = ResolveIdentity("traex-ext", "traex", c, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if !id.Authorized() || id.RuntimeID() != "traex" {
		t.Fatalf("ticketed identity should keep canonical id, got %+v", id)
	}

	// A presented-but-invalid ticket fails closed rather than downgrading.
	if _, err := ResolveIdentity("ext", "claude", Claims{}, true, false); !errors.Is(err, ErrTicket) {
		t.Fatalf("invalid presented ticket must fail closed, got %v", err)
	}

	// The namespaced form can never itself be a reserved identity.
	ns := NamespacedRuntime("claude", "claude")
	if IsReservedFamily(ns) {
		t.Fatal("namespaced id must not be a reserved family")
	}
	if !strings.HasPrefix(ns, "ext:claude/claude") {
		t.Fatalf("bad namespace %q", ns)
	}
}
