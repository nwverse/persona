package mcpdedup

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

func TestSecretStoreCallerAttestationIsScopedToSessionAndRole(t *testing.T) {
	raw := json.RawMessage(`{"name":"secret_store","session_id":"agent-1","assistant":false,` +
		`"verified_secret_store_caller":true}`)
	req, err := DecodeRequest(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !req.VerifiedSecretStoreCaller() {
		t.Fatal("valid node attestation was not accepted")
	}
	ctx := req.WithSchema(context.Background(), "mac", toolfold.Scene{}, nil, nil, nil)
	if !assistantwire.VerifiedSecretStoreCaller(ctx, "agent-1") {
		t.Fatal("WithSchema did not install the attestation for the verified session")
	}
	if assistantwire.VerifiedSecretStoreCaller(ctx, "agent-2") {
		t.Fatal("attestation authorized another session id")
	}

	for name, body := range map[string]string{
		"other tool":    `{"name":"task_plan","session_id":"agent-1","verified_secret_store_caller":true}`,
		"assistant":     `{"name":"secret_store","session_id":"agent-1","assistant":true,"verified_secret_store_caller":true}`,
		"guest":         `{"name":"secret_store","session_id":"agent-1","guest":true,"verified_secret_store_caller":true}`,
		"unattributed":  `{"name":"secret_store","session_id":"agent-1","visibility_unattributed":true,"verified_secret_store_caller":true}`,
		"missing proof": `{"name":"secret_store","session_id":"agent-1"}`,
	} {
		t.Run(name, func(t *testing.T) {
			r, err := DecodeRequest(json.RawMessage(body))
			if err != nil {
				t.Fatal(err)
			}
			if r.VerifiedSecretStoreCaller() {
				t.Fatal("out-of-scope attestation accepted")
			}
		})
	}
}

func TestSecretStoreCallerAttestationBindsReceipt(t *testing.T) {
	verified, err := DecodeRequest(json.RawMessage(
		`{"name":"secret_store","session_id":"agent-1","op_id":"op-secret-1","args":{"phase":"prepare"},"verified_secret_store_caller":true}`,
	))
	if err != nil || !verified.VerifiedSecretStoreCaller() {
		t.Fatalf("verified: %+v err=%v", verified, err)
	}
	unverified, err := DecodeRequest(json.RawMessage(
		`{"name":"secret_store","session_id":"agent-1","op_id":"op-secret-1","args":{"phase":"prepare"}}`,
	))
	if err != nil || unverified.VerifiedSecretStoreCaller() {
		t.Fatalf("unverified: %+v err=%v", unverified, err)
	}
	if Digest("mac", verified) == Digest("mac", unverified) {
		t.Fatalf("unverified secret_store caller matched verified caller digest")
	}

	d := New()
	var runs atomic.Int32
	got, err := d.Do(t.Context(), nil, "mac", verified, func(context.Context) Outcome {
		runs.Add(1)
		return Done(proto.TextResult("minted-key-123", false))
	})
	if err != nil || got.IsError || len(got.Content) != 1 || got.Content[0].Text != "minted-key-123" {
		t.Fatalf("verified Do = %+v err=%v", got, err)
	}

	replay, err := d.Do(t.Context(), nil, "mac", unverified, func(context.Context) Outcome {
		runs.Add(1)
		return Done(proto.TextResult("should-not-run", false))
	})
	if err != nil {
		t.Fatalf("unverified replay err: %v", err)
	}
	if !replay.IsError || !strings.Contains(replay.Content[0].Text, "different request") {
		t.Fatalf("unverified replay leaked verified receipt: %+v", replay)
	}
	if runs.Load() != 1 {
		t.Fatalf("runs = %d, want 1", runs.Load())
	}
}

func TestOriginBindsReceipt(t *testing.T) {
	userReq, err := DecodeRequest(json.RawMessage(
		`{"name":"meeting_create","session_id":"main","op_id":"op-origin-1","assistant":true,"origin":"user","args":{"title":"sync"}}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	inboxReq, err := DecodeRequest(json.RawMessage(
		`{"name":"meeting_create","session_id":"main","op_id":"op-origin-1","assistant":true,"origin":"inbox","args":{"title":"sync"}}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	if Digest("mac", userReq) == Digest("mac", inboxReq) {
		t.Fatal("requests with different origins produced identical digests")
	}

	d := New()
	got, err := d.Do(t.Context(), nil, "mac", userReq, func(context.Context) Outcome {
		return Done(proto.TextResult("owner-only-result", false))
	})
	if err != nil || got.IsError {
		t.Fatalf("user Do = %+v err=%v", got, err)
	}
	replay, err := d.Do(t.Context(), nil, "mac", inboxReq, func(context.Context) Outcome {
		return Done(proto.TextResult("should-not-run", false))
	})
	if err != nil {
		t.Fatalf("inbox replay err: %v", err)
	}
	if !replay.IsError || !strings.Contains(replay.Content[0].Text, "different request") {
		t.Fatalf("different origin leaked cached receipt: %+v", replay)
	}
}

func TestDigestSeparatesAuthzContextProperty(t *testing.T) {
	origins := []string{"", "user", "inbox", "aside", "task", "channel"}
	rapid.Check(t, func(rt *rapid.T) {
		originA := rapid.SampledFrom(origins).Draw(rt, "originA")
		originB := rapid.SampledFrom(origins).Draw(rt, "originB")
		secA := rapid.Bool().Draw(rt, "secA")
		secB := rapid.Bool().Draw(rt, "secB")
		if originA == originB && secA == secB {
			return
		}
		mk := func(origin string, sec bool) Request {
			raw, err := json.Marshal(map[string]any{
				"name":                         "secret_store",
				"session_id":                   "agent-1",
				"op_id":                        "op-prop",
				"origin":                       origin,
				"verified_secret_store_caller": sec,
				"args":                         map[string]any{"phase": "prepare"},
			})
			if err != nil {
				rt.Fatal(err)
			}
			req, err := DecodeRequest(raw)
			if err != nil {
				rt.Fatal(err)
			}
			return req
		}
		a := mk(originA, secA)
		b := mk(originB, secB)
		if Digest("mac", a) == Digest("mac", b) {
			rt.Fatalf("digest collision across authz boundary: (%q,%v) vs (%q,%v)", originA, secA, originB, secB)
		}
	})
}
