package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/exttranscribe"
)

func dictationModeOf(v Settings) string {
	if v.DictationTranscriptionMode != nil && (*v.DictationTranscriptionMode == "hub" || *v.DictationTranscriptionMode == "device") {
		return *v.DictationTranscriptionMode
	}
	return "auto"
}
func dictationExtensionOf(v Settings) string {
	if v.DictationTranscriptionExtension != nil {
		return *v.DictationTranscriptionExtension
	}
	return ""
}

func (s *Service) readDictationSettings(v *Settings, mode, extension json.RawMessage) string {
	if mode != nil {
		if json.Unmarshal(mode, &v.DictationTranscriptionMode) != nil || v.DictationTranscriptionMode == nil || !slices.Contains([]string{"auto", "hub", "device"}, *v.DictationTranscriptionMode) {
			return "bad_dictation_mode"
		}
	}
	if extension != nil {
		if json.Unmarshal(extension, &v.DictationTranscriptionExtension) != nil || v.DictationTranscriptionExtension == nil {
			return "bad_dictation_extension"
		}
		v.DictationTranscriptionInstall = nil
		ref := *v.DictationTranscriptionExtension
		if ref != "" {
			parts := strings.Split(ref, "/")
			if len(parts) != 2 || parts[0] == "" || parts[1] == "" || strings.TrimSpace(ref) != ref || s.trans == nil || !s.trans.IsTranscriptionContribution(ref) {
				return "bad_dictation_extension"
			}
			install := s.trans.TranscriptionInstall(ref)
			v.DictationTranscriptionInstall = &install
		}
	}
	return ""
}

func (s *Service) dictationRefOf(v Settings) (string, bool) {
	ref := dictationExtensionOf(v)
	if ref == "" {
		return s.transcriptionRefOf(v)
	}
	return ref, v.DictationTranscriptionInstall == nil || (s.trans != nil && s.trans.TranscriptionInstall(ref) == *v.DictationTranscriptionInstall)
}
func (s *Service) dictationTarget(ctx context.Context) (string, string, error) {
	v := s.settings(ctx)
	if dictationExtensionOf(v) == "" {
		return s.transcriptionTarget(ctx)
	}
	ref, ok := s.dictationRefOf(v)
	if !ok {
		return ref, "", errNotChosen
	}
	return ref, dictationChoice(v), nil
}
func dictationChoice(v Settings) string {
	ref := dictationExtensionOf(v)
	install := ""
	if v.DictationTranscriptionInstall != nil {
		install = *v.DictationTranscriptionInstall
	}
	return ref + "|" + install
}

// dictationAsker is what the readiness of a contribution chosen for dictation alone is asked with. A dictation that
// follows the meetings' choice has none of its own to ask.
func (s *Service) dictationAsker() exttranscribe.Asker {
	return s.transcriptionAsker(func(v Settings) exttranscribe.Choice {
		ref, chosen := s.dictationRefOf(v)
		return exttranscribe.Choice{Key: dictationChoice(v), Ref: ref, Chosen: chosen && dictationExtensionOf(v) != ""}
	})
}

// dictationReadyNow is dictation_transcription_ready: whether dictation's contribution can transcribe, whatever the
// recording extension does. It never waits for the contribution.
func (s *Service) dictationReadyNow(v Settings) bool {
	if _, chosen := s.dictationRefOf(v); !chosen {
		return false
	}
	if dictationExtensionOf(v) == "" {
		return s.transcriptionReady.Look(s.runCtx(), s.meetingAsker())
	}
	return s.dictationReady.Look(s.runCtx(), s.dictationAsker())
}
