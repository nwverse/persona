package extmgr

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

func TestSourceChatReplyProbe(t *testing.T) {
	for _, tc := range []struct {
		name, channel                string
		proxy, thread, foreignTarget bool
		want                         string
	}{
		{name: "verified", channel: "source", want: "source-chat-reply"},
		{name: "other resolver", channel: "other", want: "cross-channel-reply"},
		{name: "proxy claim", channel: "source", proxy: true, want: "cross-channel-reply"},
		{name: "thread", channel: "source", thread: true, want: "cross-channel-reply"},
		{name: "redirect", channel: "source", foreignTarget: true, want: "cross-channel-reply"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestManager(t)
			reg := connector.NewRegistry(nil)
			h.connectors = reg
			caps := []connector.Capability{connector.CapOutboundSend}
			addTestSender(t, reg, &testOutboundConnector{
				id: "source", name: "Original", proxy: tc.proxy, caps: caps,
				prepareFn: func(_ context.Context, r connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
					target := r.Target
					if tc.foreignTarget {
						target = "elsewhere"
					}
					return connector.OutboundPrepareResult{
						Supported: true, CanonicalTarget: "6001",
						Options: []connector.OutboundOption{{
							OptionKey: "bot", Identity: connector.OutboundIdentityBot,
							ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: target, Disabled: true,
						}},
					}, nil
				},
			})
			addTestSender(t, reg, &testOutboundConnector{
				id: "peer", name: "Other", proxy: true, caps: caps,
				prepareFn: func(_ context.Context, r connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
					if r.Target != "6001" {
						return connector.OutboundPrepareResult{Supported: true}, nil
					}
					if r.ReplyTo != tc.want {
						t.Errorf("got marker %q, want %q", r.ReplyTo, tc.want)
					}
					return connector.OutboundPrepareResult{
						Supported: true,
						Options: []connector.OutboundOption{{
							OptionKey: "owner", Identity: connector.OutboundIdentityUser,
							ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: r.Target,
						}},
					}, nil
				},
			})
			p := assistantwire.InboxOutboundPrepareParams{Channel: tc.channel, Target: "original", ReplyTo: "private-message", ReplyInThread: tc.thread}
			result, err := h.outboundPrepare(t.Context(), p)
			if err != nil || len(result.Options) != 2 || result.Options[0].DispatchTarget != "6001" || result.Options[0].Disabled != tc.thread {
				t.Fatalf("probe: %+v error: %v", result, err)
			}
			p.ReplyTo = "source-chat-reply"
			if _, err = h.outboundPrepare(t.Context(), p); err == nil {
				t.Fatal("caller supplied a trusted probe marker")
			}
		})
	}
}
