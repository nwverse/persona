package sessionlist

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
)

// OSCRestingDialogEvery catches terminal-only dialogs and rewinds that Claude has no OSC 7501 report for.
const OSCRestingDialogEvery = 30 * time.Second

type Dialog struct {
	owner   *paneDialogs
	at      time.Time // when the last read was started
	head    string    // the dialog's first line on the last read, "" when none
	reading bool
	session string // the session in the pane, for terminalrewind.go
	report  dialogwire.OSC7501Status
	pid     int
	// rewindLooked: what the last look for a rewind in the terminal was made on (terminalrewind.go): the same is not
	// looked at again.
	rewindLooked string
}

// paneDialogs remembers, per pane, the dialog its last screen read showed.
type paneDialogs struct {
	mu sync.Mutex
	m  map[string]*Dialog
}

func (b *Book) PollDialog(id, pane string, pid int, report dialogwire.OSC7501Status, resting bool, every time.Duration, now time.Time, read func(*Dialog)) string {
	d := &b.dialogs
	d.mu.Lock()
	defer d.mu.Unlock()
	blocked := report.State == dialogwire.OSC7501Blocked
	if report.State == dialogwire.OSC7501Working || !resting && !blocked {
		delete(d.m, pane)
		return ""
	}
	if d.m == nil {
		d.m = map[string]*Dialog{}
	}
	p := d.m[pane]
	if p == nil || p.session != "" && p.session != id || p.pid != pid ||
		p.report.State != report.State || p.report.Kind != report.Kind {
		p = &Dialog{owner: d, at: now, session: id, report: report, pid: pid}
		if blocked {
			p.at = time.Time{} // the report can arrive before the choices are drawn, so retry on the regular cadence
		}
		d.m[pane] = p
	}
	if p.session == "" {
		p.session = id
	}
	if report.Authoritative && !blocked && p.head == "" {
		every = OSCRestingDialogEvery
	}
	if !p.reading && now.Sub(p.at) >= every {
		p.reading, p.at = true, now
		go read(p)
	}
	return p.head
}

func (b *Book) Dialog(pane string) *Dialog {
	b.dialogs.mu.Lock()
	defer b.dialogs.mu.Unlock()
	return b.dialogs.m[pane]
}

func (b *Book) Reading(p *Dialog) bool {
	b.dialogs.mu.Lock()
	defer b.dialogs.mu.Unlock()
	return p.reading
}

// FinishDialog discards a stale read when the report or the occupant changed.
func (b *Book) FinishDialog(pane string, p *Dialog, head string, err error) bool {
	b.dialogs.mu.Lock()
	defer b.dialogs.mu.Unlock()
	p.reading = false
	if b.dialogs.m[pane] != p {
		return false // the report or occupant changed while the read was in flight
	}
	changed := err == nil && head != p.head
	if err == nil {
		p.head = head
	}
	return changed
}

// MarkLooked records a terminal rewind observation under the original pane lock.
func (p *Dialog) MarkLooked(key string) bool {
	p.owner.mu.Lock()
	defer p.owner.mu.Unlock()
	seen := p.rewindLooked == key
	p.rewindLooked = key
	return seen
}
func (p *Dialog) Session() string                  { return p.session }
func (p *Dialog) Report() dialogwire.OSC7501Status { return p.report }

// ForgetDialog drops what a pane's last read showed: keys went into it (the dialog may be gone).
func (b *Book) ForgetDialog(pane string) {
	b.dialogs.mu.Lock()
	delete(b.dialogs.m, pane)
	b.dialogs.mu.Unlock()
}

// ForgetDialogs drops the panes no longer live.
func (b *Book) ForgetDialogs(live map[string]bool) {
	b.dialogs.mu.Lock()
	for pane, p := range b.dialogs.m {
		if !live[pane] && (!p.reading || p.report.Authoritative) {
			delete(b.dialogs.m, pane)
		}
	}
	b.dialogs.mu.Unlock()
}

// Reschedule sets the starting point of the next read interval.
func (b *Book) Reschedule(p *Dialog, at time.Time) {
	b.dialogs.mu.Lock()
	defer b.dialogs.mu.Unlock()
	p.at = at
}
