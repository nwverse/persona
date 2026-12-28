package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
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
