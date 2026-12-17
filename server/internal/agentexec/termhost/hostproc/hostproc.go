// Package hostproc is the narrow process-table port the terminal hosts use to inspect process trees: a process's
// parent, controlling terminal and command line. The node package owns the platform-specific table readers
// (/proc, sysctl, ps, the Windows snapshot) and adapts them to Lister; the execution-domain hosts depend only on this
// value and interface, never on the node process kernel.
//
//persona:layer library
package hostproc

import "context"

// Proc is one process as the tree inspection reads it: its parent pid, its controlling terminal ("" when none) and
// its command line (argv[0] plus the rest as the scanner parsed it). It is a value object built through NewProc; its
// fields stay unexported so the library declares no exported-field record.
type Proc struct {
	ppid int
	tty  string
	cmd  string
}

// NewProc builds a process-table value.
func NewProc(ppid int, tty, cmd string) Proc {
	return Proc{ppid: ppid, tty: tty, cmd: cmd}
}

// PPID is the parent process id.
func (p Proc) PPID() int { return p.ppid }

// TTY is the controlling terminal ("" when none).
func (p Proc) TTY() string { return p.tty }

// Cmd is the process command line.
func (p Proc) Cmd() string { return p.cmd }

// Lister reads the process table keyed by pid.
type Lister interface {
	List(ctx context.Context) (map[int]Proc, error)
}

// ListFunc adapts a plain function to a Lister.
type ListFunc func(context.Context) (map[int]Proc, error)

// List implements Lister.
func (f ListFunc) List(ctx context.Context) (map[int]Proc, error) { return f(ctx) }
