//go:build unix

package hubedge

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type acceptNotifyListener struct {
	net.Listener
	notify chan struct{}
}

func (l *acceptNotifyListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		select {
		case l.notify <- struct{}{}:
		default:
		}
	}
	return c, err
}

func TestRunFatalExitCancelsInternalContextAndUnblocksWaiters(t *testing.T) {
	dir, err := os.MkdirTemp("", "edge")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	linkBin := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.Symlink(self, p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	v1Bin := linkBin("v1")
	badActBin := linkBin("bad-activate")

	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	accepted := make(chan struct{}, 8)
	ln := &acceptNotifyListener{Listener: rawLn, notify: accepted}
	_, port, _ := net.SplitHostPort(rawLn.Addr().String())
	t.Setenv(envTestPort, port)

	inRestore := make(chan struct{})
	releaseRestore := make(chan struct{})
	restoreErr := errors.New("fatal restoration error")

	control := filepath.Join(dir, "control.sock")
	o := Options{
		Listeners:    []net.Listener{ln},
		Binary:       v1Bin,
		RunDir:       filepath.Join(dir, "run"),
		Control:      control,
		Version:      "edge-test",
		Logf:         func(string, ...any) {},
		HoldMax:      30 * time.Second,
		StandbyWait:  10 * time.Second,
		ReleaseWait:  5 * time.Second,
		ActivateWait: 10 * time.Second,
		RestoreUpdate: func(int64, error) (string, bool, error) {
			close(inRestore)
			<-releaseRestore
			return "", true, restoreErr
		},
	}

	// Keep the caller's context live after Run returns a fatal error.
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	runDone := make(chan error, 1)
	go func() { runDone <- Run(ctx, o) }()

	// Wait for the control socket to confirm v1 is serving.
	readyDeadline := time.NewTimer(15 * time.Second)
	defer readyDeadline.Stop()
	readyTick := time.NewTicker(25 * time.Millisecond)
	defer readyTick.Stop()
	for {
		if st, err := Status(control); err == nil && st.Build == 1 {
			break
		}
		select {
		case err := <-runDone:
			t.Fatalf("Run exited before v1 became ready: %v", err)
		case <-readyDeadline.C:
			t.Fatal("timed out waiting for v1 on control socket")
		case <-readyTick.C:
		}
	}

	// Trigger a KindUpdate switch to bad-activate that enters RestoreUpdate (with gate held and active nil).
	firstSwitchDone := make(chan struct{})
	go func() {
		defer close(firstSwitchDone)
		_, _ = call(control, Msg{T: MsgSwitch, Binary: badActBin, Kind: KindUpdate}, 15*time.Second, nil)
	}()

	select {
	case <-inRestore:
	case err := <-runDone:
		t.Fatalf("Run exited before RestoreUpdate: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for RestoreUpdate to be invoked")
	}

	// Drain any earlier accept notifications before dialing the held client connection.
	for {
		select {
		case <-accepted:
		default:
			goto dialHeld
		}
	}
dialHeld:
	// 1) Open a TCP client connection that parks inside dialActive waiting on <-gate / <-e.ctx.Done().
	clientConn, err := net.Dial("tcp", rawLn.Addr().String())
	if err != nil {
		t.Fatalf("dial held client: %v", err)
	}
	t.Cleanup(func() { _ = clientConn.Close() })
	select {
	case <-accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("listener did not accept held client connection")
	}
	clientClosed := make(chan error, 1)
	go func() {
		var buf [1]byte
		_, rerr := clientConn.Read(buf[:])
		clientClosed <- rerr
	}()

	// 2) Open a second control connection sending MsgSwitch so serveControl parks on e.reqs <- r.
	ctlConn, err := net.DialTimeout("unix", control, 2*time.Second)
	if err != nil {
		t.Fatalf("dial control for blocked switch: %v", err)
	}
	t.Cleanup(func() { _ = ctlConn.Close() })
	reqLine, _ := json.Marshal(Msg{T: MsgSwitch, Binary: v1Bin, Kind: KindDeploy})
	if _, err := ctlConn.Write(append(reqLine, '\n')); err != nil {
		t.Fatalf("write control switch: %v", err)
	}
	ctlReply := make(chan Msg, 1)
	ctlErr := make(chan error, 1)
	go func() {
		var reply Msg
		if err := json.NewDecoder(ctlConn).Decode(&reply); err != nil {
			ctlErr <- err
			return
		}
		ctlReply <- reply
	}()

	// Allow both goroutines to enter their blocking selects (dialActive and serveControl).
	park := time.NewTimer(150 * time.Millisecond)
	<-park.C

	// Unblock RestoreUpdate so supervise() and Run() exit with restoreErr while ctx remains live.
	close(releaseRestore)

	select {
	case err := <-runDone:
		if !errors.Is(err, restoreErr) {
			t.Fatalf("Run() error = %v, want %v", err, restoreErr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not exit after fatal restoration failure")
	}

	// Both the blocked serveControl goroutine and the held dialActive connection must unblock immediately
	// without waiting for caller ctx cancellation or HoldMax (30s).
	select {
	case reply := <-ctlReply:
		if reply.T != MsgDone || reply.OK || !strings.Contains(reply.Reason, "stopping") {
			t.Fatalf("blocked control switch reply = %+v, want MsgDone with stopping reason", reply)
		}
	case err := <-ctlErr:
		t.Fatalf("blocked control switch closed with decode error %v instead of stopping reply", err)
	case <-time.After(2 * time.Second):
		t.Fatal("serveControl deadlocked after Run exited with fatal error while caller ctx remained live")
	}

	select {
	case <-clientClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("held client connection remained blocked in dialActive after Run exited with fatal error")
	}

	select {
	case <-firstSwitchDone:
	case <-time.After(2 * time.Second):
		t.Fatal("first switch caller did not finish")
	}
}
