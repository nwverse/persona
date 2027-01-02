package assistant

import (
	"context"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskfiles"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The task files' side of the root package (#7891, #10511, internal/assistant/task/taskfiles): the to-do book's field
// type, the names the rest of the package calls them by, and the collaborator wiring for the component.
// Which files a task's Agent hands over, their copies, what each task handed over so far and the turn's whole answer
// are the component's.

// taskFile is one file a task handed over, the component's File under the root's name: a receipt (tasks_follow.go), a
// quiet notice (quiet.go) and a task notice (supervise_events.go) carry it.
type taskFile taskfiles.File

// local is where the conversation finds f: its copy, else the original (task_files_test.go).
func (f taskFile) local() string { return taskfiles.Local(taskfiles.File(f)) }

// prompt is f as a notice or a supervision message lists it (task_files_test.go).
func (f taskFile) prompt() prompts.TaskFile { return taskfiles.Prompt(taskfiles.File(f)) }

// taskFilePaths are the files reply hands over (task_cancel_untouched.go).
func taskFilePaths(reply string) []string { return taskfiles.Paths(reply) }

// taskFilePrompts is files as a notice or a supervision message lists them (quiet.go, supervise_digest.go).
func taskFilePrompts(files []taskFile) []prompts.TaskFile {
	return taskfiles.Prompts(componentTaskFiles(files))
}

// taskFiles is the Service's task files. They hold no state but the to-do book's taskFileRecords field, so each use
// makes them on that field, on a Service a test builds as a literal too.
func (s *Service) taskFiles() *taskfiles.Component {
	return taskfiles.New(s, &s.tasks.taskFileRecords,
		taskfiles.WithRouting(
			func(ctx context.Context, sid string) bool {
				_, ok := s.reporterOf(ctx, sid)
				return ok
			},
			func(ctx context.Context) string { return s.settings(ctx).Main },
		),
		taskfiles.WithMachines(
			s.sameMachine,
			func(id string) string {
				if m, ok := s.fleetMachineByID(id, false); ok {
					return m.Home
				}
				return ""
			},
		),
		taskfiles.WithTransfer(
			func(ctx context.Context, machine, p string) (string, []byte, error) {
				name, _, data, err := s.readAttachment(ctx, machine, p)
				return name, data, err
			},
			s.uploadBytesInto,
			s.lastTurnItems,
		),
	)
}

// taskFilesTask is what the task files read of t: its id, the conversation that opened it, its supervisor's and
// whether it is quiet.
func taskFilesTask(t todobook.Todo) taskfiles.Task {
	supervisor := ""
	if t.Supervision != nil {
		supervisor = t.Supervision.Supervisor
	}
	return taskfiles.NewTask(t.ID, t.Origin, supervisor, t.Quiet)
}

// taskFilesNow is task id's files, oldest first (supervise_digest.go, task_cancel_untouched.go).
func (s *Service) taskFilesNow(id string) []taskFile {
	return taskFilesOf(s.tasks.taskFileRecords.Now(id))
}

// keepTaskFiles merges files into task id's list and answers it (task_cancel_untouched_test.go).
func (s *Service) keepTaskFiles(id string, files []taskFile) []taskFile {
	return taskFilesOf(s.tasks.taskFileRecords.Keep(id, componentTaskFiles(files)))
}

// taskReceiver is the conversation told of task t's result, whose computer its files are copied to
// (park_watch_route.go, supervise_digest.go, tasks_follow.go).
func (s *Service) taskReceiver(ctx context.Context, t todobook.Todo) string {
	return s.taskFiles().Receiver(ctx, taskFilesTask(t))
}

// deliverTaskFiles copies the files reply hands over from the Agent's computer (from) to the conversation's (to), and
// answers everything task t handed over so far (supervise_digest.go, tasks_follow.go).
func (s *Service) deliverTaskFiles(ctx context.Context, t todobook.Todo, from, to, reply string) []taskFile {
	return taskFilesOf(s.taskFiles().Deliver(ctx, taskFilesTask(t), from, to, reply))
}

// taskAnswer is a turn's last assistant text whole (done.go, supervise_accept_gaps.go, tasks_follow.go).
func (s *Service) taskAnswer(ctx context.Context, machine, sid string, items []proto.Item, text string) string {
	return s.taskFiles().Answer(ctx, machine, sid, items, text)
}

// lastTurnAnswer is the latest turn's answer whole (supervise_digest.go, supervise_review_next.go).
func (s *Service) lastTurnAnswer(ctx context.Context, machine, sid string) string {
	return s.taskFiles().LastTurnAnswer(ctx, machine, sid)
}

// taskFilesOf is files under the root's name; nil when there are none.
func taskFilesOf(files []taskfiles.File) []taskFile {
	var out []taskFile
	for _, f := range files {
		out = append(out, taskFile(f))
	}
	return out
}

// componentTaskFiles is files as the component takes them; nil when there are none.
func componentTaskFiles(files []taskFile) []taskfiles.File {
	var out []taskfiles.File
	for _, f := range files {
		out = append(out, taskfiles.File(f))
	}
	return out
}
