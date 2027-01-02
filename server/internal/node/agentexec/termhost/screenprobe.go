package termhost

import (
	"context"
	"io"
	"net"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/localport"
)

// ScreenSharingPort is where macOS's Screen Sharing (VNC) listens; the live screen reaches it through the hub's
// port relay and desktop.status starts its default VNC scan there.
const ScreenSharingPort = 5900

// ScreenSharing reports whether macOS's Screen Sharing answers on ScreenSharingPort at the loopback address the
// port relay would reach (localport.Dial): availability and the relayed session must pick the same listener.
func ScreenSharing(ctx context.Context) bool {
	return screenSharingAt(ctx, screenSharingTargets(runtime.GOOS))
}

// screenSharingTargets are the relay's candidates for the Screen Sharing listener, which binds every address.
func screenSharingTargets(goos string) []string {
	return localport.DialTargetsFor(goos, ScreenSharingPort, "")
}

// screenSharingAt probes targets in order as localport.Dial does: the first that accepts a connection is the one
// the relay uses, so its greeting decides, and a later candidate is not consulted. It is a pure local TCP probe with
// a bounded dial/read deadline.
func screenSharingAt(ctx context.Context, targets []string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var d net.Dialer
	for _, a := range targets {
		if c, err := d.DialContext(ctx, "tcp", a); err == nil {
			ok := greetsRFB(c)
			_ = c.Close()
			return ok
		}
	}
	return false
}

// greetsRFB reports whether c greets with RFB's version ("RFB 003.889" from macOS Screen Sharing), within a
// bounded read deadline.
func greetsRFB(c net.Conn) bool {
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	greeting := make([]byte, 4)
	_, err := io.ReadFull(c, greeting)
	return err == nil && string(greeting) == "RFB "
}
