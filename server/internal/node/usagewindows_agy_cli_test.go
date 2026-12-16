package node

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agyusagedir"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// agyUsageCLISample is what agy 1.5.24 printed for `agy usage --json` on 2026-12-04.
const agyUsageCLISample = `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[` +
	`{"name":"Gemini Models","buckets":[` +
	`{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.19386,"reset_time":"2026-12-08T06:04:48Z"},` +
	`{"id":"gemini-5h","window":"5h","remaining_fraction":0.77356,"reset_time":"2026-12-04T09:04:48Z"}]},` +
	`{"name":"Claude and GPT models","buckets":[` +
	`{"id":"3p-weekly","window":"weekly","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"},` +
	`{"id":"3p-5h","window":"5h","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"}]}]}}}`

func agyWindowSummary(windows []proto.UsageWindow) []string {
	var out []string
	for _, w := range windows {
		reset := "open"
		if w.ResetsAt != nil {
			reset = w.ResetsAt.Format(time.RFC3339)
		}
		out = append(out, w.Label+"|"+w.Model+"|"+strconv.FormatFloat(w.UsedPercent, 'f', 3, 64)+"|"+reset)
	}
	return out
}

func TestParseAgyUsageCLI(t *testing.T) {
	now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	windows, result := parseAgyUsageCLI([]byte(agyUsageCLISample), nil, true, now)
	if result != agyUsageCLIRead {
		t.Fatalf("result = %v", result)
	}
	got := strings.Join(agyWindowSummary(windows), "\n")
	for _, want := range []string{
		"5h|Gemini Models|22.644|2026-12-04T09:04:48Z",
		"7d|Gemini Models|80.614|2026-12-08T06:04:48Z",
		// An epoch-zero reset_time is an open window, not an elapsed one.
		"5h|Claude and GPT models|0.000|open",
		"7d|Claude and GPT models|0.000|open",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if len(windows) != 4 {
		t.Errorf("got %d windows:\n%s", len(windows), got)
	}

	cases := []struct {
		name   string
		stdout string
		stderr string
		exited bool
		want   agyUsageCLIResult
		lines  []string
	}{
		{name: "shell startup output before the JSON line", stdout: "welcome to zsh\n" + agyUsageCLISample + "\n", exited: true,
			want: agyUsageCLIRead, lines: []string{"5h|Gemini Models|22.644|2026-12-04T09:04:48Z", "5h|Claude and GPT models|0.000|open",
				"7d|Gemini Models|80.614|2026-12-08T06:04:48Z", "7d|Claude and GPT models|0.000|open"}},
		{name: "top-level buckets, camelCase spellings, skipped buckets", exited: true, want: agyUsageCLIRead,
			stdout: `{"status":"SUCCESS","command":{"name":"usage","data":{"buckets":[` +
				`{"id":"a-5h","remaining_fraction":0.5},` +
				`{"bucketId":"b","window":"weekly","remainingFraction":0.25,"resetTime":"2026-12-09T00:00:00Z","modelId":"m"},` +
				`{"id":"c-5h","window":"5h","remaining_fraction":0.5,"disabled":true},` +
				`{"id":"d-5h","window":"5h"},` +
				`{"id":"e-5h","window":"5h","remaining_fraction":0.5,"reset_time":"2026-12-04T07:00:00Z"},` +
				`{"id":"credits","remaining_fraction":0.5}]}}}`,
			lines: []string{"5h||50.000|open", "7d|m|75.000|2026-12-09T00:00:00Z"}},
		{name: "empty groups read as no windows", stdout: `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[]}}}`,
			exited: true, want: agyUsageCLIRead},
		{name: "empty bucket list", stdout: `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"G","buckets":[]}]}}}`,
			exited: true, want: agyUsageCLIRead},
		{name: "non-array buckets", stdout: `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"G","buckets":null}]}}}`,
			exited: true, want: agyUsageCLIFailed},
		{name: "invalid JSON from a successful exit", stdout: `{"status":"SUCCESS","command":`, exited: true, want: agyUsageCLIFailed},
		{name: "another command's answer", stdout: `{"status":"SUCCESS","command":{"name":"version","data":{}}}`, exited: true,
			want: agyUsageCLIFailed},
		{name: "an error status", stdout: `{"status":"ERROR","command":{"name":"usage","data":{"groups":[]}}}`, exited: true,
			want: agyUsageCLIFailed},
		{name: "a usage answer with a failed exit", stdout: `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[]}}}`,
			exited: false, want: agyUsageCLIFailed},
		{name: "agy 1.5.20", stderr: `error: unexpected argument "usage" found` + "\n", exited: false, want: agyUsageCLIUnsupported},
		{name: "unknown command printed with a zero exit", stdout: "Error: unknown command \"usage\" for \"agy\"\n", exited: true,
			want: agyUsageCLIUnsupported},
		{name: "failed exit without a usage answer", stdout: "not json", exited: false, want: agyUsageCLIUnsupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			windows, result := parseAgyUsageCLI([]byte(tc.stdout), []byte(tc.stderr), tc.exited, now)
			if result != tc.want {
				t.Fatalf("result = %v, want %v", result, tc.want)
			}
			if got := agyWindowSummary(windows); strings.Join(got, ",") != strings.Join(tc.lines, ",") {
				t.Errorf("windows = %q, want %q", got, tc.lines)
			}
		})
	}
}

func TestProbeAgyWrapperUsageCLIProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	oldNow := agyUsageNow
	t.Cleanup(func() { agyUsageNow = oldNow })
	agyUsageNow = func() time.Time { return time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC) }
	dir := t.TempDir()
	sample := filepath.Join(dir, "sample.json")
	writeFile(t, sample, agyUsageCLISample+"\n")
	t.Setenv("PERSONA_TEST_AGY_SAMPLE", sample)

	t.Run("agy 1.5.22 and later", func(t *testing.T) {
		launcher := writeExecutable(t, filepath.Join(dir, "agy-new"), `#!/bin/sh
[ "$#" -eq 2 ] && [ "$1" = usage ] && [ "$2" = --json ] || exit 9
case "$(pwd)" in */persona-usage-agy-*) ;; *) exit 8 ;; esac
cat "$PERSONA_TEST_AGY_SAMPLE"
`)
		account, result := probeAgyWrapperUsageCLI(t.Context(), agyUsageLauncher{name: "agy-new", path: launcher})
		if result != agyUsageCLIRead || account.Provider != agyAgent || account.Name != "Antigravity" ||
			account.AccountKey != "" || len(account.Windows) != 4 || !account.SampledAt.Equal(agyUsageNow()) {
			t.Fatalf("result %v, account %+v", result, account)
		}
	})

	t.Run("agy 1.5.20", func(t *testing.T) {
		launcher := writeExecutable(t, filepath.Join(dir, "agy-old"), `#!/bin/sh
echo 'error: unexpected argument "usage" found' >&2
exit 2
`)
		if _, result := probeAgyWrapperUsageCLI(t.Context(), agyUsageLauncher{name: "agy-old", path: launcher}); result != agyUsageCLIUnsupported {
			t.Fatalf("result = %v", result)
		}
	})

	t.Run("a hung read is killed with its whole process group", func(t *testing.T) {
		pids := filepath.Join(dir, "pids")
		t.Setenv("PERSONA_TEST_AGY_PIDS", pids)
		launcher := writeExecutable(t, filepath.Join(dir, "agy-hung"), `#!/bin/sh
sleep 60 &
echo "$$ $!" > "$PERSONA_TEST_AGY_PIDS"
wait
`)
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		started := time.Now()
		_, result := probeAgyWrapperUsageCLI(ctx, agyUsageLauncher{name: "agy-hung", path: launcher})
		if result != agyUsageCLIFailed {
			t.Fatalf("result = %v", result)
		}
		if elapsed := time.Since(started); elapsed > 5*time.Second {
			t.Errorf("probe took %v", elapsed)
		}
		data, err := os.ReadFile(pids)
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range strings.Fields(string(data)) {
			pid, err := strconv.Atoi(field)
			if err != nil {
				t.Fatal(err)
			}
			waitFor(t, "process "+field+" to exit", func() bool { return !osproc.Alive(pid) })
		}
	})
}

func TestProbeAgyWrapperUsagePrefersCLIWithCachedIdentity(t *testing.T) {
	oldCLI, oldACP, oldNow := agyUsageCLIProbe, agyUsageACPProbe, agyUsageNow
	t.Cleanup(func() {
		agyUsageCLIProbe, agyUsageACPProbe, agyUsageNow = oldCLI, oldACP, oldNow
		agyWrapperState.reset()
	})
	agyWrapperState.reset()
	now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	agyUsageNow = func() time.Time { return now }
	window := []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 25}}
	identity := agyUserIdentity{name: "a@example.com", plan: "Google AI Ultra", accountKey: agyAccountKey("a@example.com")}

	var calls []string
	cliResult, acpWorks, statusWorks := agyUsageCLIRead, true, true
	agyUsageCLIProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, agyUsageCLIResult) {
		calls = append(calls, "cli")
		if cliResult != agyUsageCLIRead {
			return proto.UsageNodeAccount{}, cliResult
		}
		return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{Provider: agyAgent, Name: "Antigravity", SampledAt: now, Windows: window}}, cliResult
	}
	agyUsageACPProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, agyUserIdentity, bool) {
		calls = append(calls, "acp")
		if !acpWorks {
			return proto.UsageNodeAccount{}, agyUserIdentity{}, false
		}
		account := proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{Provider: agyAgent, Name: "Antigravity", SampledAt: now, Windows: window}}
		if !statusWorks {
			return account, agyUserIdentity{}, false
		}
		account.Name, account.Plan, account.AccountKey = identity.plan, identity.plan, identity.accountKey
		account.AccountLabel = identity.name
		return account, identity, true
	}
	round := func(name string, wantCalls string, wantName string) {
		t.Helper()
		calls = nil
		account := probeAgyWrapperUsage(t.Context(), agyUsageLauncher{name: "agy-a", path: "/bin/agy-a"})
		if got := strings.Join(calls, ","); got != wantCalls {
			t.Errorf("%s: calls %q, want %q", name, got, wantCalls)
		}
		if wantName == "" {
			if len(account.Windows) != 0 {
				t.Errorf("%s: got windows %+v", name, account)
			}
			return
		}
		wantLabel, wantTitle := wantName, account.Plan
		if wantName == "Antigravity" {
			wantLabel, wantTitle = "", "Antigravity"
		}
		if len(account.Windows) != 1 || account.AccountLabel != wantLabel || account.Name != wantTitle {
			t.Errorf("%s: account %+v, want name %q", name, account, wantName)
		}
		if wantName == identity.name && (account.AccountKey != identity.accountKey || account.Plan != identity.plan) {
			t.Errorf("%s: identity not kept: %+v", name, account)
		}
		if wantName == "Antigravity" && (account.AccountKey != "" || account.Plan != "") {
			t.Errorf("%s: anonymous reading carries an identity: %+v", name, account)
		}
	}

	round("first read learns the account through ACP", "acp", identity.name)
	round("next read uses the subcommand with the cached account", "cli", identity.name)
	now = now.Add(agyWrapperIdentityTTL - time.Minute)
	round("still fresh", "cli", identity.name)
	now = now.Add(2 * time.Minute)
	round("a due account is re-read through ACP", "acp", identity.name)

	cliResult = agyUsageCLIFailed
	round("a failed subcommand falls back to ACP the same round", "cli,acp", identity.name)
	round("a failed subcommand is not remembered as unsupported", "cli,acp", identity.name)

	cliResult = agyUsageCLIUnsupported
	round("an old agy falls back to ACP", "cli,acp", identity.name)
	round("an old agy is not asked again", "acp", identity.name)
	now = now.Add(agyUsageCLIRetry)
	cliResult = agyUsageCLIRead
	round("after a day the account is due first", "acp", identity.name)
	round("and the subcommand is tried again", "cli", identity.name)

	// ACP without an account: the identity is retried after agyWrapperIdentityRetry, the subcommand reads meanwhile.
	agyWrapperState.reset()
	statusWorks = false
	round("ACP quota without an account", "acp", "Antigravity")
	round("anonymous subcommand reads until the retry", "cli", "Antigravity")
	now = now.Add(agyWrapperIdentityRetry)
	statusWorks = true
	round("the account is read again", "acp", identity.name)

	// A broken ACP worker on a new agy: the subcommand still reports the quota, without an account.
	agyWrapperState.reset()
	acpWorks = false
	round("ACP failure falls back to the subcommand", "acp,cli", "Antigravity")
	round("subcommand only until the retry", "cli", "Antigravity")

	// Both broken on an old agy: one ACP start per round after the first.
	agyWrapperState.reset()
	cliResult = agyUsageCLIUnsupported
	round("old agy with a failing ACP", "acp,cli", "")
	now = now.Add(agyWrapperIdentityRetry)
	round("old agy is not asked for the subcommand again", "acp", "")
}

func TestProbeAgyWrapperUsageInvalidatesIdentityOnEmptyOrFailure(t *testing.T) {
	oldCLI, oldACP, oldNow := agyUsageCLIProbe, agyUsageACPProbe, agyUsageNow
	t.Cleanup(func() {
		agyUsageCLIProbe, agyUsageACPProbe, agyUsageNow = oldCLI, oldACP, oldNow
		agyWrapperState.reset()
	})

	launcher := agyUsageLauncher{name: "agy-a", path: "/bin/agy-a"}
	idA := agyUserIdentity{name: "a@example.com", plan: "Pro", accountKey: agyAccountKey("a@example.com")}
	idB := agyUserIdentity{name: "b@example.com", plan: "Ultra", accountKey: agyAccountKey("b@example.com")}
	window := []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 25}}

	t.Run("CLI empty windows invalidates cached identity for next recovery", func(t *testing.T) {
		agyWrapperState.reset()
		now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
		agyUsageNow = func() time.Time { return now }

		var calls []string
		cliWindows := window
		acpID := idA
		agyUsageCLIProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, agyUsageCLIResult) {
			calls = append(calls, "cli")
			return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{
				Provider: agyAgent, Name: "Antigravity", SampledAt: now, Windows: cliWindows,
			}}, agyUsageCLIRead
		}
		agyUsageACPProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, agyUserIdentity, bool) {
			calls = append(calls, "acp")
			return proto.UsageNodeAccount{
				UsageAccount: proto.UsageAccount{Provider: agyAgent, Name: acpID.name, Plan: acpID.plan, SampledAt: now, Windows: window},
				AccountKey:   acpID.accountKey,
			}, acpID, true
		}

		// Prime cached identity a@example.com via ACP.
		account := probeAgyWrapperUsage(t.Context(), launcher)
		if strings.Join(calls, ",") != "acp" || account.Name != idA.name {
			t.Fatalf("prime: calls=%v account=%+v", calls, account)
		}

		// CLI returns empty windows (e.g., signed out) -> must invalidate cached identity.
		calls = nil
		cliWindows = nil
		account = probeAgyWrapperUsage(t.Context(), launcher)
		if strings.Join(calls, ",") != "cli" || len(account.Windows) != 0 {
			t.Fatalf("empty CLI: calls=%v account=%+v", calls, account)
		}

		// User signs back in as b@example.com well within the 6h TTL -> must re-verify via ACP instead of stamping a@example.com.
		calls = nil
		now = now.Add(time.Minute)
		cliWindows = window
		acpID = idB
		account = probeAgyWrapperUsage(t.Context(), launcher)
		if strings.Join(calls, ",") != "acp" || account.Name != idB.name || account.AccountKey != idB.accountKey {
			t.Fatalf("recovery after empty CLI: calls=%v account=%+v", calls, account)
		}
	})

	t.Run("CLI failure followed by ACP failure invalidates cached identity", func(t *testing.T) {
		agyWrapperState.reset()
		now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
		agyUsageNow = func() time.Time { return now }

		var calls []string
		cliResult := agyUsageCLIRead
		acpWorks := true
		acpID := idA
		agyUsageCLIProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, agyUsageCLIResult) {
			calls = append(calls, "cli")
			if cliResult != agyUsageCLIRead {
				return proto.UsageNodeAccount{}, cliResult
			}
			return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{
				Provider: agyAgent, Name: "Antigravity", SampledAt: now, Windows: window,
			}}, cliResult
		}
		agyUsageACPProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, agyUserIdentity, bool) {
			calls = append(calls, "acp")
			if !acpWorks {
				return proto.UsageNodeAccount{}, agyUserIdentity{}, false
			}
			return proto.UsageNodeAccount{
				UsageAccount: proto.UsageAccount{Provider: agyAgent, Name: acpID.name, Plan: acpID.plan, SampledAt: now, Windows: window},
				AccountKey:   acpID.accountKey,
			}, acpID, true
		}

		_ = probeAgyWrapperUsage(t.Context(), launcher)
		calls = nil
		cliResult = agyUsageCLIFailed
		acpWorks = false
		account := probeAgyWrapperUsage(t.Context(), launcher)
		if strings.Join(calls, ",") != "cli,acp" || len(account.Windows) != 0 {
			t.Fatalf("failed probe: calls=%v account=%+v", calls, account)
		}

		// Recovery within agyWrapperIdentityRetry must go through ACP to confirm the new account.
		calls = nil
		now = now.Add(time.Minute)
		cliResult = agyUsageCLIRead
		acpWorks = true
		acpID = idB
		account = probeAgyWrapperUsage(t.Context(), launcher)
		if strings.Join(calls, ",") != "acp" || account.Name != idB.name || account.AccountKey != idB.accountKey {
			t.Fatalf("recovery after failure: calls=%v account=%+v", calls, account)
		}
	})

	t.Run("ACP failure followed by empty CLI invalidates identity rather than caching retry", func(t *testing.T) {
		agyWrapperState.reset()
		now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
		agyUsageNow = func() time.Time { return now }

		var calls []string
		acpWorks := false
		cliWindows := []proto.UsageWindow(nil)
		agyUsageCLIProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, agyUsageCLIResult) {
			calls = append(calls, "cli")
			return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{
				Provider: agyAgent, Name: "Antigravity", SampledAt: now, Windows: cliWindows,
			}}, agyUsageCLIRead
		}
		agyUsageACPProbe = func(context.Context, agyUsageLauncher) (proto.UsageNodeAccount, agyUserIdentity, bool) {
			calls = append(calls, "acp")
			if !acpWorks {
				return proto.UsageNodeAccount{}, agyUserIdentity{}, false
			}
			return proto.UsageNodeAccount{
				UsageAccount: proto.UsageAccount{Provider: agyAgent, Name: idB.name, Plan: idB.plan, SampledAt: now, Windows: window},
				AccountKey:   idB.accountKey,
			}, idB, true
		}

		account := probeAgyWrapperUsage(t.Context(), launcher)
		if strings.Join(calls, ",") != "acp,cli" || len(account.Windows) != 0 {
			t.Fatalf("empty fallback: calls=%v account=%+v", calls, account)
		}

		calls = nil
		now = now.Add(time.Minute)
		acpWorks = true
		cliWindows = window
		account = probeAgyWrapperUsage(t.Context(), launcher)
		if strings.Join(calls, ",") != "acp" || account.Name != idB.name || account.AccountKey != idB.accountKey {
			t.Fatalf("recovery: calls=%v account=%+v", calls, account)
		}
	})
}

func TestParseAgyUsageCLICandidateIsolationAndMultiline(t *testing.T) {
	now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)

	t.Run("trailing error-status JSON line does not leak into usage envelope", func(t *testing.T) {
		stdout := `{"command":{"name":"usage","data":{"buckets":[{"id":"a-5h","window":"5h","remaining_fraction":0.5}]}}}` + "\n" +
			`{"status":"ERROR","event":"telemetry"}` + "\n"
		windows, result := parseAgyUsageCLI([]byte(stdout), nil, true, now)
		if result != agyUsageCLIRead {
			t.Fatalf("result = %v, want %v", result, agyUsageCLIRead)
		}
		if got := agyWindowSummary(windows); len(got) != 1 || got[0] != "5h||50.000|open" {
			t.Fatalf("windows = %q, want [5h||50.000|open]", got)
		}
	})

	t.Run("shell banner before pretty-printed multiline JSON", func(t *testing.T) {
		stdout := "welcome to zsh\n{\n  \"status\": \"SUCCESS\",\n  \"command\": {\n    \"name\": \"usage\",\n    \"data\": {\n      \"buckets\": [\n        {\"id\": \"a-5h\", \"window\": \"5h\", \"remaining_fraction\": 0.25}\n      ]\n    }\n  }\n}\ngoodbye\n"
		windows, result := parseAgyUsageCLI([]byte(stdout), nil, true, now)
		if result != agyUsageCLIRead {
			t.Fatalf("result = %v, want %v", result, agyUsageCLIRead)
		}
		if got := agyWindowSummary(windows); len(got) != 1 || got[0] != "5h||75.000|open" {
			t.Fatalf("windows = %q, want [5h||75.000|open]", got)
		}
	})

	t.Run("multiline JSON with same-line trailing garbage stays rejected", func(t *testing.T) {
		stdout := "welcome to zsh\n{\n  \"status\": \"SUCCESS\",\n  \"command\": {\n    \"name\": \"usage\",\n    \"data\": {\"buckets\": []}\n  }\n}garbage\n"
		if _, result := parseAgyUsageCLI([]byte(stdout), nil, true, now); result != agyUsageCLIFailed {
			t.Fatalf("result = %v, want %v", result, agyUsageCLIFailed)
		}
	})
}

func TestProbeAgyWrapperUsageCLITruncatedOutputNotMarkedUnsupported(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	oldNow := agyUsageNow
	t.Cleanup(func() { agyUsageNow = oldNow })
	agyUsageNow = func() time.Time { return time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC) }

	dir := t.TempDir()
	// Emit slightly more than agyUsageCLIOutputLimit (1 MiB) and exit 0 so stdout.dropped > 0.
	launcher := writeExecutable(t, filepath.Join(dir, "agy-huge"), `#!/bin/sh
dd if=/dev/zero bs=1024 count=1050 2>/dev/null | tr '\0' 'x'
`)
	_, result := probeAgyWrapperUsageCLI(t.Context(), agyUsageLauncher{name: "agy-huge", path: launcher})
	if result != agyUsageCLIFailed {
		t.Fatalf("truncated exit-0 stdout returned %v, want %v (must not trigger 24h unsupported lockout)", result, agyUsageCLIFailed)
	}
}

func TestCachedAgyUserStatusRefreshesOnBackwardClockStep(t *testing.T) {
	oldProbe := agyLocalUserStatus
	t.Cleanup(func() {
		agyLocalUserStatus = oldProbe
		invalidateAgyIdentityCache()
	})
	invalidateAgyIdentityCache()

	calls := 0
	agyLocalUserStatus = func() (agyUserIdentity, bool) {
		calls++
		return agyUserIdentity{
			name:       "owner@example.com",
			plan:       "Pro",
			accountKey: agyAccountKey("owner@example.com"),
		}, true
	}

	t0 := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	if _, ok := cachedAgyUserStatus(t0); !ok || calls != 1 {
		t.Fatalf("initial probe: ok=%v calls=%d", ok, calls)
	}
	// Normal forward read within TTL hits cache.
	if _, ok := cachedAgyUserStatus(t0.Add(time.Minute)); !ok || calls != 1 {
		t.Fatalf("forward within TTL: ok=%v calls=%d, want cached (1 call)", ok, calls)
	}
	// Backward wall-clock jump must not serve a future-stamped entry indefinitely.
	if _, ok := cachedAgyUserStatus(t0.Add(-time.Minute)); !ok || calls != 2 {
		t.Fatalf("backward clock jump: ok=%v calls=%d, want re-probe (2 calls)", ok, calls)
	}
}

// agyUsageSourceFixture is a ~/.gemini as agy 1.5.31 leaves it, with a conversation a quota read must not see.
func agyUsageSourceFixture(t *testing.T, expiry time.Time) string {
	t.Helper()
	gemini := filepath.Join(t.TempDir(), ".gemini")
	data := filepath.Join(gemini, "antigravity-cli")
	writeAgyProfileFixture(t, filepath.Join(data, agyLegacyTokenFile),
		fmt.Sprintf(`{"token":{"refresh_token":"r","expiry":%q}}`, expiry.UTC().Format(time.RFC3339Nano)))
	writeAgyProfileFixture(t, filepath.Join(data, "conversations", "c.db"), "conversation")
	return gemini
}

func skipWithoutAgyLinks(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("file links need a privilege on Windows")
	}
}

func assertAgyUsageLink(t *testing.T, at, target string) {
	t.Helper()
	if got, err := os.Readlink(at); err != nil || got != target {
		t.Fatalf("%s links to %q (%v), want %q", at, got, err, target)
	}
}

func assertAgyUsageMissing(t *testing.T, at string) {
	t.Helper()
	if _, err := os.Lstat(at); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s should not exist: %v", at, err)
	}
}

// The wrapper fixture answers only on the usage-only directory, records each call, and with AGY_TEST_FAIL_ON_DIR set
// refuses --gemini_dir as an agy that doesn't take it would.
const agyUsageOnlyWrapper = `#!/bin/sh
echo "$*" >> "$AGY_TEST_CALLS"
if [ "$1" = --gemini_dir ]; then
  [ -n "$AGY_TEST_FAIL_ON_DIR" ] && { echo 'error: unknown flag --gemini_dir' >&2; exit 2; }
  [ -L "$2/antigravity-cli/antigravity-oauth-token" ] || exit 7
  [ -e "$2/antigravity-cli/conversations" ] && exit 6
  # agy renews by writing a new file over the link.
  rm "$2/antigravity-cli/antigravity-oauth-token"
  echo '{"token":{"access_token":"renewed"}}' > "$2/antigravity-cli/antigravity-oauth-token"
  shift 2
fi
[ "$1 $2" = "usage --json" ] || exit 9
cat "$PERSONA_TEST_AGY_SAMPLE"
`

func TestProbeAgyWrapperUsageCLIReadsOnTheUsageOnlyDirectory(t *testing.T) {
	skipWithoutAgyLinks(t)
	oldNow := agyUsageNow
	t.Cleanup(func() { agyUsageNow = oldNow; agyWrapperState.reset() })
	agyWrapperState.reset()
	now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC) // agyUsageCLISample's windows are open then
	agyUsageNow = func() time.Time { return now }
	dir := t.TempDir()
	sample := filepath.Join(dir, "sample.json")
	writeFile(t, sample, agyUsageCLISample+"\n")
	t.Setenv("PERSONA_TEST_AGY_SAMPLE", sample)
	calls := filepath.Join(dir, "calls")
	t.Setenv("AGY_TEST_CALLS", calls)
	launcherPath := writeExecutable(t, filepath.Join(dir, "agy-work"), agyUsageOnlyWrapper)
	root := filepath.Join(t.TempDir(), agyusagedir.Folder)
	readCalls := func() []string {
		t.Helper()
		raw, _ := os.ReadFile(calls)
		_ = os.Remove(calls)
		return strings.Fields(strings.ReplaceAll(strings.TrimSpace(string(raw)), "\n", " |"))
	}
	probe := func(l agyUsageLauncher) agyUsageCLIResult {
		t.Helper()
		account, result := probeAgyWrapperUsageCLI(t.Context(), l)
		if result == agyUsageCLIRead && len(account.Windows) == 0 {
			t.Fatalf("windows = %+v", account.Windows)
		}
		return result
	}

	source := agyUsageSourceFixture(t, now.Add(time.Hour))
	l := agyUsageLauncher{name: "agy-work", path: launcherPath, usageRoot: root, gemini: source}
	own := agyusagedir.Path(root, source)
	if probe(l) != agyUsageCLIRead {
		t.Fatal("the usage-only read failed")
	}
	if got := readCalls(); !slices.Equal(got, []string{"--gemini_dir", own, "usage", "--json"}) {
		t.Fatalf("calls = %q", got)
	}
	// The renewed token agy left in the link's place is gone right after the read.
	assertAgyUsageLink(t, filepath.Join(own, "antigravity-cli", agyLegacyTokenFile),
		filepath.Join(source, "antigravity-cli", agyLegacyTokenFile))

	// A token due for renewal is read on the source, where agy renews it.
	due := agyUsageSourceFixture(t, now.Add(5*time.Minute))
	if probe(agyUsageLauncher{name: "agy-due", path: launcherPath, usageRoot: root, gemini: due}) != agyUsageCLIRead {
		t.Fatal("the source read failed")
	}
	if got := readCalls(); !slices.Equal(got, []string{"usage", "--json"}) {
		t.Fatalf("due token calls = %q", got)
	}
	assertAgyUsageMissing(t, agyusagedir.Path(root, due))

	// No usage root or no known source: read as before.
	for _, l := range []agyUsageLauncher{{name: "agy-a", path: launcherPath, gemini: source}, {name: "agy-b", path: launcherPath, usageRoot: root}} {
		if probe(l) != agyUsageCLIRead {
			t.Fatalf("%s failed", l.name)
		}
		if got := readCalls(); !slices.Equal(got, []string{"usage", "--json"}) {
			t.Fatalf("%s calls = %q", l.name, got)
		}
	}

	// An agy that refuses the flag is read on its source in the same round, and on the source alone afterwards.
	t.Setenv("AGY_TEST_FAIL_ON_DIR", "1")
	if probe(l) != agyUsageCLIRead {
		t.Fatal("no fallback read")
	}
	if got := readCalls(); !slices.Equal(got, []string{"--gemini_dir", own, "usage", "--json", "|usage", "--json"}) {
		t.Fatalf("fallback calls = %q", got)
	}
	if probe(l) != agyUsageCLIRead {
		t.Fatal("source read failed")
	}
	if got := readCalls(); !slices.Equal(got, []string{"usage", "--json"}) {
		t.Fatalf("calls after the fallback = %q", got)
	}
	now = now.Add(agyUsageCLIRetry)
	writeAgyProfileFixture(t, filepath.Join(source, "antigravity-cli", agyLegacyTokenFile),
		fmt.Sprintf(`{"token":{"expiry":%q}}`, now.Add(time.Hour).Format(time.RFC3339)))
	_ = probe(l)
	if got := readCalls(); len(got) == 0 || got[0] != "--gemini_dir" {
		t.Fatalf("calls a day later = %q", got)
	}
}

func TestProbeAgyWrapperUsageUsesTheGeminiItsACPProbeSaw(t *testing.T) {
	oldCLI, oldACP, oldNow := agyUsageCLIProbe, agyUsageACPProbe, agyUsageNow
	t.Cleanup(func() {
		agyUsageCLIProbe, agyUsageACPProbe, agyUsageNow = oldCLI, oldACP, oldNow
		agyWrapperState.reset()
	})
	agyWrapperState.reset()
	now := time.Now()
	agyUsageNow = func() time.Time { return now }
	l := agyUsageLauncher{name: "agy-work", path: "/bin/agy-work", usageRoot: "/state/agy-usage"}
	key := agyWrapperStateKey(l)
	var seen []string
	window := []proto.UsageWindow{{Label: "5h", WindowMinutes: 300}}
	agyUsageCLIProbe = func(_ context.Context, got agyUsageLauncher) (proto.UsageNodeAccount, agyUsageCLIResult) {
		seen = append(seen, got.gemini)
		return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{Windows: window}}, agyUsageCLIRead
	}
	agyUsageACPProbe = func(_ context.Context, got agyUsageLauncher) (proto.UsageNodeAccount, agyUserIdentity, bool) {
		agyWrapperState.storeGemini(agyWrapperStateKey(got), "/home/work/.gemini")
		return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{Windows: window}}, agyUserIdentity{name: "work"}, true
	}
	probeAgyWrapperUsage(t.Context(), l) // ACP: identity and the ~/.gemini its agy used
	probeAgyWrapperUsage(t.Context(), l) // CLI with both
	if !slices.Equal(seen, []string{"/home/work/.gemini"}) {
		t.Fatalf("CLI reads saw %q", seen)
	}
	agyWrapperState.invalidateIdentity(key)
	if got := agyWrapperState.learnedGemini(key); got != "" {
		t.Fatalf("an invalidated identity kept its ~/.gemini %q", got)
	}
}

func TestProbeAgyProfileUsageReadsOnItsUsageOnlyDirectory(t *testing.T) {
	skipWithoutAgyLinks(t)
	oldNow, oldFind := agyUsageNow, findAgyExecutable
	t.Cleanup(func() { agyUsageNow, findAgyExecutable = oldNow, oldFind; agyWrapperState.reset() })
	agyWrapperState.reset()
	now := time.Now().UTC()
	agyUsageNow = func() time.Time { return now }
	home := t.TempDir()
	addAgyProfileFixture(t, home, "work")
	virtual := agyProfileHome(home, "work")
	data := agyProfileData(virtual)
	writeAgyProfileFixture(t, filepath.Join(data, agyProfileToken),
		fmt.Sprintf(`{"token":{"refresh_token":"fixture-work","expiry":%q}}`, now.Add(time.Hour).Format(time.RFC3339Nano)))
	writeAgyProfileFixture(t, filepath.Join(data, "conversations", "c.db"), "conversation")
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	t.Setenv("AGY_TEST_CALLS", calls)
	bin := writeExecutable(t, filepath.Join(dir, "agy"), `#!/bin/sh
echo "$*" >> "$AGY_TEST_CALLS"
[ "$1" = --gemini_dir ] || exit 5
[ "$HOME" = "`+virtual+`" ] || exit 4
grep -q fixture-work "$2/antigravity-cli/antigravity-oauth-token" || exit 3
[ -e "$2/antigravity-cli/conversations" ] && exit 6
printf '{"status":"SUCCESS","command":{"name":"usage","data":{"buckets":[{"window":"5h","remaining_fraction":0.5}]}}}\n'
`)
	findAgyExecutable = func() string { return bin }
	n := &Node{home: home, dir: t.TempDir()}
	root := filepath.Join(n.dir, agyusagedir.Folder)
	account := n.probeAgyProfileUsage(t.Context(), agyUsageLauncher{name: "agy@work", profileID: "work", usageRoot: root})
	if len(account.Windows) != 1 || account.AccountKey == "" {
		t.Fatalf("profile account = %+v", account)
	}
	raw, _ := os.ReadFile(calls)
	own := agyusagedir.Path(root, filepath.Join(virtual, ".gemini"))
	if got := strings.TrimSpace(string(raw)); got != "--gemini_dir "+own+" usage --json" {
		t.Fatalf("calls = %q", got)
	}
	// The profile's own data directory gains no link.
	if err := checkAgyProfilePrivateDataAt(t, data); err != nil {
		t.Fatal(err)
	}
}

func checkAgyProfilePrivateDataAt(t *testing.T, data string) error {
	t.Helper()
	root, err := os.OpenRoot(data)
	if err != nil {
		return err
	}
	defer root.Close()
	return checkAgyProfilePrivateData(root)
}

// A wrapper that moves HOME and starts agy: the probe learns the moved HOME's .gemini from the agy process, not the
// wrapper's own environment.
func TestReadAgyWrapperGeminiFromTheAgyProcess(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	// A program the kernel names agy: sleep under that name.
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	raw, err := os.ReadFile(sleep)
	if err != nil {
		t.Fatal(err)
	}
	agy := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(agy, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(t.TempDir(), "work-home")
	for _, c := range []struct {
		name, wrapper, want string
	}{
		{"moved HOME", "HOME=" + home + " " + agy + " 30 & wait", filepath.Join(home, ".gemini")},
		{"exec", "export HOME=" + home + "; exec " + agy + " 30", filepath.Join(home, ".gemini")},
		{"its own data directory", "HOME=" + home + " " + agy + " 30 --gemini_dir /elsewhere & wait", ""},
		{"two agy processes that disagree", "HOME=" + home + " " + agy + " 30 & HOME=/other " + agy + " 30 & wait", ""},
		{"no agy", "exec " + sleep + " 30", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			cmd := exec.Command("/bin/sh", "-c", c.wrapper)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
			if c.want != "" {
				waitFor(t, "the agy process", func() bool { return readAgyWrapperGemini(t.Context(), cmd.Process.Pid) == c.want })
				return
			}
			time.Sleep(200 * time.Millisecond)
			if got := readAgyWrapperGemini(t.Context(), cmd.Process.Pid); got != "" {
				t.Fatalf("gemini = %q, want none", got)
			}
		})
	}
}
