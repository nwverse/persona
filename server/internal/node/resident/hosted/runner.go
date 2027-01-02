package hosted

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// RunnerHandoverWithin bounds how long a hot exit waits for the line readers to finish the lines they hold.
const RunnerHandoverWithin = 3 * time.Second

// ReclaimRunnersWait bounds the resident node's startup sweep of runners (AdoptOrReclaimRunners, runner_handover.go):
// each one is given noderunner's own stop window, in parallel, and the sweep never holds up serving for longer than this.
const ReclaimRunnersWait = 15 * time.Second

func RunnerHandoverDir(dataDir string) string {
	return filepath.Join(dataDir, "run", "runner-handover")
}

func RunnerRecordPath(dataDir, conv string) string {
	return filepath.Join(RunnerHandoverDir(dataDir), conv+".json")
}

// RunnerRecords serializes record writes and removals in this process, and remembers what was last written.
// It is the process-long RecordStore for runner handover records. The startup handover entrypoints run before
// a Node/Resident kernel is attached and are reached from the node process entry, so this remains a package
// singleton like the other process-lifecycle handover tables; tests reset it with Clear. W6-5 removed the
// transitional resident.Handle slot and the unused processHotUpgrade injection container around it.
var RunnerRecords = resident.NewRecordStore()

// RetireRunnerRecord removes conv's record, a conversation's or a companion's: its runner ended in this process.
func RetireRunnerRecord(dataDir, conv string) {
	RunnerRecords.Retire([]string{conv, companionRecordKey(conv)}, func() {
		_ = os.Remove(RunnerRecordPath(dataDir, conv))
		_ = os.Remove(CompanionRecordPath(dataDir, conv))
	})
}

// Stream is one attached runner as a sessionhost.Stream; a node that takes the session over reads its client
// directly (runnerRuntime.restore).
type Stream struct {
	client *noderunner.Client
	meta   runnerproto.Metadata
}

func (s *Stream) Next(ctx context.Context) (sessionhost.Frame, error) {
	for {
		if err := ctx.Err(); err != nil {
			return sessionhost.Frame{}, err
		}
		e, err := s.client.Next()
		if err != nil {
			return sessionhost.Frame{}, err
		}
		switch e.Type {
		case runnerproto.EventOutput:
			return sessionhost.Frame{Seq: e.Seq, Data: e.Data}, nil
		case runnerproto.EventExit:
			return sessionhost.Frame{Seq: e.Seq, Ended: true}, nil
		case runnerproto.EventError:
			return sessionhost.Frame{}, errors.New("runner protocol failed")
		}
	}
}

func (s *Stream) Write(_ context.Context, in sessionhost.Input) error {
	return s.client.Send(runnerproto.Request{Type: runnerproto.RequestInput, Seq: in.Seq, Data: in.Data})
}

func (s *Stream) Close() error { return s.client.Close() }

func NewStream(client *noderunner.Client, meta runnerproto.Metadata) *Stream {
	return &Stream{client: client, meta: meta}
}
func (s *Stream) Connection() (*noderunner.Client, runnerproto.Metadata) { return s.client, s.meta }

// AdoptRunner rebuilds the runner process of an attached entry for this node process, reading its output after the
// entry's cursor. It owns the runner's name until the runner ends here or is handed off again.
func AdoptRunner(e sessionhost.Hosted, s *Stream) (*nodeassistant.Runner, error) {
	conv := string(e.Conv)
	r := nodeassistant.NewRunner(conv, e.Runtime, nil)
	if err := r.Claim(context.Background(), conv); err != nil {
		return nil, err
	}
	r.Attach(s.client, s.meta, e.OutSeq)
	return r, nil
}

// RunnerPathsFit refuses a launch none of whose directories can hold conv's runner socket names
// (noderunner.CheckSocketPaths), in words the user can act on: the data folder's path is too long. It runs before
// anything binds a name, the gate socket included; that bind would only fail with "invalid argument".
func RunnerPathsFit(dataDir, conv string) error {
	err := noderunner.CheckSocketPaths(dataDir, conv)
	if errors.Is(err, noderunner.ErrSocketPathTooLong) {
		return sessionexec.Refusal("data_dir_too_long", i18n.Err("rpc-errors.data_dir_too_long", i18n.Args{"folder": dataDir}).Error(), map[string]any{"folder": dataDir})
	}
	return err
}

// LaunchHostedProcess starts child in a runner of its own under dataDir as conv: the stdio host's launch for a
// process the node does not read as a Claude conversation (no gate socket, no prompt cache). The runner keeps it alive
// across node processes; the returned process reads its output until the child ends or the process is handed off.
func LaunchHostedProcess(parent context.Context, dataDir, conv, runtime string, child runnerproto.Child) (*nodeassistant.Runner, error) {
	if err := RunnerPathsFit(dataDir, conv); err != nil {
		return nil, err
	}
	r := nodeassistant.NewRunner(conv, runtime, nil)
	if err := r.Claim(parent, conv); err != nil {
		return nil, err
	}
	if _, err := noderunner.Reclaim(parent, dataDir, conv); err != nil {
		r.Release()
		return nil, err
	}
	binary, err := os.Executable()
	if err != nil {
		r.Release()
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	prepared, err := noderunner.Prepare(ctx, binary, dataDir, filepath.Join(dataDir, "logs"), conv, runnerproto.Resources{})
	if err != nil {
		r.Release()
		return nil, err
	}
	r.Prepared(prepared)
	child.Runtime = runtime
	if err := r.Start(ctx, child); err != nil {
		r.Abort()
		return nil, err
	}
	return r, nil
}
