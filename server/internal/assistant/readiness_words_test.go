//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// The readiness's words and bounds, which need no Service: the probe's bound the clients wait past, and the steps the
// turn errors that are nobody's setup to fix give (each in every language, none holding the main conversation in
// setup).

// What a probe may take on the hub, which the clients wait past: web/src/lib/readiness.ts PROBE_HUB_MS and the probe's
// line in docs/protocol/protocol.md ("Main chat readiness") say 202 s. A change here needs them changed too.
func TestReadinessProbeBoundIsWhatClientsWait(t *testing.T) {
	if got := readinessTargetWait + models.HealthCheckTimeout + readinessWaitGet; got != 202*time.Second {
		t.Fatalf("a probe takes up to %v on the hub: change PROBE_HUB_MS and the protocol doc to match", got)
	}
}

func TestImageLimitReadinessDoesNotBlock(t *testing.T) {
	if readinessBlocks(ReadinessStep{State: StepProblem, Code: proto.TurnErrorImagesTooLarge}) {
		t.Fatal("images_too_large must not hold the main conversation in setup mode")
	}
	s := withKnowledge(&Service{})
	titles := map[string]bool{}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		st := s.readinessStep(lang, StepModel, StepProblem, proto.TurnErrorImagesTooLarge, "mac", "gw", "")
		if st.Title == "" || strings.Contains(st.Title, "images_too_large") || st.Detail == "" || strings.Contains(st.Detail, "images_too_large") {
			t.Errorf("%s: missing localization: %q / %q", lang, st.Title, st.Detail)
		}
		if st.Action != nil {
			t.Errorf("%s: unexpected model-setup action %+v", lang, st.Action)
		}
		titles[st.Title] = true
	}
	if len(titles) != 3 {
		t.Errorf("expected distinct localized titles in en/zh-Hans/ja, got %v", titles)
	}
}

// context_too_long mirrors images_too_large in readiness: the StepProblem does not block setup, the localized step
// has real copy in every language and no model-settings action.
func TestContextTooLongReadinessDoesNotBlock(t *testing.T) {
	if readinessBlocks(ReadinessStep{State: StepProblem, Code: proto.TurnErrorContextTooLong}) {
		t.Fatal("context_too_long must not hold the main conversation in setup mode")
	}
	s := withKnowledge(&Service{})
	titles := map[string]bool{}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		st := s.readinessStep(lang, StepModel, StepProblem, proto.TurnErrorContextTooLong, "mac", "gw", "")
		if st.Title == "" || strings.Contains(st.Title, "context_too_long") || st.Detail == "" || strings.Contains(st.Detail, "context_too_long") {
			t.Errorf("%s: missing localization: %q / %q", lang, st.Title, st.Detail)
		}
		if st.Action != nil {
			t.Errorf("%s: unexpected model-setup action %+v", lang, st.Action)
		}
		titles[st.Title] = true
	}
	if len(titles) != 3 {
		t.Errorf("expected distinct localized titles in en/zh-Hans/ja, got %v", titles)
	}
}

func TestUpstreamUnavailableReadinessStaysNonBlockingInAllLocales(t *testing.T) {
	if readinessBlocks(ReadinessStep{State: StepProblem, Code: proto.TurnErrorUpstreamUnavailable}) {
		t.Fatal("upstream_unavailable must not put readiness into setup mode or block sending")
	}
	s := withKnowledge(&Service{})
	titles := map[string]bool{}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		st := s.readinessStep(lang, StepModel, StepProblem, proto.TurnErrorUpstreamUnavailable, "mac", "gw", "test_assistant")
		if st.Title == "" || strings.Contains(st.Title, "upstream_unavailable") ||
			st.Detail == "" || strings.Contains(st.Detail, "upstream_unavailable") ||
			st.Action == nil || st.Action.ID != "test_assistant" {
			t.Fatalf("%s: %+v", lang, st)
		}
		titles[st.Title] = true
	}
	if len(titles) != 3 {
		t.Fatalf("expected 3 distinct localized titles, got %v", titles)
	}
}

// Readiness words it in every language, offers trying again rather than setting up a model, and does not hold the
// main conversation in setup. Only a node that announces assistant_tool_search_fallback sends every tool there from
// now on, so only for one the words say so; an older node's (or one the manager cannot ask) are plain retry advice.
func TestToolSearchRefusalReadinessStep(t *testing.T) {
	d := Device{ID: "mac", Name: "mac"}
	for _, tc := range []struct {
		name     string
		s        *Service
		fallback bool
	}{
		{"a node that falls back", withKnowledge(&Service{devs: toolSearchDevs{announced: true}}), true},
		{"an older node", withKnowledge(&Service{devs: toolSearchDevs{}}), false},
		{"no node to ask", withKnowledge(&Service{}), false},
	} {
		details := map[string]bool{}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			st := tc.s.toolSearchWords(lang, d, tc.s.readinessStep(lang, StepModel, StepProblem, proto.TurnErrorToolSearchUnsupported, "mac", "gw", "test_assistant"))
			if st.Title == "" || strings.Contains(st.Title, "tool_search_unsupported") || st.Detail == "" || strings.Contains(st.Detail, "tool_search_unsupported") {
				t.Errorf("%s, %s: %q / %q", tc.name, lang, st.Title, st.Detail)
			}
			details[st.Detail] = true
			if lang == i18n.En && strings.Contains(st.Detail, "every tool") != tc.fallback {
				t.Errorf("%s: %q", tc.name, st.Detail)
			}
		}
		if len(details) != 3 {
			t.Errorf("%s: not worded in each language: %v", tc.name, details)
		}
	}
	other := (withKnowledge(&Service{devs: toolSearchDevs{announced: true}})).toolSearchWords(i18n.En, d,
		(withKnowledge(&Service{})).readinessStep(i18n.En, StepModel, StepProblem, proto.TurnErrorModelRoute, "mac", "gw", "connect_model"))
	if strings.Contains(other.Detail, "every tool") {
		t.Errorf("another code took the tool-search words: %q", other.Detail)
	}
	if readinessBlocks(ReadinessStep{State: StepProblem, Code: proto.TurnErrorToolSearchUnsupported}) {
		t.Error("a tool-search refusal holds the main conversation in setup")
	}
}

// toolSearchDevs are the manager's computers, whose nodes announced assistant_tool_search_fallback when announced.
type toolSearchDevs struct {
	Devices
	announced bool
}

func (d toolSearchDevs) NodeAnnounced(_, capability string) bool {
	return d.announced && capability == nodeproto.AssistantToolSearchFallback
}
