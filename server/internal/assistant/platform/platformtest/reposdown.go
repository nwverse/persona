package platformtest

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
)

// ReposDown is a fake for OverrideRepos whose reads of a task's repository links fail while Down is on, as a database
// gone for a moment; Store, the database, answers them otherwise.
type ReposDown struct {
	Store *repositorystore.Store
	Down  atomic.Bool
}

// TodoRepositories is Store's, or an error while Down is on.
func (d *ReposDown) TodoRepositories(ctx context.Context, id string) (repository.TaskSet, error) {
	if d.Down.Load() {
		return repository.TaskSet{}, errors.New("task repositories unreadable")
	}
	return d.Store.TodoRepositories(ctx, id)
}
