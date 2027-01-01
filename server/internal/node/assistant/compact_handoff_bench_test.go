package assistant

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/transcript"
)

type handoffBenchSource struct {
	file                   *transcript.File
	transcripts, refreshes int
}

func (source *handoffBenchSource) Transcript(string) (*transcript.File, error) {
	source.transcripts++
	return source.file, nil
}

func (source *handoffBenchSource) Refresh(_ string, file *transcript.File) error {
	source.refreshes++
	_, err := file.Refresh()
	return err
}

func (*handoffBenchSource) CompactInstructions(string) string { return "" }

func BenchmarkFileHandoff(bench *testing.B) {
	var log bytes.Buffer
	fmt.Fprintln(&log, `{"type":"user","isCompactSummary":true,"message":{"content":"Checkpoint"}}`)
	for index := range HandoffPageLimit {
		fmt.Fprintf(&log, `{"type":"user","message":{"role":"user","content":"Question %d"}}`+"\n", index)
	}
	path := filepath.Join(bench.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, log.Bytes(), 0o600); err != nil {
		bench.Fatal(err)
	}
	file := transcript.NewFile(path)
	if _, err := file.Refresh(); err != nil {
		bench.Fatal(err)
	}
	if page, _, _ := file.Page(0, HandoffPageLimit); len(page) != HandoffPageLimit {
		bench.Fatalf("expected a full page, got %d items", len(page))
	}
	for _, mode := range []struct {
		name        string
		summaryOnly bool
	}{{"full", false}, {"summary_only", true}} {
		bench.Run(mode.name, func(bench *testing.B) {
			source := &handoffBenchSource{file: file}
			bench.ReportAllocs()
			for bench.Loop() {
				got, err := FileHandoff(source, "session", path, false, mode.summaryOnly)
				if err != nil || got.Summary != "Checkpoint" || (len(got.Recent) == 0) != mode.summaryOnly {
					bench.Fatalf("handoff = %+v, err = %v", got, err)
				}
			}
			bench.ReportMetric(float64(source.transcripts)/float64(bench.N), "transcripts/op")
			bench.ReportMetric(float64(source.refreshes)/float64(bench.N), "refreshes/op")
		})
	}
}
