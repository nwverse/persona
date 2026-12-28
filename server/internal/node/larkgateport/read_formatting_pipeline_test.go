package larkgateport

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func testReadPipelineGates() []proto.CommandGate {
	return []proto.CommandGate{{
		Command: "example-api",
		Script:  "example/scripts/api.sh",
		Title:   "Example",
		Rules: []proto.LarkRule{
			{Method: "GET", Path: "**", Action: "allow"},
			{Method: "HEAD", Path: "**", Action: "allow"},
		},
	}}
}

func validTestTimeout(s string) bool {
	return s == "30" || s == "10s"
}

func TestReadFormattingPipelineFilterArgumentBoundaries(t *testing.T) {
	gates := testReadPipelineGates()

	unsafe := []struct {
		name string
		cmd  string
	}{
		{"jq env leak", `example-api GET /accounts | jq -n env`},
		{"jq $ENV leak", `example-api GET /accounts | jq -n '$ENV'`},
		{"jq rawfile read", `example-api GET /accounts | jq --rawfile s /etc/passwd -n '$s'`},
		{"jq slurpfile read", `example-api GET /accounts | jq --slurpfile s /etc/passwd -n '$s'`},
		{"jq from-file", `example-api GET /accounts | jq -f /tmp/filter.jq`},
		{"jq file operand", `example-api GET /accounts | jq . /etc/passwd`},
		{"head file operand", `example-api GET /accounts | head -n 100 /etc/passwd`},
		{"head bare file", `example-api GET /accounts | head /etc/passwd`},
		{"tail file operand", `example-api GET /accounts | tail -n +1 /etc/passwd`},
		{"tail follow", `example-api GET /accounts | tail -f`},
		{"tail follow long", `example-api GET /accounts | tail --follow`},
		{"grep file operand", `example-api GET /accounts | grep root /etc/passwd`},
		{"grep recursive", `example-api GET /accounts | grep -r secret`},
		{"grep pattern file", `example-api GET /accounts | grep -f /etc/passwd`},
		{"grep long pattern file", `example-api GET /accounts | grep --file=/etc/passwd`},
		{"cut file operand", `example-api GET /accounts | cut -d: -f1 /etc/passwd`},
		{"cut end-of-options file", `example-api GET /accounts | cut -f 1 -- /etc/passwd`},
		{"cut unknown flag", `example-api GET /accounts | cut --unknown -f1`},
		{"wc file operand", `example-api GET /accounts | wc -c /etc/passwd`},
		{"wc files0-from", `example-api GET /accounts | wc --files0-from=/etc/passwd`},
		{"wc files0-from abbrev", `example-api GET /accounts | wc --fi=/etc/passwd`},
		{"column file operand", `example-api GET /accounts | column -t /etc/passwd`},
		{"column bare file", `example-api GET /accounts | column /etc/passwd`},
		{"tr unknown flag", `example-api GET /accounts | tr --unknown a b`},
		{"tr too many operands", `example-api GET /accounts | tr a b c`},
		{"tr missing set1", `example-api GET /accounts | tr`},
		{"tr delete with two sets", `example-api GET /accounts | tr -d a b`},
	}

	for _, tc := range unsafe {
		t.Run("unsafe/"+tc.name, func(t *testing.T) {
			if ReadFormattingPipeline(tc.cmd, gates, validTestTimeout) {
				t.Errorf("ReadFormattingPipeline(%q) = true, want false", tc.cmd)
			}
		})
	}

	benign := []struct {
		name string
		cmd  string
	}{
		{"jq field", `example-api GET /accounts | jq -r '.accounts[] | .status'`},
		{"head count", `example-api GET /accounts | head -5`},
		{"head plus count", `example-api GET /accounts | head -n +2`},
		{"tail count", `example-api GET /accounts | tail -30`},
		{"tail reverse", `example-api GET /accounts | tail -r`},
		{"grep pattern", `example-api GET /accounts | grep -i active`},
		{"cut fields", `example-api GET /accounts | cut -d: -f 1,2`},
		{"tr translate", `example-api GET /accounts | tr a b`},
		{"tr delete", `example-api GET /accounts | tr -d '\r'`},
		{"tr squeeze delete", `example-api GET /accounts | tr -ds a b`},
		{"wc lines", `example-api GET /accounts | wc -l`},
		{"column table", `example-api GET /accounts | column -t -s ,`},
		{"chained pipeline", `timeout 30 example-api GET /accounts 2>&1 | jq . 2>&1 | tail -30`},
	}

	for _, tc := range benign {
		t.Run("benign/"+tc.name, func(t *testing.T) {
			if !ReadFormattingPipeline(tc.cmd, gates, validTestTimeout) {
				t.Errorf("ReadFormattingPipeline(%q) = false, want true", tc.cmd)
			}
		})
	}
}

func TestReadFormattingPipelineRejectsSampledFileOperands(t *testing.T) {
	gates := testReadPipelineGates()
	rapid.Check(t, func(t *rapid.T) {
		path := rapid.SampledFrom([]string{
			"/etc/passwd",
			"/tmp/out.txt",
			"~/.ssh/id_rsa",
			".env",
			"notes.txt",
		}).Draw(t, "path")
		filter := rapid.SampledFrom([]string{"jq", "head", "tail", "grep", "cut", "wc", "column"}).Draw(t, "filter")
		var stage string
		switch filter {
		case "jq":
			mode := rapid.IntRange(0, 2).Draw(t, "jq_mode")
			switch mode {
			case 0:
				stage = fmt.Sprintf("jq . %s", path)
			case 1:
				stage = fmt.Sprintf("jq --rawfile s %s -n '$s'", path)
			default:
				stage = fmt.Sprintf("jq -f %s", path)
			}
		case "head":
			n := rapid.IntRange(1, 100).Draw(t, "n")
			stage = fmt.Sprintf("head -n %d %s", n, path)
		case "tail":
			n := rapid.IntRange(1, 100).Draw(t, "n")
			stage = fmt.Sprintf("tail -n +%d %s", n, path)
		case "grep":
			if rapid.Bool().Draw(t, "from_file") {
				stage = fmt.Sprintf("grep -f %s", path)
			} else {
				stage = fmt.Sprintf("grep root %s", path)
			}
		case "cut":
			f := rapid.IntRange(1, 5).Draw(t, "field")
			stage = fmt.Sprintf("cut -f %d %s", f, path)
		case "wc":
			if rapid.Bool().Draw(t, "files0") {
				stage = fmt.Sprintf("wc --files0-from=%s", path)
			} else {
				stage = fmt.Sprintf("wc -c %s", path)
			}
		case "column":
			stage = fmt.Sprintf("column -t %s", path)
		}
		cmd := "example-api GET /accounts | " + stage
		if ReadFormattingPipeline(cmd, gates, validTestTimeout) {
			t.Fatalf("ReadFormattingPipeline(%q) = true, want false", cmd)
		}
	})
}
