package node

import (
	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/proto"
)

// fileOperations holds the standalone machineops/local OperationRegistry and
// the optional per-node write-cancellation test hook.
type fileOperations struct {
	reg        filelocal.OperationRegistry
	afterWrite func()
}

func (o *fileOperations) get(id string) (proto.FileOperation, bool) {
	return o.reg.Get(id)
}

func (n *Node) runFileOperation(id, kind string, run func(*filelocal.OperationReporter) (any, error)) (out any, err error) {
	reporter, err := n.fileOps.reg.Start(id, kind)
	if err != nil {
		return nil, err
	}
	defer func() { reporter.Finish(err) }()
	return run(reporter)
}
