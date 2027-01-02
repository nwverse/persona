package codexterminal

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
)

func (n Identity) LegacyHome() string {
	if n.Pool != nil {
		home := n.Pool.LegacyHome()
		if home != "" {
			return home
		}
	}
	return n.Home
}

func (n Identity) Path(id string) string {
	return n.PathIn(id, nil)
}

func (n Identity) PathIn(id string, pass *codexhistory.Pass) string {
	if s, ok := n.Pool.Source(id); ok {
		return codexhistory.RolloutPathIn(s.Home(), s.Thread(), pass)
	}
	return codexhistory.RolloutPathIn(n.LegacyHome(), id, pass)
}

func (n Identity) TitleIn(id string, pass *codexhistory.Pass) (string, bool) {
	if s, ok := n.Pool.Source(id); ok {
		return codexhistory.ThreadTitleIn(s.Home(), s.Thread(), pass)
	}
	return codexhistory.ThreadTitleIn(n.Home, id, pass)
}
