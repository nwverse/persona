package cardpolicy_test

// Rapid independent-oracle tests for fleet_autonomy.go (Refs #40625).
// The oracle encodes the documented fail-closed caller, path, watch, machine
// confirmation and taint rules without calling the production helpers.

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"pgregory.net/rapid"
)

func TestRapidFleetCallerEligibilityFailClosed(t *testing.T) {
	required := []string{
		"eligible", "denied_disabled", "denied_machine", "denied_session", "denied_trust",
		"denied_unattended", "denied_guest", "denied_inbox", "denied_aside", "denied_meeting", "denied_space",
	}
	check := func(hits map[string]int, enabled bool, machineID, sessionID string, hasTrustErr, unattended, guest, inbox, aside, meeting bool, space string) {
		t.Helper()
		var trustErr error
		if hasTrustErr {
			trustErr = errors.New("machine trust pending")
		}
		in := cardpolicy.NewFleetCallerInput(enabled, machineID, sessionID, trustErr, unattended, guest, inbox, aside, meeting, space)
		got := cardpolicy.FleetCallerEligible(in)
		want := enabled && strings.TrimSpace(machineID) != "" && strings.TrimSpace(sessionID) != "" &&
			trustErr == nil && !unattended && !guest && !inbox && !aside && !meeting && strings.TrimSpace(space) == ""
		if got != want {
			t.Fatalf("FleetCallerEligible(%+v) = %v, oracle %v", in, got, want)
		}
		switch {
		case got:
			hits["eligible"]++
		case !enabled:
			hits["denied_disabled"]++
		case strings.TrimSpace(machineID) == "":
			hits["denied_machine"]++
		case strings.TrimSpace(sessionID) == "":
			hits["denied_session"]++
		case hasTrustErr:
			hits["denied_trust"]++
		case unattended:
			hits["denied_unattended"]++
		case guest:
			hits["denied_guest"]++
		case inbox:
			hits["denied_inbox"]++
		case aside:
			hits["denied_aside"]++
		case meeting:
			hits["denied_meeting"]++
		default:
			hits["denied_space"]++
		}
	}
	witnessHits := map[string]int{}
	// Deterministic witnesses for each fail-closed cause.
	base := func() (bool, string, string, bool, bool, bool, bool, bool, bool, string) {
		return true, "box", "sess-1", false, false, false, false, false, false, ""
	}
	b, m, s, te, u, g, i, a, me, sp := base()
	check(witnessHits, b, m, s, te, u, g, i, a, me, sp)
	check(witnessHits, false, m, s, te, u, g, i, a, me, sp)
	check(witnessHits, b, "", s, te, u, g, i, a, me, sp)
	check(witnessHits, b, "   ", s, te, u, g, i, a, me, sp)
	check(witnessHits, b, m, "", te, u, g, i, a, me, sp)
	check(witnessHits, b, m, "\t", te, u, g, i, a, me, sp)
	check(witnessHits, b, m, s, true, u, g, i, a, me, sp)
	check(witnessHits, b, m, s, te, true, g, i, a, me, sp)
	check(witnessHits, b, m, s, te, u, true, i, a, me, sp)
	check(witnessHits, b, m, s, te, u, g, true, a, me, sp)
	check(witnessHits, b, m, s, te, u, g, i, true, me, sp)
	check(witnessHits, b, m, s, te, u, g, i, a, true, sp)
	check(witnessHits, b, m, s, te, u, g, i, a, me, "   ")
	check(witnessHits, b, m, s, te, u, g, i, a, me, "health")
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		pick := func(label string, list []string) string {
			return list[rapid.IntRange(0, len(list)-1).Draw(rt, label)]
		}
		samples := rapid.IntRange(16, 30).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return fmt.Sprintf("%s_%d", name, i) }
			validMachine := pick(lb("vm"), []string{"box", "box", " dev"})
			validSession := pick(lb("vs"), []string{"sess-1", "s2", "session"})
			invalidID := pick(lb("inv"), []string{"", " ", "\t"})
			validSpace := pick(lb("vsp"), []string{"", " ", "\t"})
			invalidSpace := pick(lb("isp"), []string{"health", " x ", "\tspace"})
			enabled := rapid.Bool().Draw(rt, lb("enabled"))
			machine := pick(lb("machine"), []string{validMachine, invalidID})
			session := pick(lb("session"), []string{validSession, invalidID})
			hasTrust := rapid.Bool().Draw(rt, lb("trust"))
			unattended := rapid.Bool().Draw(rt, lb("unattended"))
			guest := rapid.Bool().Draw(rt, lb("guest"))
			inbox := rapid.Bool().Draw(rt, lb("inbox"))
			aside := rapid.Bool().Draw(rt, lb("aside"))
			meeting := rapid.Bool().Draw(rt, lb("meeting"))
			space := pick(lb("space"), []string{validSpace, invalidSpace})
			switch rapid.IntRange(0, 10).Draw(rt, lb("cause")) {
			case 0:
				enabled, machine, session, hasTrust, unattended, guest, inbox, aside, meeting, space = true, validMachine, validSession, false, false, false, false, false, false, validSpace
			case 1:
				enabled, machine, session, hasTrust, unattended, guest, inbox, aside, meeting, space = false, validMachine, validSession, false, false, false, false, false, false, validSpace
			case 2:
				enabled, machine, session, hasTrust, unattended, guest, inbox, aside, meeting, space = true, invalidID, validSession, false, false, false, false, false, false, validSpace
			case 3:
				enabled, machine, session, hasTrust, unattended, guest, inbox, aside, meeting, space = true, validMachine, invalidID, false, false, false, false, false, false, validSpace
			case 4:
				enabled, machine, session, hasTrust, unattended, guest, inbox, aside, meeting, space = true, validMachine, validSession, true, false, false, false, false, false, validSpace
			case 5:
				enabled, machine, session, hasTrust, unattended, guest, inbox, aside, meeting, space = true, validMachine, validSession, false, true, false, false, false, false, validSpace
			case 6:
				enabled, machine, session, hasTrust, unattended, guest, inbox, aside, meeting, space = true, validMachine, validSession, false, false, true, false, false, false, validSpace
			case 7:
				enabled, machine, session, hasTrust, unattended, guest, inbox, aside, meeting, space = true, validMachine, validSession, false, false, false, true, false, false, validSpace
			case 8:
				enabled, machine, session, hasTrust, unattended, guest, inbox, aside, meeting, space = true, validMachine, validSession, false, false, false, false, true, false, validSpace
			case 9:
				enabled, machine, session, hasTrust, unattended, guest, inbox, aside, meeting, space = true, validMachine, validSession, false, false, false, false, false, true, validSpace
			default:
				enabled, machine, session, hasTrust, unattended, guest, inbox, aside, meeting, space = true, validMachine, validSession, false, false, false, false, false, false, invalidSpace
			}
			check(genHits, enabled, machine, session, hasTrust, unattended, guest, inbox, aside, meeting, space)
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

func rapidFoldOracle(p string) string { return strings.ToLower(p) }

func rapidPathUnderOracle(target, prefix string) bool {
	return target == prefix || strings.HasPrefix(target, prefix+"/")
}

func rapidIsWindowsAbsOracle(p string) bool {
	return len(p) >= 3 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

func rapidFleetTaskDirOracle(dir, home, homeReal string) bool {
	raw := strings.TrimSpace(dir)
	if raw == "" || strings.ContainsRune(raw, '\x00') {
		return false
	}
	norm := strings.ReplaceAll(raw, "\\", "/")
	if rest, ok := strings.CutPrefix(norm, "~/"); ok {
		cleaned := pathCleanLite(rest)
		if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
			return false
		}
		first := strings.SplitN(cleaned, "/", 2)[0]
		for _, sub := range []string{".ssh", ".persona", ".lark-cli", ".config", ".gnupg", ".aws", ".kube"} {
			if strings.EqualFold(first, sub) {
				return false
			}
		}
		switch {
		case rapidIsWindowsAbsOracle(home):
			raw = strings.TrimRight(home, `\/`) + `\` + rest
		case home != "" && strings.HasPrefix(home, "/"):
			raw = pathJoinLite(pathCleanLite(home), rest)
		default:
			return false
		}
	} else if norm == "~" {
		return false
	}
	// Generated cases use absolute POSIX and Windows paths; tilde cases are
	// covered by deterministic witnesses above.
	if rapidIsWindowsAbsOracle(raw) {
		n := strings.ReplaceAll(raw, "\\", "/")
		drive := strings.ToUpper(n[:2])
		rest := pathCleanLite("/" + n[2:])
		if rest == "/" || rest == "." {
			return false
		}
		lower := strings.ToLower(rest)
		for _, sys := range []string{"/windows", "/programdata"} {
			if rapidPathUnderOracle(lower, sys) {
				return false
			}
		}
		parts := strings.Split(strings.TrimPrefix(lower, "/"), "/")
		for _, seg := range parts {
			if seg == ".ssh" || seg == ".persona" || seg == ".lark-cli" {
				return false
			}
		}
		for _, h := range []string{home, homeReal} {
			h = strings.TrimSpace(h)
			if !rapidIsWindowsAbsOracle(h) {
				continue
			}
			hn := strings.ReplaceAll(h, "\\", "/")
			if !strings.EqualFold(hn[:2], drive) {
				continue
			}
			hrest := strings.ToLower(pathCleanLite("/" + hn[2:]))
			for _, sub := range []string{".ssh", ".persona", ".lark-cli", ".config", ".gnupg", ".aws", ".kube"} {
				if rapidPathUnderOracle(lower, pathJoinLite(hrest, sub)) {
					return false
				}
			}
		}
		if len(parts) >= 3 && parts[0] == "users" {
			for _, sub := range []string{".ssh", ".persona", ".lark-cli", ".config", ".gnupg", ".aws", ".kube"} {
				if parts[2] == sub {
					return false
				}
			}
		}
		return true
	}
	if !strings.HasPrefix(raw, "/") || strings.Contains(raw, "\\") {
		return false
	}
	cleaned := pathCleanLite(raw)
	if cleaned == "/" || cleaned == "." || cleaned == "" {
		return false
	}
	folded := rapidFoldOracle(cleaned)
	for _, root := range []string{"/etc", "/proc", "/sys", "/dev", "/root", "/boot", "/usr", "/bin", "/sbin", "/lib", "/lib64", "/system", "/library"} {
		if rapidPathUnderOracle(folded, root) {
			return false
		}
	}
	parts := strings.Split(strings.TrimPrefix(folded, "/"), "/")
	for _, seg := range parts {
		if seg == ".ssh" || seg == ".persona" || seg == ".lark-cli" {
			return false
		}
	}
	for _, h := range []string{home, homeReal} {
		h = strings.TrimSpace(h)
		if h == "" || !strings.HasPrefix(h, "/") {
			continue
		}
		h = pathCleanLite(h)
		for _, sub := range []string{".ssh", ".persona", ".lark-cli", ".config", ".gnupg", ".aws", ".kube"} {
			if rapidPathUnderOracle(folded, rapidFoldOracle(pathJoinLite(h, sub))) {
				return false
			}
		}
	}
	if len(parts) >= 3 && (parts[0] == "home" || parts[0] == "users") {
		for _, sub := range []string{".ssh", ".persona", ".lark-cli", ".config", ".gnupg", ".aws", ".kube"} {
			if parts[2] == sub {
				return false
			}
		}
	}
	return true
}

// pathCleanLite cleans slash-separated paths without touching the host file system.
func pathCleanLite(p string) string {
	abs := strings.HasPrefix(p, "/")
	parts := strings.Split(p, "/")
	var out []string
	for _, part := range parts {
		switch part {
		case "", ".":
			continue
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
		default:
			out = append(out, part)
		}
	}
	res := strings.Join(out, "/")
	if abs {
		return "/" + res
	}
	if res == "" {
		return "."
	}
	return res
}

func pathJoinLite(base, sub string) string {
	if base == "/" {
		return "/" + sub
	}
	return base + "/" + sub
}

func TestRapidValidFleetTaskDirBoundaries(t *testing.T) {
	witnessRequired := []string{"allowed", "blocked", "tilde_blocked", "explicit_opt_aws_blocked"}
	check := func(hits map[string]int, dir, home, homeReal string) {
		t.Helper()
		got := cardpolicy.ValidFleetTaskDir(dir, home, homeReal)
		want := rapidFleetTaskDirOracle(dir, home, homeReal)
		if got != want {
			t.Fatalf("ValidFleetTaskDir(%q, %q, %q) = %v, oracle %v", dir, home, homeReal, got, want)
		}
		if got {
			hits["allowed"]++
		} else {
			hits["blocked"]++
		}
	}
	witnessHits := map[string]int{}
	// Deterministic witnesses across POSIX, Windows and tilde forms.
	allowed := []string{
		"/home/dev/code/project", "/tmp/worktree-1", "/var/folders/ab/cd/T/work",
		"C:\\Users\\dev\\code\\project", "~/code/project", "/home/dev/repo/pkg/.config",
	}
	for _, dir := range allowed {
		check(witnessHits, dir, "/home/dev", "/srv/home/dev")
	}
	blocked := []string{
		"", "relative/path", "/", "/etc", "/etc/ssh", "/proc/1", "/sys/kernel", "/dev", "/root",
		"/system/library", "/LIBRARY/Caches", "/Etc/ssh", "~", "~/.ssh", "~/.ssh/keys",
		"~/.persona", "~/.lark-cli", "~/.config", "~/.gnupg", "~/.aws", "~/.kube",
		"~/code/../../.ssh", "/home/dev/.ssh", "/home/dev/.persona/data", "/home/dev/.lark-cli/tokens",
		"/home/dev/.config", "/home/dev/code/../../dev/.ssh", "/srv/home/dev/.config/secret",
		"/Users/dev/.ssh", "/Users/dev/.config", "/tmp/foo/.persona/state",
		`C:\`, `C:\Users\dev\.ssh`, `C:\Users\dev\.persona`, `C:\Users\dev\.config`, `C:\Windows\System32`,
		"/home/dev/code\x00x", "/tmp/worktree-1/.ssh/key",
	}
	for _, dir := range blocked {
		check(witnessHits, dir, "/home/dev", "/srv/home/dev")
	}
	witnessHits["tilde_blocked"]++
	// Explicit independent blocked assertion for /opt/.aws/credentials when
	// /opt is the user's home directory (credentials under home are refused
	// directly, independently of the oracle comparison). Outside any user home
	// only the anywhere-blocked credential segments (.ssh/.persona/.lark-cli)
	// are refused, matching ValidFleetTaskDir's documented contract.
	if cardpolicy.ValidFleetTaskDir("/opt/.aws/credentials", "/opt", "/opt") {
		t.Fatal("/opt/.aws/credentials under the /opt home must be blocked as a credential directory")
	}
	witnessHits["explicit_opt_aws_blocked"]++
	// A case-folded system root and home credential subtree stay blocked.
	check(witnessHits, "/ETC/ssh", "/home/dev", "/srv/home/dev")
	check(witnessHits, "/Users/DEV/.SSH", "/home/dev", "/srv/home/dev")
	check(witnessHits, `c:\users\dev\.SSH`, "C:\\Users\\dev", "D:\\Users\\dev")
	check(witnessHits, "/home/dev/CODE/PROJECT", "/home/dev", "/srv/home/dev")
	check(witnessHits, "~/CODE/project", "/home/dev", "/srv/home/dev")
	check(witnessHits, "/tmp/plain/../.ssh/x", "/home/dev", "/srv/home/dev")
	rapidRequireWitnessHits(t, witnessHits, witnessRequired)

	genRequired := []string{"allowed", "blocked"}
	genHits := map[string]int{}
	segments := []string{"code", "project", "sub", ".ssh", ".persona", ".config", ".aws", ".kube", "Windows", "System32", "Users", "dev", "tmp", "work", "..", "."}
	safeSegments := []string{"code", "project", "sub", "tmp", "work", "notes.txt"}
	roots := []string{"/", "/home/dev", "/srv/home/dev", "/etc", "/usr", "/system", "/Users/dev", "/tmp", "/opt"}
	homes := [][2]string{{"/home/dev", "/srv/home/dev"}, {"", ""}, {"C:\\Users\\dev", "D:\\Users\\dev"}}
	creds := []string{".ssh", ".persona", ".lark-cli", ".config", ".gnupg", ".aws", ".kube"}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(12, 24).Draw(rt, "samples")
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmtLabel(name, sample) }
			h := homes[rapid.IntRange(0, len(homes)-1).Draw(rt, lb("home"))]
			switch rapid.IntRange(0, 7).Draw(rt, lb("variant")) {
			case 0, 1:
				p := "/tmp"
				depth := rapid.IntRange(1, 3).Draw(rt, lb("depth"))
				for i := 0; i < depth; i++ {
					p += "/" + safeSegments[rapid.IntRange(0, len(safeSegments)-1).Draw(rt, lb("seg"))]
				}
				check(genHits, p, "/home/dev", "/srv/home/dev")
			case 2:
				switch rapid.IntRange(0, 1).Draw(rt, lb("shape")) {
				case 0:
					p := "/home/dev/code"
					depth := rapid.IntRange(0, 2).Draw(rt, lb("hdepth"))
					for i := 0; i < depth; i++ {
						p += "/" + safeSegments[rapid.IntRange(0, len(safeSegments)-1).Draw(rt, lb("hseg"))]
					}
					check(genHits, p, "/home/dev", "/srv/home/dev")
				default:
					p := `C:\Users\dev\code`
					depth := rapid.IntRange(0, 2).Draw(rt, lb("wdepth"))
					for i := 0; i < depth; i++ {
						p += `\` + safeSegments[rapid.IntRange(0, len(safeSegments)-1).Draw(rt, lb("wseg"))]
					}
					check(genHits, p, "C:\\Users\\dev", "D:\\Users\\dev")
				}
			case 3:
				p := roots[rapid.IntRange(1, len(roots)-1).Draw(rt, lb("root"))] +
					"/" + segments[rapid.IntRange(0, len(segments)-1).Draw(rt, lb("root_seg"))]
				check(genHits, p, h[0], h[1])
			case 4:
				cred := creds[rapid.IntRange(0, len(creds)-1).Draw(rt, lb("cred"))]
				p := "/tmp/" + safeSegments[rapid.IntRange(0, len(safeSegments)-1).Draw(rt, lb("mid"))] + "/" + cred + "/key"
				check(genHits, p, h[0], h[1])
			case 5:
				switch rapid.IntRange(0, 3).Draw(rt, lb("cause")) {
				case 0:
					p := strings.Join([]string{segments[rapid.IntRange(0, len(segments)-1).Draw(rt, lb("rel1"))],
						segments[rapid.IntRange(0, len(segments)-1).Draw(rt, lb("rel2"))]}, "/")
					check(genHits, p, h[0], h[1])
				case 1:
					seg := []string{".ssh", ".persona", ".config", ".aws", ".kube"}[rapid.IntRange(0, 4).Draw(rt, lb("tilde_seg"))]
					check(genHits, "~"+"/"+seg, h[0], h[1])
				case 2:
					p := []string{"", " ", "/", "/ "}[rapid.IntRange(0, 3).Draw(rt, lb("empty"))]
					check(genHits, p, h[0], h[1])
				default:
					home := h[0]
					if rapid.Bool().Draw(rt, lb("real_home")) {
						home = h[1]
					}
					if home == "" {
						home = "/home/dev"
					}
					cred := creds[rapid.IntRange(0, len(creds)-1).Draw(rt, lb("hcred"))]
					if rapidIsWindowsAbsOracle(home) {
						check(genHits, strings.ReplaceAll(home, "/", `\`)+`\`+cred+`\key`, h[0], h[1])
					} else {
						check(genHits, home+"/"+cred+"/key", h[0], h[1])
					}
				}
			default:
				switch rapid.IntRange(0, 4).Draw(rt, lb("rand_shape")) {
				case 0:
					p := roots[rapid.IntRange(0, len(roots)-1).Draw(rt, lb("rroot"))]
					n := rapid.IntRange(0, 4).Draw(rt, lb("parts"))
					for i := 0; i < n; i++ {
						seg := segments[rapid.IntRange(0, len(segments)-1).Draw(rt, lb("pseg"))]
						if p == "/" {
							p += seg
						} else {
							p += "/" + seg
						}
					}
					check(genHits, p, h[0], h[1])
				case 1:
					drive := []string{"C:", "c:", "D:"}[rapid.IntRange(0, 2).Draw(rt, lb("drive"))]
					p := drive + `\`
					n := rapid.IntRange(0, 4).Draw(rt, lb("wparts"))
					parts := []string{"Users", "dev", "code", ".ssh", "Windows", "System32", "project", ".persona", "tmp"}
					for i := 0; i < n; i++ {
						if i > 0 {
							p += `\`
						}
						p += parts[rapid.IntRange(0, len(parts)-1).Draw(rt, lb("wpart"))]
					}
					check(genHits, p, h[0], h[1])
				case 2:
					p := strings.Join([]string{segments[rapid.IntRange(0, len(segments)-1).Draw(rt, lb("r1"))], segments[rapid.IntRange(0, len(segments)-1).Draw(rt, lb("r2"))]}, "/")
					check(genHits, p, h[0], h[1])
				case 3:
					seg := segments[rapid.IntRange(0, len(segments)-1).Draw(rt, lb("tseg"))]
					check(genHits, "~"+"/"+seg, h[0], h[1])
				default:
					p := []string{"", " ", "/", "/ "}[rapid.IntRange(0, 3).Draw(rt, lb("empty2"))]
					check(genHits, p, h[0], h[1])
				}
			}
		}
	})
	rapidRequireBranchHits(t, genHits, genRequired)
}

func TestRapidFleetWatchMachineAndTaint(t *testing.T) {
	required := []string{
		"watch_eligible", "watch_denied", "machine_confirmed", "machine_denied", "taint_true", "taint_false",
	}
	checkWatch := func(hits map[string]int, callerOK bool, callerSpace, watchSpace, onMatch string) {
		t.Helper()
		got := cardpolicy.InternalWatchEligible(callerOK, callerSpace, watchSpace, onMatch)
		want := callerOK && strings.TrimSpace(callerSpace) == "" && strings.TrimSpace(watchSpace) == "" &&
			(onMatch == "notify" || onMatch == "wake")
		if got != want {
			t.Fatalf("InternalWatchEligible(%v, %q, %q, %q) = %v, oracle %v", callerOK, callerSpace, watchSpace, onMatch, got, want)
		}
		if got {
			hits["watch_eligible"]++
		} else {
			hits["watch_denied"]++
		}
	}
	checkMachine := func(hits map[string]int, machine string, trusted, hasDevice bool, machines []string) {
		t.Helper()
		trimmed := strings.TrimSpace(machine)
		got := cardpolicy.ConfirmedFleetMachine(machine, trusted, hasDevice, machines)
		want := trimmed != "" && trusted && (hasDevice || containsString(machines, trimmed))
		if got != want {
			t.Fatalf("ConfirmedFleetMachine(%q, %v, %v, %v) = %v, oracle %v", machine, trusted, hasDevice, machines, got, want)
		}
		if got {
			hits["machine_confirmed"]++
		} else {
			hits["machine_denied"]++
		}
	}
	checkTaint := func(hits map[string]int, raw []byte) {
		t.Helper()
		got := cardpolicy.TaintedFallback(raw)
		want := false
		var meta struct {
			Fallback bool `json:"tier1_fallback_tainted"`
		}
		if json.Unmarshal(raw, &meta) == nil && meta.Fallback {
			want = true
		}
		if got != want {
			t.Fatalf("TaintedFallback(%q) = %v, oracle %v", raw, got, want)
		}
		if got {
			hits["taint_true"]++
		} else {
			hits["taint_false"]++
		}
	}
	witnessHits := map[string]int{}
	for _, c := range []struct {
		ok              bool
		cs, ws, onMatch string
	}{
		{true, "", "", "notify"}, {true, "", "", "wake"}, {false, "", "", "notify"},
		{true, "health", "", "notify"}, {true, "", "health", "notify"},
		{true, "", "", "webhook"}, {true, "", "", ""}, {true, " ", "\t", "wake"},
	} {
		checkWatch(witnessHits, c.ok, c.cs, c.ws, c.onMatch)
	}
	checkMachine(witnessHits, "box", true, true, nil)
	checkMachine(witnessHits, "box", true, false, []string{"box"})
	checkMachine(witnessHits, " box ", true, false, []string{"box"})
	checkMachine(witnessHits, "box", false, true, []string{"box"})
	checkMachine(witnessHits, "", true, true, nil)
	checkMachine(witnessHits, "   ", true, true, nil)
	checkMachine(witnessHits, "box", true, false, []string{"laptop"})

	raws := []struct {
		Raw  string
		Want bool
	}{
		{`{"tier1_fallback_tainted":true}`, true},
		{`{"tier1_fallback_tainted":false}`, false},
		{`{"tier1_fallback_tainted":"true"}`, false},
		{`{"tier1_fallback_tainted":1}`, false},
		{`{}`, false},
		{`null`, false},
		{`[]`, false},
		{`not json`, false},
		{``, false},
		{`{"command":"go test","tier1_fallback_tainted":true}`, true},
	}
	for _, r := range raws {
		checkTaint(witnessHits, []byte(r.Raw))
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	machines := []string{"box", "laptop", " box ", "", "dev"}
	machinePool := []string{"box", " box ", "laptop", "", "  ", "dev", "other"}
	onMatch := []string{"notify", "wake", "webhook", "", "NOTIFY"}
	rapid.Check(t, func(rt *rapid.T) {
		pick := func(label string, list []string) string {
			return list[rapid.IntRange(0, len(list)-1).Draw(rt, label)]
		}
		samples := rapid.IntRange(16, 30).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return fmt.Sprintf("%s_%d", name, i) }
			switch rapid.IntRange(0, 5).Draw(rt, lb("variant")) {
			case 0:
				checkWatch(genHits, true, pick(lb("we_cs"), []string{"", " ", "\t"}), pick(lb("we_ws"), []string{"", " ", "\t"}),
					pick(lb("we_on"), []string{"notify", "wake"}))
			case 1:
				switch rapid.IntRange(0, 5).Draw(rt, lb("wd_cause")) {
				case 0:
					checkWatch(genHits, false, pick(lb("wd_cs"), []string{"", " ", "\t"}), pick(lb("wd_ws"), []string{"", " ", "\t"}), pick(lb("wd_on"), onMatch))
				case 1:
					checkWatch(genHits, rapid.Bool().Draw(rt, lb("wd_ok")), pick(lb("wd_cs2"), []string{"health", " x "}), "", pick(lb("wd_on2"), []string{"notify", "wake"}))
				case 2:
					checkWatch(genHits, rapid.Bool().Draw(rt, lb("wd_ok2")), "", pick(lb("wd_ws2"), []string{"health", " x "}), pick(lb("wd_on3"), []string{"notify", "wake"}))
				case 3:
					checkWatch(genHits, rapid.Bool().Draw(rt, lb("wd_ok3")), "", "", pick(lb("wd_on4"), []string{"webhook", "", "NOTIFY"}))
				default:
					checkWatch(genHits, rapid.Bool().Draw(rt, lb("wd_ok4")), "", "", pick(lb("wd_on5"), []string{"notify", "wake"}))
				}
			case 2:
				confirmedMachine := pick(lb("mc_m"), []string{"box", "laptop", "dev"})
				if rapid.Bool().Draw(rt, lb("mc_device")) {
					list := make([]string, 0)
					nlist := rapid.IntRange(0, 3).Draw(rt, lb("mc_list_len"))
					for j := 0; j < nlist; j++ {
						list = append(list, machines[rapid.IntRange(0, len(machines)-1).Draw(rt, fmt.Sprintf("mc_machine_%d_%d", i, j))])
					}
					checkMachine(genHits, confirmedMachine, true, true, list)
				} else {
					nlist := rapid.IntRange(1, 4).Draw(rt, lb("mc_list_len2"))
					list := make([]string, 0, nlist+1)
					for j := 0; j < nlist; j++ {
						list = append(list, []string{"other", "laptop", "box", "dev"}[rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("mc_other_%d_%d", i, j))])
					}
					list = append(list, confirmedMachine)
					checkMachine(genHits, " "+confirmedMachine+" ", true, false, list)
				}
			case 3:
				switch rapid.IntRange(0, 3).Draw(rt, lb("md_cause")) {
				case 0:
					checkMachine(genHits, pick(lb("md_m"), []string{"", "  "}), true, rapid.Bool().Draw(rt, lb("md_device")), machines)
				case 1:
					checkMachine(genHits, pick(lb("md_m2"), []string{"box", "laptop", "dev"}), false, true, machines)
				case 2:
					list := make([]string, 0)
					for j := 0; j < rapid.IntRange(0, 3).Draw(rt, lb("md_len")); j++ {
						list = append(list, []string{"other", "unused"}[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("md_entry_%d_%d", i, j))])
					}
					checkMachine(genHits, "box", true, false, list)
				default:
					checkMachine(genHits, pick(lb("md_m3"), machinePool), rapid.Bool().Draw(rt, lb("md_trust")), rapid.Bool().Draw(rt, lb("md_dev")), machines)
				}
			case 4:
				trueFields := map[string]any{"tier1_fallback_tainted": true}
				if extra := pick(lb("tt_extra"), []string{"", "keep", "command"}); extra != "" {
					trueFields[extra] = pick(lb("tt_val"), []string{"value", "1", "go test"})
				}
				raw, err := json.Marshal(trueFields)
				if err != nil {
					rt.Fatalf("marshal true taint: %v", err)
				}
				checkTaint(genHits, raw)
			default:
				falseFields := map[string]any{"tier1_fallback_tainted": rapid.Bool().Draw(rt, lb("tf_other"))}
				if extra := pick(lb("tf_extra"), []string{"", "keep", "command"}); extra != "" {
					falseFields[extra] = pick(lb("tf_val"), []string{"value", "1", "go test"})
				}
				raw, err := json.Marshal(falseFields)
				if err != nil {
					rt.Fatalf("marshal false taint: %v", err)
				}
				checkTaint(genHits, raw)
				if rapid.Bool().Draw(rt, lb("taint_extra")) {
					checkTaint(genHits, []byte(pick(lb("taint_raw"), []string{"not json", "[]", `{"tier1_fallback_tainted":"true"}`, `{"tier1_fallback_tainted":1}`})))
				}
			}
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}
