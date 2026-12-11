package assistant

import "context"

// The root's side of the transcription for extensions (extension_transcribe.go): what the transcription asks of the
// rest of the Service, in its own words.

// extTranscribeJobs are the extensions' jobs running now, which the Service holds (its extTr).
func (s *Service) extTranscribeJobs() *extTranscriptions { return &s.extTr }

// extTranscribeTarget is the contribution a job dials now (transcriptionTarget's ref), or why it may not transcribe.
func (s *Service) extTranscribeTarget(ctx context.Context) (string, error) {
	ref, _, err := s.transcriptionTarget(ctx)
	return ref, err
}
