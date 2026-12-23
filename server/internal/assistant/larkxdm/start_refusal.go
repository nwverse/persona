package larkxdm

import (
	"context"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// startRefusalKey is the text for the visitor whose start or message was refused with code ("" none: not a refusal, so
// it may pass by itself). The refusal's own message is the owner's: it may name computers, launchers and sessions.
func startRefusalKey(code string) string {
	switch code {
	case proto.CodeNodeOutdated:
		return "assistant-feishu.larkx_dm_start_refused_outdated"
	case codeVisitorUnsupported, proto.CodeLauncherIncompatible, proto.CodeLauncherKindMissing:
		return "assistant-feishu.larkx_dm_start_refused_launcher"
	case ErrOwnershipUnavailable.Code:
		return "assistant-feishu.larkx_dm_start_refused_records"
	case "bad_request", "visitor_session_mismatch":
		return "assistant-feishu.larkx_dm_start_refused"
	}
	return ""
}

// refusalCode is the code err was refused with, also when no launcher for visitors can run ("" none).
func refusalCode(err error) string {
	var re *rpc.Error
	var m *i18n.Message
	if errors.As(err, &re) {
		return re.Code
	} else if errors.As(err, &m) && m.Key == "assistant-start.launcher_no_substitute" {
		return codeVisitorUnsupported
	}
	return ""
}

// tellRefusal is err, why turn's session did not start or take the message, as the channel's extension is answered: a
// refusal as the text to show the visitor (CodeGuestStartRefused), with what it says itself kept to the log and the
// audit. Another error stays as it is, and so does a shadow turn's, of which the visitor sees nothing.
func tellRefusal(ctx context.Context, h Host, turn assistantwire.LarkxDMGuestTurn, session string, err error) error {
	code := refusalCode(err)
	key := startRefusalKey(code)
	if key == "" {
		return err
	}
	h.Audit(ctx, "failed", code, turn, session)
	h.Logf("larkx dm: visitor turn %s refused (%s): %v", turn.RequestID, code, err)
	if turn.Mode == "shadow" {
		return err
	}
	// The first *rpc.Error is what is sent on; err stays for this process alone.
	return fmt.Errorf("%w: %w", &rpc.Error{Code: assistantwire.CodeGuestStartRefused,
		Message: i18n.T(noticeLangFromQuestion(turn.Question, h.Lang(ctx)), key)}, err)
}

// RecordsUnavailable is err, a book that says whose a session is that could not be read or written, as a refusal.
func RecordsUnavailable(err error) error { return fmt.Errorf("%w: %w", ErrOwnershipUnavailable, err) }
