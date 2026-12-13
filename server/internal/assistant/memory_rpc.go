package assistant

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// memorySpaces are the tracks whose memory an extension may be shown, the main track first.
func (s *Service) memorySpaces(ctx context.Context) []string {
	out := []string{""}
	for _, e := range s.tracks(ctx) {
		if e.Slug != "" {
			out = append(out, e.Slug)
		}
	}
	return out
}

// memoryCallError codes what reaching the assistant's memory failed on as the conversations' calls code it: no
// assistant computer, or one not connected, is machine_offline.
func memoryCallError(err error) error {
	switch {
	case errors.Is(err, errNoAssistantMachine):
		return &rpc.Error{Code: assistantwire.CodeMachineOffline, Message: "the assistant's computer is not set up"}
	case errors.Is(err, errMemoryMachineOffline):
		return &rpc.Error{Code: assistantwire.CodeMachineOffline, Message: "the assistant's computer is not connected"}
	}
	return conversationsCallError(err)
}

// errMemoryMachineOffline: the assistant's computer has not reported its home yet, so its memory cannot be found.
var errMemoryMachineOffline = errors.New("assistant machine is offline")
