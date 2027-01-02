package startflow

import (
	"context"
	"maps"

	"github.com/nwverse/persona/server/internal/proto"
)

// A start may name the host it opens in (session.start's host, #2576): one of the machine's enabled hosts, instead of
// its default host. Carried in the start's context, like an adopted pane (panes_actions.go).

type startHostKey struct{}

// WithHost has the start in ctx open in host kind ("" : the default host).
func WithHost(ctx context.Context, kind string) context.Context {
	if kind == "" {
		return ctx
	}
	return context.WithValue(ctx, startHostKey{}, kind)
}

func HostFrom(ctx context.Context) string {
	k, _ := ctx.Value(startHostKey{}).(string)
	return k
}

type startToolEnvKey struct{}

// WithToolEnv attaches sanitized per-task tool environment overrides to ctx for session start and pane launch.
func WithToolEnv(ctx context.Context, env map[string]string) context.Context {
	if len(env) == 0 {
		return ctx
	}
	return context.WithValue(ctx, startToolEnvKey{}, maps.Clone(env))
}

func ToolEnv(ctx context.Context) map[string]string {
	if ctx == nil {
		return nil
	}
	env, _ := ctx.Value(startToolEnvKey{}).(map[string]string)
	return env
}

// ompResumeSendKey carries what a session.start resuming a session brought besides its prompt (node.go): the images and
// the client_msg_id, so the message a resumed omp gets is the one the client sent, deduplicated like any send.
type ompResumeSendKey struct{}

type ompResumeSend struct {
	images      []proto.Image
	clientMsgID string
}

func WithOmpResumeSend(ctx context.Context, images []proto.Image, clientMsgID string) context.Context {
	if len(images) == 0 && clientMsgID == "" {
		return ctx
	}
	return context.WithValue(ctx, ompResumeSendKey{}, ompResumeSend{images: images, clientMsgID: clientMsgID})
}

func ResumeInput(ctx context.Context) ([]proto.Image, string) {
	extra, _ := ctx.Value(ompResumeSendKey{}).(ompResumeSend)
	return extra.images, extra.clientMsgID
}

func DefaultHost(ctx context.Context) context.Context {
	return context.WithValue(ctx, startHostKey{}, "")
}
