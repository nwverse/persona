//go:build unix

package browserhost

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"

	"github.com/nwverse/persona/server/internal/osproc"
)

// ErrProfileLocked reports that another live process holds the profile lock.
var ErrProfileLocked = errors.New("profile is owned by live node process")

// ProfileLock is an exclusive cross-process lock on one stable profile lock file. The kernel releases the flock when
// the holding process exits or closes the descriptor, so a crashed node leaves no stale lock state.
type ProfileLock struct {
	f    *os.File
	path string
	once sync.Once
}

// LockProfile opens path as a regular private file without following symlinks and takes an exclusive nonblocking
// flock. On contention it returns an error wrapping ErrProfileLocked with the best-effort recorded owner text. The
// descriptor is close-on-exec so child processes never inherit the lock, and the file is kept on release so every
// process locks the same inode.
func LockProfile(path, owner string) (*ProfileLock, error) {
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, &os.PathError{Op: "open profile lock", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	closeWith := func(err error) (*ProfileLock, error) {
		_ = f.Close()
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		return closeWith(&os.PathError{Op: "stat profile lock", Path: path, Err: err})
	}
	if !st.Mode().IsRegular() {
		return closeWith(fmt.Errorf("profile lock %s is not a regular file", path))
	}
	if st.Mode().Perm() != 0o600 {
		if err := f.Chmod(0o600); err != nil {
			return closeWith(&os.PathError{Op: "chmod profile lock", Path: path, Err: err})
		}
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			record := readProfileLockRecord(f)
			if record == "" {
				record = "unknown"
			}
			return closeWith(fmt.Errorf("profile %s: %w (owner: %s)", path, ErrProfileLocked, record))
		}
		return closeWith(&os.PathError{Op: "flock profile lock", Path: path, Err: err})
	}
	if err := f.Truncate(0); err != nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return closeWith(&os.PathError{Op: "truncate profile lock", Path: path, Err: err})
	}
	if _, err := f.Seek(0, 0); err != nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return closeWith(&os.PathError{Op: "seek profile lock", Path: path, Err: err})
	}
	if owner != "" {
		if _, err := io.WriteString(f, owner); err != nil {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			return closeWith(&os.PathError{Op: "write profile lock", Path: path, Err: err})
		}
	}
	return &ProfileLock{f: f, path: path}, nil
}

func readProfileLockRecord(f *os.File) string {
	if _, err := f.Seek(0, 0); err != nil {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(f, 512))
	if err != nil {
		return ""
	}
	record := strings.Join(strings.Fields(string(data)), " ")
	if len(record) > 200 {
		record = record[:200]
	}
	return record
}

// Release unlocks and closes the descriptor. It never removes the lock file: every process must lock the same inode.
func (l *ProfileLock) Release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		if l.f == nil {
			return
		}
		_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
		_ = l.f.Close()
	})
}

// BrowserPipe holds the pipe descriptors that carry CDP messages over a browser's inherited fds 3 (it reads) and
// 4 (it writes). There is no TCP debugging port another local user could reach.
type BrowserPipe struct {
	mu   sync.Mutex
	inR  *os.File
	inW  *os.File
	outR *os.File
	outW *os.File
}

// NewBrowserPipeCommand prepares a browser command whose CDP input/output use inherited fds 3 and 4. After a
// successful Start, call Started to close the child ends and obtain the parent reader/writer. On a failed start, call
// Close to release every end.
func NewBrowserPipeCommand(path string, args []string, stderr io.Writer) (*exec.Cmd, *BrowserPipe, error) {
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		_ = inR.Close()
		_ = inW.Close()
		return nil, nil, err
	}
	cmd := exec.Command(path, args...)
	cmd.Stdout = stderr
	cmd.Stderr = stderr
	cmd.ExtraFiles = []*os.File{inR, outW}
	cmd.SysProcAttr = osproc.GroupAttr()
	return cmd, &BrowserPipe{inR: inR, inW: inW, outR: outR, outW: outW}, nil
}

// Started closes the child's ends after cmd.Start succeeds and returns the parent's CDP reader and writer.
func (p *BrowserPipe) Started() (io.ReadCloser, io.WriteCloser) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inR != nil {
		_ = p.inR.Close()
		p.inR = nil
	}
	if p.outW != nil {
		_ = p.outW.Close()
		p.outW = nil
	}
	r, w := p.outR, p.inW
	p.outR, p.inW = nil, nil
	return r, w
}

// Close releases every still-open end of the pipe.
func (p *BrowserPipe) Close() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	files := []*os.File{p.inR, p.inW, p.outR, p.outW}
	p.inR, p.inW, p.outR, p.outW = nil, nil, nil, nil
	p.mu.Unlock()
	var errs []error
	for _, f := range files {
		if f != nil {
			if err := f.Close(); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}
