package terminal

import (
	"context"
	"fmt"
	"log"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

type ResumeSite interface {
	StartKind(context.Context) string
	WithResumeHost(context.Context, string) context.Context
	ForkTerminal(context.Context, string) (context.Context, error)
	OpenElsewhereRefusal(string, ...int) error
}

type Resumable interface {
	HasHistory(string) bool
	RequiresResume(string) bool
	CanOpen(string) bool
	ResumeInput(context.Context, string, inputwire.Message, inputwire.SendOptions, string) error
}

type Resume struct {
	hosts   *host.Registry
	panes   *panes.PaneBook
	site    ResumeSite
	session Resumable
}

func NewResume(hosts *host.Registry, panes *panes.PaneBook, site ResumeSite, session Resumable) Resume {
	return Resume{hosts, panes, site, session}
}

// notRunningRefusal refuses, with nothing typed, a send to a session that is not live when the machine's engine
// cannot start sessions (no host.Launcher) or is Orca, instead of trying to resume it there: when the pane it was last
// seen in is still there, its agent is not in front (suspended, in the background); otherwise it is gone. nil when the
// engine can resume it: herdr, and Orca for a session it continues (orcaContinues). A resume (resumeOtherWith) checks
// the engine with EngineRefusal instead: it does not stop at the pane a stopped agent left its shell in.
func (n Resume) notRunningRefusal(ctx context.Context, id string) error {
	h := n.hosts.Get(n.site.StartKind(ctx))
	if h == nil {
		return nil
	}
	checkPane, needHistory := host.ResumePolicy(h)
	if !checkPane {
		return nil
	}
	pane := n.panes.View().LastPane(id)
	if pane != "" {
		if ph, ref := n.hosts.Pane(pane); ph != nil {
			if _, err := ph.Agent(ctx, ref); err == nil {
				log.Printf("send %s: not on the live list; its last pane %s is still open: refused as not in front", id, pane)
				return sessionexec.Refusal(NotInFront, i18n.T(i18n.From(ctx), "rpc-errors.agent_not_in_front"), nil)
			}
		}
	}
	if needHistory && n.session.HasHistory(id) {
		log.Printf("send %s: not on the live list (last pane %q): resuming it in Orca", id, pane)
		return nil
	}
	log.Printf("send %s: not on the live list (last pane %q): refused as not running", id, pane)
	return NotRunningOn(ctx, proto.EngineNames[h.Kind()])
}

// EngineRefusal is a resume's check of the start's engine (resumeOtherWith): one that opens terminals (herdr,
// Orca, Tern) brings the session back in a new one, or in the shell its agent left (resume_status.go). The pane the agent was
// last seen in does not stop it as it stops a message on Orca (notRunningRefusal): a stopped agent leaves its shell
// there (resume_status.go), and a writer still holding the conversation (a Codex suspended there, holding its rollout) is kept out
// by the conversation's own check before this one (codexHeldNow). An engine that cannot start sessions refuses as
// notRunningRefusal does.
func (n Resume) EngineRefusal(ctx context.Context, id string) error {
	if _, ok := n.hosts.Get(n.site.StartKind(ctx)).(host.Launcher); ok {
		return nil
	}
	return n.notRunningRefusal(ctx, id)
}

// CannotStartRefusal refuses a start in host kind, which cannot start sessions; nothing is sent.
func CannotStartRefusal(kind string) error {
	return sessionexec.Refusal("engine_missing", fmt.Sprintf("%s 不支持从手机新开会话，这次没有发送。", proto.EngineNames[kind]), nil)
}

// NoEngineRefusal is why nothing can start on a machine that enables no terminal engine (the empty set); the hub words
// it by its reason (apierr's engineMissingWords, #17057).
func NoEngineRefusal() error {
	return sessionexec.Refusal("engine_missing", i18n.T(i18n.Default, "rpc-errors.engine_none"), map[string]string{"reason": "none"})
}

// ResumeUnknown refuses a resume of an id the computer never had (resumeKnown), or one an extension may not resume
// here (resumeOutsideHealth): the same words for both, so the refusal does not say which. The hub words it in the
// request's language by its code (apierr).
func ResumeUnknown() error {
	return sessionexec.Refusal(proto.CodeResumeUnknown, i18n.T(i18n.Default, "rpc-errors.resume_unknown"), nil)
}

func ReadonlyStartUnsupported() error {
	return sessionexec.Refusal("readonly_unsupported", i18n.T(i18n.Default, "rpc-errors.readonly_unsupported"), nil)
}

func ChangedInputPrompt() error {
	return sessionexec.Refusal(screen.PromptChanged, i18n.T(i18n.Default, "command-input.prompt_changed"), nil)
}
