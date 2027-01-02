// Loaded into the recording extension by the opt-in Go test overlay only.
package capturelive

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/echo"
)

func TestNativeMeetingReference(t *testing.T) {
	dir := os.Getenv("PERSONA_REPLAY_DIR")
	data, err := os.ReadFile(filepath.Join(dir, "meeting.json"))
	if err != nil {
		t.Fatal(err)
	}
	var requests struct {
		Echo []struct {
			Line  echo.Span
			Spans []echo.Span
		}
		Codes []string
	}
	if err := json.Unmarshal(data, &requests); err != nil {
		t.Fatal(err)
	}
	var results struct {
		Echo     []bool
		Problems []string
	}
	for _, r := range requests.Echo {
		results.Echo = append(results.Echo, echo.IsEcho(r.Line.Start, r.Line.End, r.Line.Text, r.Spans))
	}
	for _, code := range requests.Codes {
		results.Problems = append(results.Problems, problemOf(code))
	}
	raw, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meeting.out"), raw, 0600); err != nil {
		t.Fatal(err)
	}
}
