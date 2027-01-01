package hooks

import (
	"bytes"
	"log"
	"strings"
	"testing"
	"time"
)

func TestListingDropWindow(t *testing.T) {
	var d ListingDrops
	var buf bytes.Buffer
	logger := log.New(&buf, "", 0)
	at := time.Unix(10, 0)
	d.Begin(at)
	d.Drop(at, "publish", "pending", logger)
	d.Drop(at.Add(29*time.Second), "publish", "pending", logger)
	if strings.Count(buf.String(), "deferred") != 1 || strings.Contains(buf.String(), "WARNING") {
		t.Fatalf("early log %q", buf.String())
	}
	d.Drop(at.Add(30*time.Second), "publish", "pending", logger)
	d.Drop(at.Add(31*time.Second), "publish", "pending", logger)
	d.Open(at.Add(32*time.Second), logger)
	d.Open(at.Add(33*time.Second), logger)
	if got := buf.String(); strings.Count(got, "WARNING") != 1 || !strings.Contains(got, "dropped=2") || strings.Count(got, "gate opened") != 1 || !strings.Contains(got, "suppressed=1") {
		t.Fatalf("log %q", got)
	}
}
