// Package taskfiles is the files a finished task hands over (#10511, docs/assistant/agent-work.md "Files a task hands
// over"): the paths a task's Agent names in its final reply, their copies from the Agent's computer to the computer of
// the conversation that hears of the task, what each task handed over so far, how a notice or a supervision message
// lists them, and the turn's whole answer they are read from. It moved out of the root package as one component
// (docs/server/architecture.md "The assistant root package"; a move announced on #19908): it reaches the rest of the
// assistant only through its Host and explicit construction-time collaborator options, and the root reaches it only
// through its exported names.
//
//persona:layer application
package taskfiles

import (
	"context"
	"errors"
	"reflect"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	errHostCallUnavailable   = errors.New("taskfiles host call unavailable")
	errReadFileUnavailable   = errors.New("taskfiles file reader unavailable")
	errUploadFileUnavailable = errors.New("taskfiles file uploader unavailable")
)

// Host is what the task files take from the rest of the assistant beyond their construction-time collaborators: the
// platform's base (node calls and logging) (docs/server/architecture.md "The assistant root package"). The root
// *Service satisfies it directly.
type Host interface {
	platform.Base
}

// Option configures explicit construction-time collaborators on a Component.
type Option func(*Component)

// WithRouting wires conversation routing collaborators used by Receiver:
//   - reporting: whether conversation sid is a reporting conversation (omitted or nil defaults to false);
//   - mainConversation: the main conversation of the assistant's settings (omitted or nil defaults to "").
func WithRouting(
	reporting func(ctx context.Context, sid string) bool,
	mainConversation func(ctx context.Context) string,
) Option {
	return func(c *Component) {
		c.reportingFn = reporting
		c.mainConversationFn = mainConversation
	}
}

// WithMachines wires fleet machine collaborators used by Deliver:
//   - sameMachine: whether a and b are the same computer (omitted or nil fails closed to false so cross-machine
//     transfers are never silently skipped);
//   - machineHome: home directory of computer id as the fleet knows it (omitted or nil defaults to "").
func WithMachines(
	sameMachine func(a, b string) bool,
	machineHome func(id string) string,
) Option {
	return func(c *Component) {
		c.sameMachineFn = sameMachine
		c.machineHomeFn = machineHome
	}
}

// WithTransfer wires file-transfer and turn-read collaborators used by Deliver and LastTurnAnswer:
//   - readFile: reads file p on computer machine (omitted or nil fails closed with an error);
//   - uploadFile: writes data as name on computer machine to dest (omitted or nil fails closed with an error);
//   - lastTurnItems: reads the latest turn's items for session sid on machine (omitted or nil returns nil, false).
func WithTransfer(
	readFile func(ctx context.Context, machine, p string) (name string, data []byte, err error),
	uploadFile func(ctx context.Context, machine, name string, data []byte, dest string) (string, error),
	lastTurnItems func(ctx context.Context, machine, sid string) ([]proto.Item, bool),
) Option {
	return func(c *Component) {
		c.readFileFn = readFile
		c.uploadFileFn = uploadFile
		c.lastTurnItemsFn = lastTurnItems
	}
}

// Task is what the task files read of a task: its id, the conversation that opened it, its supervisor's conversation
// ("" when it is not supervised) and whether it is quiet. The root makes one of its to-do with NewTask.
type Task struct {
	id, origin, supervisor string
	quiet                  bool
}

// NewTask is task id, opened by conversation origin, supervised by conversation supervisor ("" when none), quiet when
// quiet.
func NewTask(id, origin, supervisor string, quiet bool) Task {
	return Task{id: id, origin: origin, supervisor: supervisor, quiet: quiet}
}

// Component is the task files on one Book. It keeps no state of its own: the root makes one on each use, on the Book
// its to-do book holds.
type Component struct {
	host Host
	book *Book

	reportingFn        func(ctx context.Context, sid string) bool
	mainConversationFn func(ctx context.Context) string
	sameMachineFn      func(a, b string) bool
	machineHomeFn      func(id string) string
	readFileFn         func(ctx context.Context, machine, p string) (name string, data []byte, err error)
	uploadFileFn       func(ctx context.Context, machine, name string, data []byte, dest string) (string, error)
	lastTurnItemsFn    func(ctx context.Context, machine, sid string) ([]proto.Item, bool)
}

// New is the task files on h, reading and writing book, with optional construction-time collaborators.
// Omitted or nil collaborators fail closed without panicking.
func New(h Host, book *Book, opts ...Option) *Component {
	if isNilValue(h) {
		h = nil
	}
	c := &Component{host: h, book: book}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func (c *Component) call(ctx context.Context, device, method string, params, out any) error {
	if c == nil || isNilValue(c.host) {
		return errHostCallUnavailable
	}
	return c.host.Call(ctx, device, method, params, out)
}

func (c *Component) logf(format string, args ...any) {
	if c == nil || isNilValue(c.host) {
		return
	}
	c.host.Logf(format, args...)
}

func (c *Component) reporting(ctx context.Context, sid string) bool {
	if c == nil || c.reportingFn == nil {
		return false
	}
	return c.reportingFn(ctx, sid)
}

func (c *Component) mainConversation(ctx context.Context) string {
	if c == nil || c.mainConversationFn == nil {
		return ""
	}
	return c.mainConversationFn(ctx)
}

func (c *Component) sameMachine(a, b string) bool {
	if c == nil || c.sameMachineFn == nil {
		return false
	}
	return c.sameMachineFn(a, b)
}

func (c *Component) machineHome(id string) string {
	if c == nil || c.machineHomeFn == nil {
		return ""
	}
	return c.machineHomeFn(id)
}

func (c *Component) readFile(ctx context.Context, machine, p string) (string, []byte, error) {
	if c == nil || c.readFileFn == nil {
		return "", nil, errReadFileUnavailable
	}
	return c.readFileFn(ctx, machine, p)
}

func (c *Component) uploadFile(ctx context.Context, machine, name string, data []byte, dest string) (string, error) {
	if c == nil || c.uploadFileFn == nil {
		return "", errUploadFileUnavailable
	}
	return c.uploadFileFn(ctx, machine, name, data, dest)
}

func (c *Component) lastTurnItems(ctx context.Context, machine, sid string) ([]proto.Item, bool) {
	if c == nil || c.lastTurnItemsFn == nil {
		return nil, false
	}
	return c.lastTurnItemsFn(ctx, machine, sid)
}

func (c *Component) bookNow(id string) []File {
	if c == nil || c.book == nil {
		return nil
	}
	return c.book.Now(id)
}

func (c *Component) bookKeep(id string, files []File) []File {
	if c == nil || c.book == nil {
		if id == "" || len(files) == 0 {
			return nil
		}
		return append([]File(nil), files...)
	}
	return c.book.Keep(id, files)
}

func isNilValue(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return rv.IsNil()
	}
	return false
}
