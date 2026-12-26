package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/exttranscribe"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/i18n"
)

const transcriptionInfoTimeout = 3 * time.Second

func meetingTranscriptionDefaultOf(v Settings) string {
	return settings.MeetingTranscriptionDefault(v.MeetingTranscriptionDefault)
}

func meetingTranscriptionExtensionOf(v Settings) string {
	return settings.MeetingTranscriptionExtension(v.MeetingTranscriptionExtension)
}

func meetingGlossaryOf(v Settings) []string {
	return settings.MeetingGlossary(v.MeetingGlossary)
}

func (s *Service) readMeetingTranscriptionSettings(v *Settings, mode, glossary, extension json.RawMessage) string {
	if code := settings.DecodeMeetingTranscriptionModeGlossary(&v.MeetingTranscriptionDefault, &v.MeetingGlossary, mode, glossary); code != "" {
		return code
	}
	if extension != nil {
		if err := json.Unmarshal(extension, &v.MeetingTranscriptionExtension); err != nil || v.MeetingTranscriptionExtension == nil {
			return "bad_transcription_extension"
		}
		v.MeetingTranscriptionInstall = nil // the body's never counts
		if ref := *v.MeetingTranscriptionExtension; ref != "" {
			parts := strings.Split(ref, "/")
			if len(parts) != 2 || parts[0] == "" || parts[1] == "" || strings.TrimSpace(ref) != ref ||
				s.trans == nil || !s.trans.IsTranscriptionContribution(ref) {
				return "bad_transcription_extension"
			}
			// The installation named now: one uninstalled and installed again, or another extension installed with its
			// id, is not chosen until the owner names it again (transcriptionRefOf).
			install := s.trans.TranscriptionInstall(ref)
			v.MeetingTranscriptionInstall = &install
		}
	}
	return ""
}

// transcriptionRefOf is the contribution v chooses (meeting_transcription_extension: "" the built-in one) and whether
// it may transcribe: another extension's only while it is the installation the owner named (a choice stored before
// installations were pinned is taken as it is).
func (s *Service) transcriptionRefOf(v Settings) (ref string, ok bool) {
	ref = meetingTranscriptionExtensionOf(v)
	if ref == "" || v.MeetingTranscriptionInstall == nil {
		return ref, true
	}
	return ref, s.trans != nil && s.trans.TranscriptionInstall(ref) == *v.MeetingTranscriptionInstall
}

// errNotChosen: the extension the owner named was uninstalled (and another installed with its id): it is not
// chosen until the owner names it again.
var errNotChosen = errors.New("the transcription extension the owner named is not installed as it was named")

// transcriptionTarget is the contribution a job dials now (transcriptionRefOf with the settings in effect) and the
// choice it is (transcriptionChoice); errNotChosen when it may not transcribe.
func (s *Service) transcriptionTarget(ctx context.Context) (ref, choice string, err error) {
	v := s.settings(ctx)
	ref, ok := s.transcriptionRefOf(v)
	if !ok {
		return ref, s.transcriptionChoice(v), errNotChosen
	}
	return ref, s.transcriptionChoice(v), nil
}

// transcriptionChoice is what a readiness answer, and a live job, is for: the contribution v chooses, with the
// installation it is pinned to.
func (s *Service) transcriptionChoice(v Settings) string {
	choice := meetingTranscriptionExtensionOf(v) + "|"
	if v.MeetingTranscriptionInstall != nil {
		choice += *v.MeetingTranscriptionInstall
	}
	return choice
}

// meetingAsker is what the readiness of the contribution chosen for meetings is asked with (exttranscribe.Readiness).
func (s *Service) meetingAsker() exttranscribe.Asker {
	return s.transcriptionAsker(func(v Settings) exttranscribe.Choice {
		ref, chosen := s.transcriptionRefOf(v)
		return exttranscribe.Choice{Key: s.transcriptionChoice(v), Ref: ref, Chosen: chosen}
	})
}

func (s *Service) transcriptionAsker(choice func(Settings) exttranscribe.Choice) exttranscribe.Asker {
	return exttranscribe.Asker{
		Transcribers: func() exttranscribe.Transcribers { return s.trans },
		Choice: func(ctx context.Context) (exttranscribe.Choice, bool) {
			v, ok := s.settingsLastGood(ctx)
			if !ok {
				return exttranscribe.Choice{}, false
			}
			return choice(v), true
		},
		Timeout:  transcriptionInfoTimeout,
		Announce: func() { broadcastSettingsChanged(s.runCtx(), s) },
	}
}

// transcriptionReadinessChanged: the extensions' registry changed: the answers are asked again (and stand meanwhile).
func (s *Service) transcriptionReadinessChanged() {
	s.transcriptionReady.Changed()
	s.dictationReady.Changed()
}

// transcriptionReadinessReset: the transcribers changed (SetExtensions): no answer stands until one is asked.
func (s *Service) transcriptionReadinessReset() {
	s.transcriptionReady.Reset()
	s.dictationReady.Reset()
}

// transcriptionSettingsChanged: the settings changed; only another choice of contribution drops an answer.
func (s *Service) transcriptionSettingsChanged(ctx context.Context) {
	if v, ok := s.settingsLastGood(ctx); ok {
		s.transcriptionReady.Choose(s.transcriptionChoice(v))
		s.dictationReady.Choose(dictationChoice(v))
	}
}

// The meeting_transcription_ready answers: the chosen contribution can transcribe, and the recording extension runs to
// use it. Dictation needs no recording (dictationReadyNow). transcriptionReadyLook never waits (a page);
// transcriptionReadyNow asks first when the answer is not fresh.
func (s *Service) transcriptionReadyLook() bool {
	return s.recordingOn() && s.transcriptionReady.Look(s.runCtx(), s.meetingAsker())
}

func (s *Service) transcriptionReadyNow() bool {
	return s.recordingOn() && s.transcriptionReady.Refresh(s.runCtx(), s.meetingAsker())
}

// transcriptionReadyCached is the answer as it stands, without a probe: the knowledge base asks it under its locks
// (the first upload naming the hub), after the upload's handler waited for one (transcriptionReadyAwait).
func (s *Service) transcriptionReadyCached() bool {
	return s.recordingOn() && s.transcriptionReady.Cached()
}

// transcriptionReadyAwait is transcriptionReadyNow for a mode decided now (a meeting upload): while no answer stands
// (none yet, or the choice just changed) it waits for the probe in flight, or its own, at most a probe's time.
func (s *Service) transcriptionReadyAwait() bool {
	ctx, cancel := context.WithTimeout(s.runCtx(), transcriptionInfoTimeout+time.Second)
	defer cancel()
	return s.recordingOn() && s.transcriptionReady.Await(ctx, s.meetingAsker())
}

func (s *Service) transcriptionReadyLoop(ctx context.Context) {
	go s.dictationReady.Loop(ctx, s.dictationAsker())
	s.transcriptionReady.Loop(ctx, s.meetingAsker())
}

func (s *Service) getMeetingTranscriptionDefault(ctx context.Context) (string, error) {
	out, err := json.Marshal(map[string]any{
		"meeting_transcription_default": meetingTranscriptionDefaultOf(s.settings(ctx)),
		"meeting_transcription_ready":   s.transcriptionReadyNow(),
	})
	return string(out), err
}

func (s *Service) setMeetingTranscriptionDefault(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var mode string
	if err := json.Unmarshal(raw, &mode); err != nil || (mode != "device" && mode != "hub") {
		return nil, i18n.Err("assistant-meeting.bad_transcription_mode")
	}
	if s.store() == nil {
		return nil, i18n.Err("assistant-settings_tool.meeting_transcription_no_database")
	}
	before := meetingTranscriptionDefaultOf(s.settings(ctx))
	if mode == before {
		return &ownChange{summary: i18n.T(s.lang(ctx), "assistant-settings_tool.meeting_transcription_unchanged")}, nil
	}
	ready := s.transcriptionReadyNow()
	return &ownChange{cardText: func(l i18n.Lang) string {
		key := "assistant-settings_tool.change_meeting_transcription_default"
		if !ready {
			key = "assistant-settings_tool.meeting_transcription_not_ready"
		}
		return i18n.T(l, key, i18n.Args{
			"before": i18n.T(l, "assistant-settings_tool.meeting_transcription_"+before),
			"after":  i18n.T(l, "assistant-settings_tool.meeting_transcription_"+mode),
		})
	}, apply: func(ctx context.Context) (string, error) {
		// The database may have gone away while the approval card was open.
		if s.store() == nil {
			return "", i18n.Err("assistant-settings_tool.meeting_transcription_no_database")
		}
		if _, err := s.updateSettings(ctx, func(v *Settings) error { v.MeetingTranscriptionDefault = &mode; return nil }); err != nil {
			return "", err
		}
		s.settingsChanged(ctx)
		return i18n.T(s.lang(ctx), "assistant-settings_tool.meeting_transcription_applied", i18n.Args{
			"mode": i18n.T(s.lang(ctx), "assistant-settings_tool.meeting_transcription_"+mode),
		}), nil
	}}, nil
}

const codeBadMeetingGuard = settings.CodeBadMeetingGuard

func meetingQuietMinutesOf(v Settings) int {
	return settings.MeetingQuietMinutes(v.MeetingQuietMinutes)
}
func meetingLimitMinutesOf(v Settings) int {
	return settings.MeetingLimitMinutes(v.MeetingLimitMinutes)
}
func meetingQuietAutoEndOf(v Settings) bool {
	return v.MeetingQuietAutoEnd != nil && *v.MeetingQuietAutoEnd
}
func meetingRoomWebReadOf(v Settings) bool {
	return v.MeetingRoomWebRead != nil && *v.MeetingRoomWebRead
}
func checkMeetingGuard(in Settings) error {
	return settings.CheckMeetingGuard(in.MeetingQuietMinutes, in.MeetingLimitMinutes)
}

func putMeetingGuard(v *Settings, in Settings) {
	if in.MeetingQuietMinutes != nil {
		v.MeetingQuietMinutes = in.MeetingQuietMinutes
	}
	if in.MeetingLimitMinutes != nil {
		v.MeetingLimitMinutes = in.MeetingLimitMinutes
	}
	if in.MeetingQuietAutoEnd != nil {
		v.MeetingQuietAutoEnd = in.MeetingQuietAutoEnd
	}
	if in.MeetingRoomWebRead != nil {
		v.MeetingRoomWebRead = in.MeetingRoomWebRead
	}
}
