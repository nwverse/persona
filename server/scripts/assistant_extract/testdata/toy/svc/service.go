// Package svc is a toy of the assistant's root package for assistant_extract's test.
package svc

import (
	"fmt"
	"sync"

	"example.com/toy/svc/platform"
	"example.com/toy/textx"
)

var oneLine = textx.OneLine

// Service is the toy's Service.
type Service struct {
	logf func(format string, args ...any)
	lang string
	// kb is the notes.
	kb    kbState
	kbMu  sync.Mutex
	other int
}

var _ platform.Base = (*Service)(nil)

func (s *Service) language() string { return s.lang }

// Lang and Logf implement platform.Base.
func (s *Service) Lang() string                    { return s.language() }
func (s *Service) Logf(format string, args ...any) { s.logf(format, args...) }

// Summary is the notes with a count.
func (s *Service) Summary() string { return s.kbSummary() + fmt.Sprint(s.other) }
