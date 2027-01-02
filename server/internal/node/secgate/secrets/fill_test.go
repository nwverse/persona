package secrets

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

const fillTestPassword = "synthetic-password-7c41e2a9"

// stageFillForTest stages values for a fill call as the manager does: a key, then the values sealed to it.
func stageFillForTest(t *testing.T, s *Stage, values ...string) (proto.SecretStageResult, error) {
	t.Helper()
	out, err := s.Answer(json.RawMessage(`{"check":true,"fill":true}`), true)
	if err != nil {
		skipWhereStagingIsRefused(t, err)
		t.Fatalf("check: %v", err)
	}
	k := out.(proto.SecretStageResult)
	raw := make([][]byte, 0, len(values))
	for _, v := range values {
		raw = append(raw, []byte(v))
	}
	sealed, err := proto.SealSecretFill(k.Key, k.KeyID, raw)
	if err != nil {
		t.Fatal(err)
	}
	params, _ := json.Marshal(proto.SecretStageParams{KeyID: k.KeyID, Sealed: sealed, Fill: true})
	res, err := s.Answer(params, true)
	if err != nil {
		return proto.SecretStageResult{}, err
	}
	return res.(proto.SecretStageResult), nil
}

func TestFillTicketsAndStartTicketsDoNotMix(t *testing.T) {
	s := newStage()
	fill, err := stageFillForTest(t, s, "short", fillTestPassword)
	if err != nil || fill.Ticket == "" {
		t.Fatalf("stage fill = %+v, %v", fill, err)
	}
	if s.has(fill.Ticket) || s.reserve(fill.Ticket) || s.take(fill.Ticket, true) != nil {
		t.Fatal("an Agent start could take a fill's values")
	}
	// take above dropped it, as a start that names a ticket it may not use does: stage again.
	fill, _ = stageFillForTest(t, s, "short", fillTestPassword)
	env, err := stageForTest(t, s, envVar("GITHUB_TOKEN", handoffTestValue))
	if err != nil {
		t.Fatal(err)
	}
	if s.TakeFill(env.Ticket) != nil || !s.has(env.Ticket) {
		t.Fatal("a browser call could take an Agent's values, or dropped them")
	}
	values := s.TakeFill(fill.Ticket)
	if len(values) != 2 || string(values[0]) != "short" || string(values[1]) != fillTestPassword {
		t.Fatalf("TakeFill = %q", values)
	}
	if s.TakeFill(fill.Ticket) != nil {
		t.Fatal("a fill ticket worked twice")
	}
	if strings.Contains(string(s.scrub.Line([]byte(`{"a":"short"}`))), "***") {
		t.Fatal("a fill value went into the process-wide scrubber (short ones would garble every output)")
	}
	// A sealed Agent hand-off does not open as fills, nor the other way round.
	out, _ := s.Answer(json.RawMessage(`{"check":true}`), true)
	k := out.(proto.SecretStageResult)
	sealed, _ := proto.SealSecretEnv(k.Key, k.KeyID, []proto.SecretEnvVar{envVar("GITHUB_TOKEN", handoffTestValue)})
	params, _ := json.Marshal(proto.SecretStageParams{KeyID: k.KeyID, Sealed: sealed, Fill: true})
	if _, err := s.Answer(params, true); err == nil {
		t.Fatal("an Agent hand-off was staged as fills")
	}
	for _, bad := range [][]string{{}, {"a\x00b"}, {strings.Repeat("x", proto.SecretFillValueMost+1)}, slices.Repeat([]string{"x"}, proto.SecretFillMost+1)} {
		if _, err := stageFillForTest(t, s, bad...); err == nil {
			t.Errorf("staged %d bad value(s)", len(bad))
		}
	}
}
