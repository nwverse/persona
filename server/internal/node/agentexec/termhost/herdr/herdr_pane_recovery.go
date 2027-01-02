package herdr

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// RecoverStart handles a missing pane on the default server. A nil result
// permits exactly one more start. A refusal replaces the original failure.
func (n *Server) RecoverStart(ctx context.Context, cause error, id string, h interface {
	host.Host
	classicServer
}, refresh func(context.Context, host.Host, string) error, logger *log.Logger) error {
	logf := func(format string, args ...any) {
		if logger != nil {
			logger.Printf(format, args...)
		}
	}
	if n.starter.AutostartOff() {
		logf("start %s: herdr pane_not_found but herdr_autostart is off; leaving the owner-managed server untouched", id)
		return herdrDegradedRefusal(ctx, cause, errors.New("herdr automatic start is disabled; restart herdr on this computer manually"))
	}
	logf("start %s: herdr pane_not_found on the start path; attempting one resync+recycle recovery (#19711)", id)
	if rerr := n.recoverHerdrStartPane(ctx, h, refresh, logf); rerr != nil {
		logf("herdr pane recovery failed: %v (start error: %v)", rerr, cause)
		return herdrDegradedRefusal(ctx, cause, rerr)
	}
	return nil
}

// recoverHerdrStartPane resyncs and recycles the server once after a pane_not_found start failure; nil means the start may be retried. Only one caller recycles (herdr.Starter), the others get its verdict.
func (n *Server) recoverHerdrStartPane(ctx context.Context, h interface {
	host.Host
	classicServer
}, strict func(context.Context, host.Host, string) error, logf func(string, ...any)) (err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), RecoveryWait)
	defer cancel()
	refresh := func(what string) { // best effort: the recycle is the fix
		if err := strict(ctx, h, ""); err != nil {
			logf("herdr pane recovery: %s inventory refresh failed: %v", what, err)
		}
	}
	refresh("strict")
	sock := h.Client().Socket
	finish, err := n.starter.Recycle(ctx, sock, RecycleCooldown, logf)
	if finish == nil {
		return err
	}
	err = errors.New("herdr pane recovery aborted")
	defer func() { finish(err) }()
	if stopErr := h.Client().ServerStop(ctx); stopErr != nil {
		err = fmt.Errorf("stop the degraded herdr server: %w", stopErr)
		return err
	}
	logf("herdr pane recovery: stopped the degraded server on %s for #19711; restarting it", sock)
	if startErr := n.startHerdr(ctx, h, "pane_not_found start recovery (#19711)"); startErr != nil {
		err = fmt.Errorf("restart herdr after pane_not_found: %w", startErr)
		return err
	}
	refresh("post-restart")
	logf("herdr pane recovery: herdr server is back on %s; the start will be retried", sock)
	return nil
}

// herdrDegradedRefusal builds the localized owner-facing refusal; the raw cause and recovery error stay in detail.
func herdrDegradedRefusal(ctx context.Context, cause error, recoveryErr error) error {
	detail := cause.Error()
	if recoveryErr != nil {
		detail += "; recovery: " + recoveryErr.Error()
	}
	return sessionexec.Refusal("engine_missing",
		i18n.T(i18n.From(ctx), "rpc-errors.engine_herdr_degraded", i18n.Args{"engine": proto.EngineNames[proto.EngineHerdr]}),
		map[string]string{"engine": proto.EngineHerdr, "reason": "herdr_degraded", "detail": detail})
}

// RecoverableStart excludes consumed secret tickets and requests for a named server.
func RecoverableStart(err error, workspace string, ticket bool) bool {
	if err == nil || !herdr.IsPaneNotFound(err) || ticket {
		return false
	}
	session, _ := herdr.SplitID(workspace)
	return session == ""
}
