package historyadapt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Preserve the N-1 strict environment decoder and unsupported probe behavior
// while running every supported operation against the actual installed program.
type legacyRestProgram struct {
	*smokeProgram
	probes  int
	unknown bool
}

func (p *legacyRestProgram) CallJSON(ctx context.Context, method, path string, data json.RawMessage, lang string, out any) (string, error) {
	var req engineRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return "", err
	}
	if req.Kind == "probe_rest_limit" {
		p.probes++
		return "", errors.New("legacy probe kind rejected")
	}
	if req.Kind == "reply" {
		raw, _ := json.Marshal(req.Result)
		var env struct {
			Sources []struct{ Settings json.RawMessage }
		}
		if json.Unmarshal(raw, &env) == nil {
			for _, source := range env.Sources {
				// These are the settings used by this N-1 fixture. The new
				// setting must be rejected by the real strict JSON decoder.
				var settings struct {
					Profile          string          `json:"profile"`
					NeedsSearchIndex *bool           `json:"needs_search_index"`
					Media            json.RawMessage `json:"media"`
				}
				dec := json.NewDecoder(bytes.NewReader(source.Settings))
				dec.DisallowUnknownFields()
				if err := dec.Decode(&settings); err != nil {
					p.unknown = true
					return "", err
				}
			}
		}
	}
	return p.smokeProgram.CallJSON(ctx, method, path, data, lang, out)
}

type restNoticeHost struct {
	*pairSource
	notices []string
}

func (h *restNoticeHost) Notify(_ context.Context, _, body string) {
	h.notices = append(h.notices, body)
}

func TestLegacyRestCapabilityIsolatesOnlyConfiguredSource(t *testing.T) {
	for _, mode := range []string{"legacy default", "legacy override", "current override"} {
		t.Run(mode, func(t *testing.T) {
			p := newPairFeeds(t, t.TempDir(), 1, 1, &pairFeed{chats: []*pairChat{pairWhole("a", 4)}}, &pairFeed{chats: []*pairChat{pairWhole("b", 4)}})
			if mode != "legacy default" {
				p.h.config.Sources[0].VerySlowRestSeconds = 120
			}
			for i := range p.h.config.Sources {
				p.h.config.Sources[i].Profile = "local"
			}
			h := &restNoticeHost{pairSource: p.h}
			_, dispatch := New(h)
			prog := &legacyRestProgram{smokeProgram: &smokeProgram{pairProgram: runProgram(t)}}
			if mode == "current override" {
				if err := dispatch(t.Context(), prog.smokeProgram, nil); err != nil {
					t.Fatal(err)
				}
			} else if err := dispatch(t.Context(), prog, nil); err != nil {
				t.Fatal("legacy program poisoned the round", err)
			}
			if prog.unknown || p.h.feeds[1].pages == 0 {
				t.Fatal("unknown setting leaked or healthy source starved")
			}
			if mode == "legacy override" {
				if p.h.feeds[0].pages != 0 || prog.probes != 1 || len(h.notices) != 1 || h.notices[0] != i18n.T("en", "assistant-kb_history.step_update") {
					t.Fatal("missing scoped update hint", h.notices, prog.probes)
				}
			} else if p.h.feeds[0].pages == 0 {
				t.Fatal("compatible source did not run")
			}
			if mode == "legacy default" && prog.probes != 0 {
				t.Fatal("default path added a capability probe")
			}
			if _, stop := p.h.assets.ReadStop(); stop {
				t.Fatal("compatibility failure wrote STOP")
			}
		})
	}
}

func TestStatusCorruptionIsIsolatedFromHealthySource(t *testing.T) {
	for _, display := range []string{`"bad event"`, `{"args":42}`, `12`} {
		t.Run(display, func(t *testing.T) {
			p := newPairFeeds(t, t.TempDir(), 1, 1, &pairFeed{chats: []*pairChat{pairWhole("a", 4)}}, &pairFeed{chats: []*pairChat{pairWhole("b", 4)}})
			for i := range p.h.config.Sources {
				p.h.config.Sources[i].Profile = "local"
			}
			path := filepath.Join(p.dir, "history", "status.json")
			raw := `{"source0":{"state":"idle","calls":7,"last_slow":` + display + `,"chats":"bad mirror","custom":{"keep":true}},"source1":{"pace":"bad control"},"opaque":"private invalid row"}`
			if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := readStatus(p.dir)["source0"]; got.Calls != 7 || got.State != "idle" {
				t.Fatalf("unrelated row erased healthy projection: %+v", got)
			}
			_, dispatch := New(p.h)
			if err := dispatch(t.Context(), runProgram(t), nil); err != nil {
				t.Fatal("corruption poisoned healthy source", err)
			}
			if p.h.feeds[0].pages == 0 || p.h.feeds[1].pages != 0 {
				t.Fatal("source isolation failed")
			}
			if _, stop := p.h.assets.ReadStop(); stop {
				t.Fatal("display corruption wrote global STOP")
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var rows map[string]json.RawMessage
			if json.Unmarshal(data, &rows) != nil || string(rows["opaque"]) != `"private invalid row"` || !strings.Contains(string(rows["source0"]), `"keep":true`) {
				t.Fatal("healthy update discarded another source or unknown fields")
			}
			var st history.HistoryState
			st, _, err = p.h.assets.HistoryState("source0-a")
			if err != nil || st.State != history.HistoryDone || readStatus(p.dir)["source0"].State != "done" {
				t.Fatal("healthy progress did not advance", err)
			}
		})
	}
}
