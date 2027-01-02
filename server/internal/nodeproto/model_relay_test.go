package nodeproto_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

func TestModelRelayBodyEncodingClosedSet(t *testing.T) {
	for _, enc := range nodeproto.ModelRelayBodyEncodings {
		if !enc.Valid() {
			t.Fatalf("encoding %q reported invalid", enc)
		}
		if got, ok := nodeproto.ParseModelRelayBodyEncoding(string(enc)); !ok || got != enc {
			t.Fatalf("ParseModelRelayBodyEncoding(%q) = (%q, %v), want (%q, true)", enc, got, ok, enc)
		}
	}

	if nodeproto.ModelRelayBodyEncodingNone.Valid() {
		t.Fatal("ModelRelayBodyEncodingNone must not report Valid()")
	}
	if nodeproto.ModelRelayBodyEncodingUnknown.Valid() {
		t.Fatal("ModelRelayBodyEncodingUnknown must not report Valid()")
	}
	if nodeproto.ModelRelayBodyEncoding("zstd").Valid() {
		t.Fatal("unknown future encoding reported Valid()")
	}

	cases := []struct {
		raw  string
		want nodeproto.ModelRelayBodyEncoding
		ok   bool
	}{
		{"", nodeproto.ModelRelayBodyEncodingNone, true},
		{"   \t\r\n", nodeproto.ModelRelayBodyEncodingNone, true},
		{"gzip", nodeproto.ModelRelayBodyEncodingGzip, true},
		{"  GZIP ", nodeproto.ModelRelayBodyEncodingGzip, true},
		{"zstd", nodeproto.ModelRelayBodyEncodingUnknown, false},
		{"br", nodeproto.ModelRelayBodyEncodingUnknown, false},
		{"unknown", nodeproto.ModelRelayBodyEncodingUnknown, false},
	}
	for _, tc := range cases {
		got, ok := nodeproto.ParseModelRelayBodyEncoding(tc.raw)
		if got != tc.want || ok != tc.ok {
			t.Errorf("ParseModelRelayBodyEncoding(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
		if norm := nodeproto.ModelRelayBodyEncoding(tc.raw).Normalize(); norm != tc.want {
			t.Errorf("ModelRelayBodyEncoding(%q).Normalize() = %q, want %q", tc.raw, norm, tc.want)
		}
	}
}

func TestModelRelayDialWireJSONCompatibility(t *testing.T) {
	// Omitting optional encoding fields keeps wire JSON compatible with older peers.
	plainDial := nodeproto.ModelRelayDial{
		ID:            nodeproto.ModelStreamInitiatorPrefix + "abc-1",
		Provider:      "gw",
		StreamVersion: nodeproto.ModelStreamVersion,
	}
	raw, err := json.Marshal(plainDial)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if _, exists := m["request_body_encodings"]; exists {
		t.Fatalf("empty RequestBodyEncodings must be omitted on wire: %s", raw)
	}

	plainReply := nodeproto.ModelRelayDialReply{StreamVersion: nodeproto.ModelStreamVersion}
	rawReply, err := json.Marshal(plainReply)
	if err != nil {
		t.Fatal(err)
	}
	var rm map[string]any
	if err := json.Unmarshal(rawReply, &rm); err != nil {
		t.Fatal(err)
	}
	if _, exists := rm["accepted_body_encoding"]; exists {
		t.Fatalf("ModelRelayBodyEncodingNone must be omitted on wire: %s", rawReply)
	}

	// Decoding an unknown future encoding from a newer peer must normalize explicitly to ModelRelayBodyEncodingUnknown.
	var futureReply nodeproto.ModelRelayDialReply
	if err := json.Unmarshal([]byte(`{"stream_version":1,"accepted_body_encoding":"zstd"}`), &futureReply); err != nil {
		t.Fatal(err)
	}
	if got := futureReply.AcceptedBodyEncoding.Normalize(); got != nodeproto.ModelRelayBodyEncodingUnknown {
		t.Fatalf("future encoding normalized to %q, want %q", got, nodeproto.ModelRelayBodyEncodingUnknown)
	}
}
