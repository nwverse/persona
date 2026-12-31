package orca

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestTerminalChangedRefusalCarriesReasonAndEnglishWords(t *testing.T) {
	err := TerminalChangedRefusal()
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("not rpc.Error: %v", err)
	}
	var data TerminalChangedData
	if err := json.Unmarshal(re.Data, &data); err != nil {
		t.Fatalf("unmarshal data: %v", err)
	}
	wantWords := i18n.T(i18n.En, "rpc-errors.agent_busy_terminal_changed")
	if re.Code != "agent_busy" || data.Reason != "terminal_changed" || data.Delivered != "none" || re.Message != wantWords {
		t.Fatalf("got code=%q data=%+v msg=%q, want agent_busy/terminal_changed/none/%q", re.Code, data, re.Message, wantWords)
	}
}

func TestEngineMissingReasonAndError(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		installed bool
		want      string
	}{
		{"incompatible beats uninstalled", orcart.ErrIncompatible, false, EngineIncompatible},
		{"incompatible while installed", orcart.ErrIncompatible, true, EngineIncompatible},
		{"not installed", orcart.ErrNotRunning, false, EngineNotInstalled},
		{"not running when installed", orcart.ErrNotRunning, true, EngineNotRunning},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reason := EngineMissingReason(tc.err, tc.installed)
			if reason != tc.want {
				t.Fatalf("EngineMissingReason = %q, want %q", reason, tc.want)
			}
			err := EngineMissingError(tc.err, reason)
			var re *rpc.Error
			if !errors.As(err, &re) {
				t.Fatalf("not rpc.Error: %v", err)
			}
			var data EngineMissingData
			if err := json.Unmarshal(re.Data, &data); err != nil {
				t.Fatalf("unmarshal data: %v", err)
			}
			wantMsg := i18n.T(i18n.Default, "rpc-errors.engine_"+tc.want, i18n.Args{"engine": proto.EngineNames[proto.EngineOrca]})
			if re.Code != engineMissingCode || re.Message != wantMsg || data.Engine != proto.EngineOrca ||
				data.Reason != tc.want || data.Detail != tc.err.Error() || data.Delivered != "none" {
				t.Fatalf("got code=%q msg=%q data=%+v", re.Code, re.Message, data)
			}
		})
	}
}

func TestStartIDAcceptsValidAndFallsBackOnInvalid(t *testing.T) {
	const fallback = "generatedfallbackid"
	if got := StartID("0d000000-0000-4000-8000-00000000c0de", func() string { return fallback }); got != "0d000000-0000-4000-8000-00000000c0de" {
		t.Fatalf("valid id = %q", got)
	}
	for _, bad := range []string{"", "bad/id", "has space", "-leading-dash"} {
		if got := StartID(bad, func() string { return fallback }); got != fallback {
			t.Fatalf("StartID(%q) = %q, want %q", bad, got, fallback)
		}
	}
}
