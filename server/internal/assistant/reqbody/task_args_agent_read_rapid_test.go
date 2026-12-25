package reqbody

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// agentReadHandlerInput mirrors the strict struct tools.go decodes agent_read arguments into (including the embedded
// transcriptReadOptions fields), so the property compares the gate target against the exact handler schema (#41795).
type agentReadHandlerInput struct {
	Machine      string `json:"machine"`
	SessionID    string `json:"session_id"`
	Turns        int    `json:"turns"`
	IncludeTools bool   `json:"include_tools"`
	MaxBytes     int    `json:"max_bytes"`
	Mode         string `json:"mode"`
	Offset       *int   `json:"offset"`
}

var agentReadKeys = []string{
	"machine", "MACHINE", "Machine",
	"session_id", "SESSION_ID", "Session_Id", "SeSsIoN_Id",
	"id", "ID", "Id",
	"turns", "TURNS", "Turns",
	"tail", "TAIL",
	"mode", "include_tools", "max_bytes", "offset",
	"note", "extra_field",
}

var agentReadStrings = []string{"box", "box1", "closed-agent", "unbound-agent", "a1", "sidew001", "", "agent-7"}

func agentReadJSONValue(t *rapid.T) json.RawMessage {
	switch rapid.IntRange(0, 8).Draw(t, "value kind") {
	case 0:
		raw, _ := json.Marshal(rapid.SampledFrom(agentReadStrings).Draw(t, "string"))
		return raw
	case 1:
		return json.RawMessage(strconv.Itoa(rapid.IntRange(-3, 9).Draw(t, "integer")))
	case 2:
		return json.RawMessage(rapid.SampledFrom([]string{"true", "false", "null"}).Draw(t, "literal"))
	case 3:
		raw, _ := json.Marshal(map[string]any{"n": rapid.IntRange(0, 5).Draw(t, "n")})
		return raw
	case 4:
		raw, _ := json.Marshal([]any{rapid.IntRange(0, 3).Draw(t, "n")})
		return raw
	case 5:
		return json.RawMessage(`"unterminated`)
	case 6:
		return json.RawMessage(`{broken`)
	case 7:
		return json.RawMessage(`undefined`)
	default:
		return json.RawMessage(`"x"`)
	}
}

// randomAgentReadArgs builds objects with repeated and case-variant keys (encoding/json keeps the last matching key
// in stream order), plus non-object and malformed payloads.
func randomAgentReadArgs(t *rapid.T) json.RawMessage {
	switch rapid.IntRange(0, 4).Draw(t, "payload shape") {
	case 1:
		return json.RawMessage(rapid.SampledFrom([]string{
			`["box","a1"]`, `"box"`, `42`, `true`, `null`, ``, `   `,
		}).Draw(t, "non-object"))
	case 2:
		return json.RawMessage(`{`)
	case 3:
		return json.RawMessage(`{"machine":"box","session_id":"a1",`)
	default:
		var buf bytes.Buffer
		buf.WriteByte('{')
		n := rapid.IntRange(1, 8).Draw(t, "pair count")
		for i := range n {
			if i > 0 {
				buf.WriteByte(',')
			}
			key := rapid.SampledFrom(agentReadKeys).Draw(t, "key")
			rawKey, _ := json.Marshal(key)
			buf.Write(rawKey)
			buf.WriteByte(':')
			buf.Write(agentReadJSONValue(t))
		}
		buf.WriteByte('}')
		if rapid.Bool().Draw(t, "trailing tokens") {
			buf.WriteString(rapid.SampledFrom([]string{` {"x":1}`, ` garbage`, `,`}).Draw(t, "suffix"))
		}
		return buf.Bytes()
	}
}

// TestRapidAgentReadTargetMatchesHandler is the parser equivalence invariant from server/REVIEW.md: whenever the
// handler accepts agent_read arguments and resolves a session, the gate's shared decoder must return byte-identical
// machine/session values.
func TestRapidAgentReadTargetMatchesHandler(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		raw := randomAgentReadArgs(rt)
		var handler agentReadHandlerInput
		if err := DecodeAgentReadArgs(raw, &handler); err != nil {
			return // the tool rejects it; the gate's permissive extraction never executes a call
		}
		machine, sessionID, err := DecodeAgentReadTarget(raw)
		if err != nil {
			rt.Fatalf("handler accepted %s but target decoding failed: %v", raw, err)
		}
		if machine != handler.Machine || sessionID != handler.SessionID {
			rt.Fatalf("target divergence for %s: handler=%q/%q gate=%q/%q",
				raw, handler.Machine, handler.SessionID, machine, sessionID)
		}
		// Map iteration in FoldIDAlias must not make repeated decoding of the same input diverge (#41816).
		normalized, err := normalizeAgentReadArgs(raw)
		if err != nil {
			rt.Fatalf("normalization failed after handler success for %s: %v", raw, err)
		}
		for range 8 {
			again, err := normalizeAgentReadArgs(raw)
			if err != nil || !bytes.Equal(again, normalized) {
				rt.Fatalf("normalization nondeterministic for %s: %s vs %s (%v)", raw, normalized, again, err)
			}
			var repeat agentReadHandlerInput
			if err := DecodeAgentReadArgs(raw, &repeat); err != nil {
				rt.Fatalf("handler decode diverged on repeat for %s: %v", raw, err)
			}
			m, s, err := DecodeAgentReadTarget(raw)
			if err != nil || m != machine || s != sessionID {
				rt.Fatalf("target decode diverged on repeat for %s: %q/%q err=%v", raw, m, s, err)
			}
		}
	})
}

// TestAgentReadDuplicateCaseKeysAfterTailFold pins the review counterexample: folding tail re-marshals the map in
// ASCII order, so SESSION_ID precedes session_id and the handler's last-key-wins value is the canonical one. The
// gate must decode the same normalized bytes (#41795).
func TestAgentReadDuplicateCaseKeysAfterTailFold(t *testing.T) {
	raw := json.RawMessage(`{"machine":"box","session_id":"closed-agent","SESSION_ID":"unbound-agent","tail":1}`)
	var handler agentReadHandlerInput
	if err := DecodeAgentReadArgs(raw, &handler); err != nil {
		t.Fatalf("handler decode: %v", err)
	}
	if handler.SessionID != "closed-agent" {
		t.Fatalf("handler resolved %q, want closed-agent", handler.SessionID)
	}
	machine, sessionID, err := DecodeAgentReadTarget(raw)
	if err != nil {
		t.Fatalf("target decode: %v", err)
	}
	if machine != "box" || sessionID != "closed-agent" {
		t.Fatalf("gate target = %q/%q, want box/closed-agent", machine, sessionID)
	}
}

// TestFoldIDAliasConflictsEveryCaseVariant deterministically rejects when any case-insensitive canonical spelling
// disagrees with the alias value, regardless of Go's randomized map iteration (#41816).
func TestFoldIDAliasConflictsEveryCaseVariant(t *testing.T) {
	for _, tc := range []struct {
		raw, canonical, alias, want string
	}{
		{
			raw:       `{"machine":"box","session_id":"closed-agent","Turns":1,"TURNS":2,"tail":1}`,
			canonical: "turns", alias: "tail", want: `"turns" and "tail" must match`,
		},
		{
			raw:       `{"id":"a1","session_id":"a1","SESSION_ID":"b2"}`,
			canonical: "session_id", alias: "id", want: `"session_id" and "id" must match`,
		},
	} {
		for range 64 {
			norm, err := FoldIDAlias(json.RawMessage(tc.raw), tc.canonical, tc.alias)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("FoldIDAlias(%s, %s): norm=%s err=%v; want %q", tc.canonical, tc.alias, norm, err, tc.want)
			}
			var in agentReadHandlerInput
			if err := DecodeAgentReadArgs(json.RawMessage(tc.raw), &in); err == nil {
				t.Fatalf("handler accepted conflicting variants %s: %+v", tc.raw, in)
			}
			if _, _, err := DecodeAgentReadTarget(json.RawMessage(tc.raw)); err == nil {
				t.Fatalf("target decoder accepted conflicting variants %s", tc.raw)
			}
		}
	}
}

// TestFoldIDAliasConsistentCaseVariantsStable asserts all-decoder results are byte-identical across repeated calls
// when every case variant agrees with the alias.
func TestFoldIDAliasConsistentCaseVariantsStable(t *testing.T) {
	const raw = `{"machine":"box","session_id":"closed-agent","Turns":1,"TURNS":1,"tail":1}`
	var wantNorm string
	for range 64 {
		norm, err := FoldIDAlias(json.RawMessage(raw), "turns", "tail")
		if err != nil {
			t.Fatalf("FoldIDAlias: %v", err)
		}
		if wantNorm == "" {
			wantNorm = string(norm)
		} else if string(norm) != wantNorm {
			t.Fatalf("normalization diverged: %s vs %s", wantNorm, norm)
		}
		var in agentReadHandlerInput
		if err := DecodeAgentReadArgs(json.RawMessage(raw), &in); err != nil {
			t.Fatalf("DecodeAgentReadArgs: %v", err)
		}
		if in.Turns != 1 || in.SessionID != "closed-agent" {
			t.Fatalf("handler resolved %+v, want turns=1 session=closed-agent", in)
		}
		machine, sessionID, err := DecodeAgentReadTarget(json.RawMessage(raw))
		if err != nil || machine != "box" || sessionID != "closed-agent" {
			t.Fatalf("target = %q/%q err=%v, want box/closed-agent", machine, sessionID, err)
		}
	}
}
