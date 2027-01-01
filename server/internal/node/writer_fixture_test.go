package node

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codextakeover/codexhandoff"
)

type writerFixture struct {
	codexhandoff.System
	scan func(codexdaemon.Source) ([]codexhandoff.Writer, error)
}

func (p writerFixture) Writers(src codexdaemon.Source) ([]codexhandoff.Writer, error) {
	return p.scan(src)
}

func (p writerFixture) CLIClosed(src codexdaemon.Source) bool {
	writers, err := p.scan(src)
	return err == nil && len(writers) == 0
}

type sharedFixture struct {
	codexhandoff.System
	argv func(context.Context, codexdaemon.Source) ([]string, error)
}

func (p sharedFixture) Shared(ctx context.Context, src codexdaemon.Source) ([]string, error) {
	return p.argv(ctx, src)
}

type stopFixture struct {
	codexhandoff.System
	quit func(context.Context, codexhandoff.Writer) error
}

func (p stopFixture) Stop(ctx context.Context, w codexhandoff.Writer) error { return p.quit(ctx, w) }
func (p stopFixture) PrepareQuit(ctx context.Context, w codexhandoff.Writer) (func() error, error) {
	return func() error { return p.Stop(ctx, w) }, nil
}

type lockFixture struct {
	codexhandoff.System
	held func(codexdaemon.Source) bool
}

func (p lockFixture) Held(src codexdaemon.Source, _ codexhandoff.Inspection) bool { return p.held(src) }

type lockObservation struct {
	codexhandoff.Verification
	check func(codexdaemon.Source) bool
}

func (p lockObservation) Locked(src codexdaemon.Source) bool { return p.check(src) }
func observeLocks(t *testing.T, n *Node, check func(codexdaemon.Source) bool) {
	t.Helper()
	old := n.writerSystem
	driver := n.handoff()
	driver.Verify = lockObservation{driver.Verify, check}
	n.writerSystem = driver
	t.Cleanup(func() { n.writerSystem = old })
}
