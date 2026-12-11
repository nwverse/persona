package node

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/repositorywire"
)

const testDeliverySHA = "0123456789abcdef0123456789abcdef01234567"

func TestNormalizeAndMatchDeliveryRepository(t *testing.T) {
	for raw, want := range map[string]string{
		"Example/Project":                     "example/project",
		"github.com/example/project":          "github.com/example/project",
		"https://github.com/example/project/": "github.com/example/project",
		"example/../secret":                   "",
		"example/project?x=1":                 "",
		"not-a-repository":                    "",
	} {
		if got := normalizeDeliveryRepository(raw); got != want {
			t.Fatalf("normalize %q = %q, want %q", raw, got, want)
		}
	}
	reg := &deliveryVerifierRegistry{verifiers: []deliveryVerifier{
		{repository: "example/project"},
		{repository: "git.example.com/team/other"},
	}}
	if got := reg.match("github.com/example/project"); got == nil || got.repository != "example/project" {
		t.Fatalf("host-qualified request did not match path verifier: %+v", got)
	}
	if got := reg.match("team/other"); got == nil || got.repository != "git.example.com/team/other" {
		t.Fatalf("path request did not match host-qualified verifier: %+v", got)
	}
	if got := reg.match("example/unrelated"); got != nil {
		t.Fatalf("unrelated repository matched: %+v", got)
	}
	var nilReg *deliveryVerifierRegistry
	if got := nilReg.match("example/project"); got != nil {
		t.Fatal("nil registry matched a repository")
	}
}

func TestDeliveryGateRequiresFullSHAAndConfiguration(t *testing.T) {
	n := &Node{}
	if _, err := n.deliveryGateStatus(context.Background(), repositorywire.DeliveryEvidenceParams{
		Repository: "example/project", Commit: "abc123",
	}); err == nil || !strings.Contains(err.Error(), "40-character") {
		t.Fatalf("short SHA error = %v", err)
	}
	_, err := n.deliveryGateStatus(context.Background(), repositorywire.DeliveryEvidenceParams{
		Repository: "example/project", Commit: repositorywire.CommitOID(testDeliverySHA),
	})
	if err == nil || !strings.Contains(err.Error(), "no delivery gate verifier") {
		t.Fatalf("unconfigured gate error = %v", err)
	}
}

func TestDeliveryCommitRequiresValidClaimAndCheckout(t *testing.T) {
	n := &Node{}
	if _, err := n.deliveryCommitExists(context.Background(), repositorywire.DeliveryEvidenceParams{
		Commit: "xyz", Cwd: "/tmp/checkout",
	}); err == nil {
		t.Fatal("invalid SHA was accepted")
	}
	if _, err := n.deliveryCommitExists(context.Background(), repositorywire.DeliveryEvidenceParams{
		Commit: repositorywire.CommitOID(testDeliverySHA),
	}); err == nil || !strings.Contains(err.Error(), "checkout") {
		t.Fatalf("missing checkout error = %v", err)
	}
}

func TestGitMissingObjectClassification(t *testing.T) {
	for _, message := range []string{"fatal: Not a valid object name abc", "fatal: could not get object info", "bad object"} {
		if !gitMissingObject(&testGitError{message}) {
			t.Fatalf("%q was not classified as a missing object", message)
		}
	}
	if gitMissingObject(&testGitError{"fatal: unable to read tree"}) {
		t.Fatal("a Git read failure was classified as a missing commit")
	}
}

type testGitError struct{ message string }

func (e *testGitError) Error() string { return e.message }

func TestDeliveryVerifierInputHasNoCommand(t *testing.T) {
	raw, err := marshalDeliveryVerifierInput("example/project", testDeliverySHA)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{`"version":1`, `"repository":"example/project"`, `"commit":"` + testDeliverySHA + `"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("input %s missing %s", text, want)
		}
	}
	if strings.Contains(text, "command") || strings.Contains(text, "cwd") {
		t.Fatalf("verifier input carries execution authority: %s", text)
	}
}
