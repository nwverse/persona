package codexterminal

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
)

func TestWaitScanSingleOwnerAndRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scan := new(Watch)
		driver := WaitDriver{Scan: scan, Panes: new(panes.PaneBook)}
		if !driver.Start() {
			t.Fatal("first scan was not scheduled")
		}
		if driver.Start() {
			t.Fatal("second start scheduled a concurrent scan")
		}
		synctest.Wait()
		if !scan.Active() {
			t.Fatal("scan ended before its first tick")
		}
		time.Sleep(WaitTick) // sleep-ok: advance the synctest clock to the next scan
		synctest.Wait()
		if scan.Active() || !driver.Start() {
			t.Fatal("an empty scan did not release ownership")
		}
		time.Sleep(WaitTick) // sleep-ok: advance the synctest clock to the next scan
		synctest.Wait()
	})
}
