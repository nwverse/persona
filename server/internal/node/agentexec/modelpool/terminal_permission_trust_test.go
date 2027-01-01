package modelpool

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/screen"
)

// trustDialogPortFake implements only the TerminalPaneHost and
// TerminalSessionGate methods terminalDialog touches; the embedded interfaces
// stay nil and are never called on this path.
type trustDialogPortFake struct {
	TerminalPaneHost
	TerminalSessionGate
	paneText string
	awaiting bool
}

func (f *trustDialogPortFake) ReadPane(context.Context, string, string, int) (string, error) {
	return f.paneText, nil
}

func (f *trustDialogPortFake) AwaitingInput(string) bool { return f.awaiting }

// TestTerminalDialogTrustPhraseInTranscriptDoesNotRefuse pins the P2 follow-up
// to #39730: a live working session whose visible output merely quotes the
// trust wording must not be classified as an open trust dialog. Live mode
// changes (shift+tab) keep working; only a screen that actually renders the
// grant choice is refused as a startup trust prompt.
func TestTerminalDialogTrustPhraseInTranscriptDoesNotRefuse(t *testing.T) {
	transcripts := []string{
		"Here is the command output:\nThe installer asked \"Do you trust this repository?\" and I chose no.\n" +
			"⏺ Finished the review. 3 files changed.\n",
		"Earlier the guide said: trust this folder before running unknown code.\n" +
			"⏺ Tests pass. Ready for the next step.\n",
	}
	for _, text := range transcripts {
		p := &trustDialogPortFake{paneText: text}
		edits := NewTerminalEdits(p, p, nil, nil, nil, &TerminalPicks{}, nil, nil, nil, 0)
		held, err := edits.terminalDialog(context.Background(), "s1", "p1")
		if err != nil {
			t.Fatalf("transcript %q: terminalDialog returned error %v, want nil (no DialogRefusal)", text, err)
		}
		if held {
			t.Fatalf("transcript %q: terminalDialog held=true, want false for plain working output", text)
		}
	}
}

// TestTerminalDialogRealTrustPromptStillRefused keeps the startup trust-dialog
// refusal working for both the legacy folder wording and the repository wording,
// including a half-drawn frame whose Yes choice is already rendered.
func TestTerminalDialogRealTrustPromptStillRefused(t *testing.T) {
	prompts := []string{
		"Do you trust this folder?\n  > Yes, I trust this folder\n    No, exit\n",
		"Trust this repository?\n/home/alice/work/my-repo\n\n" +
			"❯ No, exit\n  Yes, I trust this repository\n",
		"Trust this repository?\n/home/alice/work/my-repo\n\n" +
			"  1. No, exit\n❯ 2. Yes, I trust this repository\n",
	}
	for _, text := range prompts {
		p := &trustDialogPortFake{paneText: text}
		edits := NewTerminalEdits(p, p, nil, nil, nil, &TerminalPicks{}, nil, nil, nil, 0)
		held, err := edits.terminalDialog(context.Background(), "s1", "p1")
		if err == nil {
			t.Fatalf("prompt %q: terminalDialog returned no error, want DialogRefusal", text)
		}
		if editErrorCode(err) != screen.DialogOpen {
			t.Fatalf("prompt %q: error code = %q, want %q (%v)", text, editErrorCode(err), screen.DialogOpen, err)
		}
		if held {
			t.Fatalf("prompt %q: terminalDialog held=true with error, want false", text)
		}
	}
}

// TestTerminalDialogHalfDrawnTrustFrameNotRefusedWithoutCursor pins fail-closed
// parity with the pre-#39730 check: a frame that shows the wording and choices
// but no locatable option cursor is not evidence enough to refuse a live mode
// change; the queue path re-probes before sending keys.
func TestTerminalDialogHalfDrawnTrustFrameNotRefusedWithoutCursor(t *testing.T) {
	text := "Trust this repository?\n/home/alice/work/my-repo\n\n" +
		"  No, exit\n  Yes, I trust this repository\n"
	p := &trustDialogPortFake{paneText: text}
	edits := NewTerminalEdits(p, p, nil, nil, nil, &TerminalPicks{}, nil, nil, nil, 0)
	held, err := edits.terminalDialog(context.Background(), "s1", "p1")
	if err != nil {
		t.Fatalf("half-drawn frame: unexpected refusal error %v", err)
	}
	if held {
		t.Fatal("half-drawn frame: held=true, want false")
	}
}
