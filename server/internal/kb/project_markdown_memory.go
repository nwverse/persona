package kb

import (
	"context"
	"os"

	"github.com/nwverse/persona/server/internal/kb/kbdocadapt/markdown"
)

// RunProjectMarkdownMemory binds an owner operation to an existing publication directory.
// Readers continue to load published rules from the original relative path.
func RunProjectMarkdownMemory(ctx context.Context, archive, kind, slug string, in markdown.Request) (any, error) {
	if (kind != KindProject && kind != KindTopic) || !agentNoteID(slug) {
		return nil, errAgentNote
	}
	root, err := os.OpenRoot(archive)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	category, err := openAgentNoteDir(root, kind)
	if err != nil {
		return nil, err
	}
	defer category.Close()
	project, err := openAgentNoteDir(category, slug)
	if err != nil {
		return nil, err
	}
	defer project.Close()
	return markdown.NewProject(project, agentNoteBytes).Run(ctx, in)
}
