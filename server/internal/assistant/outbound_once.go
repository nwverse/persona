package assistant

import "github.com/nwverse/persona/server/internal/assistant/outboundonce"

type outboundOnce = outboundonce.Once

func outboundKey(self, tool, text, summary string, scope ...string) string {
	return outboundonce.Key(self, tool, text, summary, scope...)
}
