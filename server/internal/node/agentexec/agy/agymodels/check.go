package agymodels

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// checkTimeout bounds Settings › Models' "Test": no answer by then is a failure. A request through a shared gateway
// queues behind the account's other traffic; the caller's own deadline tightens it. It is the same bound the other
// launcher checks use.
const checkTimeout = 150 * time.Second

func checkDeadline(ctx context.Context) time.Duration {
	if dl, ok := ctx.Deadline(); ok {
		if remaining := time.Until(dl); remaining > 0 && remaining < checkTimeout {
			return remaining
		}
	}
	return checkTimeout
}

// CheckRun probes an Antigravity launcher through the isolated model.run path (HOME=isoHome, strict zero-tool
// settings) so background model_config.* tests expose wrapper or isolation failures instead of returning a false
// positive from an unisolated interactive probe.
func (r *Runs) CheckRun(ctx context.Context, name, model, prompt string) proto.LauncherCheck {
	builtinAgyBacked := false
	quotaScope := ""
	if id, isProfile := profileID(name); isProfile {
		quotaScope = profile.Scope(id)
	} else {
		managed, hasRuntime, builtin, label, runtimeScope := r.checks.Runtime(name)
		if hasRuntime && !managed {
			if !builtin {
				return proto.LauncherCheck{
					Agent: agyAgent,
					Error: fmt.Sprintf("%s runs on runtime %s, which can't answer model.run requests", name, label),
				}
			}
			builtinAgyBacked = true
			quotaScope = runtimeScope
		} else if !managed {
			quotaScope = r.checks.QuotaScope(name)
		}
	}

	ctx, cancel := context.WithTimeout(ctx, checkDeadline(ctx))
	defer cancel()
	timedOut := &rpc.Error{
		Code:    proto.CodeModelRunTimeout,
		Message: fmt.Sprintf("no answer in %s", checkTimeout.Round(time.Second)),
	}
	start := time.Now()
	ans, err := r.Invoke(ctx, agentexec.ModelInvokeRequest{Params: proto.ModelRunParams{
		Launcher: name,
		Model:    model,
		Prompt:   prompt,
		Purpose:  "launcher.check",
	}, Timeout: timedOut, VerifiedRuntime: builtinAgyBacked})
	res := proto.LauncherCheck{
		Agent:      agyAgent,
		QuotaScope: quotaScope,
		Millis:     int(time.Since(start).Milliseconds()),
	}
	if err != nil {
		if errors.Is(err, timedOut) || ctx.Err() != nil {
			res.Error = timedOut.Message
			return res
		}
		msg := strings.TrimPrefix(err.Error(), "model.run: ")
		res.Error = r.sanitizer.SummarizeOutput(msg)
		if res.Error == "" {
			res.Error = r.sanitizer.RedactAndClip(msg, 400)
		}
		return res
	}
	answer := textfmt.ClipText(textfmt.StripTerminalEscapes(ans.Text), 200)
	if answer == "" {
		res.Error = "empty answer"
		return res
	}
	res.OK = true
	res.Model = ans.Model
	res.Answer = answer
	return res
}
