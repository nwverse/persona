package node

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type turnResumeKey struct{}

type turnResumeRequest struct {
	OwnerID     string `json:"owner_client_msg_id"`
	After       string `json:"answer_again_after"`
	Checkpoint  int64  `json:"checkpoint_seq"`
	OwnerHash   []byte `json:"owner_text_hash"`
	ClaimToken  string `json:"claim_token"`
	Model       string `json:"model"`
	Effort      string `json:"effort"`
	ConfigDir   string `json:"config_dir"`
	Fingerprint string `json:"model_fingerprint"`
}

func turnResumeFrom(ctx context.Context) *turnResumeRequest {
	req, _ := ctx.Value(turnResumeKey{}).(*turnResumeRequest)
	return req
}

// turnResumeCurrent runs under the conversation typing lock. Unlike ordinary
// answer_again it requires the old process to be gone: a live runner may still
// be about to consume the model result or perform another tool step.
func (n *Node) turnResumeCurrent(ctx context.Context, id string, req *turnResumeRequest) error {
	changed := func(reason string) error {
		return refusal(assistantwire.CodeAnswerAgainChanged, reason, nil)
	}
	if req == nil || req.OwnerID == "" || req.After == "" || req.ClaimToken == "" || req.Checkpoint <= 0 {
		return changed("incomplete automatic resume fence")
	}
	if cause := n.stopCause(id); cause == proto.StopUser || cause == proto.StopExit {
		return changed("the owner stopped the turn")
	}
	n.mu.Lock()
	p := n.procs[id]
	n.mu.Unlock()
	if p != nil && p.alive() {
		return changed("the previous assistant process is still alive")
	}
	if slot := runnerSlots.owner(id); slot != nil && slot.childFinished() {
		select {
		case <-slot.done:
		case <-ctx.Done():
			return changed("the previous runner is still retiring")
		case <-time.After(2 * time.Second):
			return changed("the previous runner is still retiring")
		}
	} else if slot != nil {
		return changed("the previous runner is still alive")
	}
	f, err := n.file(id)
	if err != nil {
		return changed("the original transcript is unavailable")
	}
	if err := n.refresh(id, f); err != nil {
		return err
	}
	items, hasMore, _ := f.PageTurns(0, 1, 2000)
	items = n.echoes.tag(id, echoInTranscript, items)
	boundary, reason := transcript.AssessTurnResume(items, hasMore, req.OwnerID, req.OwnerHash)
	if reason != transcript.TurnResumeEligible || boundary.LastItemID != req.After {
		return changed(string(reason))
	}
	if int64(boundary.LastSeq) != req.Checkpoint {
		return changed("the transcript moved since the manager checkpoint")
	}
	return nil
}

func turnResumeToolDenied(ctx context.Context, id string) (any, bool) {
	req := turnResumeFrom(ctx)
	if req == nil || req.OwnerID == "" {
		return nil, false
	}
	// The context does not cross into hook requests. The process marker does,
	// and is cleared by process replacement/exit.
	return nil, false
}

func isAutoResumePrompt(text string) bool {
	return strings.Contains(text, "persona-answer-again") && strings.Contains(text, "Do not call tools")
}

var _ = errors.Is
