package extmgr

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Speech setup (#23457, docs/extensions/volcengine-speech.md "Recommending it"): whether the hub can do the speech
// meetings and calls need, and, when it cannot, the service it recommends with a few steps, so the web and the phone
// say so where speech is turned on without deciding it themselves. Meetings: the assistant's readiness
// (meeting_transcription_ready); the offer is the built-in Volcengine extension, which needs one key. Calls: a voice
// extension runs with an upstream; nothing is offered for them until a voice upstream takes that key (#1229).

// Volcengine's console pages the steps open (docs/extensions/volcengine-speech.md "Setting it up").
const (
	volcConsoleURL = "https://console.volcengine.com/speech/new"
	volcKeysURL    = "https://console.volcengine.com/speech/new/setting/apikeys?projectName=default"
)

// speechSetupRoutes registers the route on the manager's API mux. The pattern is a literal so the hub's route-scope
// scan reads it; its scope is "-" (full credentials only). It is not a kept route: while the manager is away, clients
// show what they showed before (no offer).
func (h *Manager) speechSetupRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/extensions/-/speech-setup", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, h.speechSetup(r.Context(), h.requestLang(r)))
	})
}

// speechSetup is the answer in language l.
func (h *Manager) speechSetup(ctx context.Context, l i18n.Lang) extwire.SpeechSetup {
	out := extwire.SpeechSetup{}
	ps := h.extensions
	if ps == nil || ps.reg == nil {
		return out
	}
	ctx = i18n.With(ctx, l)
	for _, p := range ps.reg.List() {
		if !p.Record.Enabled || p.Full == nil {
			continue
		}
		if v := ps.summaryView(ctx, p); v.Kind == "voice" && (v.Status == host.StateRunning || v.Status == host.StateStopped) {
			out.Calls.Ready = true
			break
		}
	}
	choice, known := h.meetingChoice(ctx)
	out.Meetings.Ready = known && choice.Ready
	if !out.Meetings.Ready && known {
		out.Meetings.Offer = h.volcMeetingsOffer(ctx, choice, l)
	}
	return out
}

// meetingChoice is the assistant's meeting transcription choice and whether it transcribes now; not known while the
// assistant does not answer.
func (h *Manager) meetingChoice(ctx context.Context) (assistantwire.MeetingTranscriptionChoice, bool) {
	res, err := buswire.Call(ctx, assistantCaller(h.callAssistant), assistantwire.MeetingTranscriptionChoiceMethod, assistantwire.MeetingTranscriptionChoose{})
	return res, err == nil
}

// volcMeetingsOffer is what the built-in Volcengine extension offers meetings the hub cannot transcribe now: the steps
// and its key while it has none, its settings (Use for Meeting Transcription) while meetings use another service, and
// nothing once meetings use it with a key (then it is set up but failing, and the meeting's own words say why) or
// without the extension in this build.
func (h *Manager) volcMeetingsOffer(ctx context.Context, choice assistantwire.MeetingTranscriptionChoice, l i18n.Lang) *extwire.SpeechSetupOffer {
	ps := h.extensions
	p := ps.reg.Get(volcID(ps.modules()))
	if !isVolc(ps.modules(), p) || p.Problem != "" {
		return nil
	}
	keyed := ps.reg.SecretsSet(ctx, p)[volcSecretKey(ps.modules())]
	if keyed && p.Record.Enabled && choice.Extension == volcRef(ps.modules()) {
		return nil
	}
	t := func(key string) string { return i18n.T(l, "hub-volc_extension.setup_"+key) }
	offer := &extwire.SpeechSetupOffer{Extension: wireids.ExtensionID(p.Record.ID), Name: volcName(p, l), Title: t("meetings_title"),
		EnableFirst: !p.Record.Enabled, Steps: []extwire.SpeechSetupStep{}}
	if keyed {
		offer.Summary, offer.Action = t("meetings_use_summary"), t("action_use")
		return offer
	}
	offer.Summary, offer.Action, offer.Secret = t("meetings_summary"), t("action_key"), volcSecretKey(ps.modules())
	offer.Steps = []extwire.SpeechSetupStep{
		{Title: t("step_service_title"), Description: t("step_service_description"), URL: volcConsoleURL, LinkLabel: t("step_service_link")},
		{Title: t("step_key_title"), Description: t("step_key_description"), URL: volcKeysURL, LinkLabel: t("step_key_link")},
		{Title: t("step_paste_title"), Description: t("step_paste_description")},
	}
	return offer
}

// volcName is the extension's name in l.
func volcName(p *extension.Extension, l i18n.Lang) string {
	return p.L10n.Name(l, p.Full.Name)
}
