package node

import (
	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
)

// fileEditor lazily builds the file edit owner. Production construction runs
// initFileEngines; white-box tests may build a Node with only home and logger.
func (n *Node) fileEditor() *filelocal.Editor {
	n.machineEditorOnce.Do(func() {
		if n.machineEditor == nil {
			host := n.filesHost()
			n.machineEditor = filelocal.NewEditor(host, host)
		}
	})
	return n.machineEditor
}

// initFileEngines runs while the Node is built, so concurrent requests only
// read the owner fields.
func (n *Node) initFileEngines() {
	if n.uploads == nil {
		n.uploads = filelocal.NewUploads(uploadFS{})
	}
	editor := n.fileEditor()
	host := n.filesHost()
	n.machineMaker = filelocal.NewMaker(host, host, editor)
}
