package larkgateport

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

var (
	clusterSwitches = map[string]bool{"--help": true, "-h": true, "-v": true, "-b": true}
	clusterValues   = map[string]bool{"--data": true, "--as": true, "-o": true, "-q": true, "-b": true} // -b: switch or value, by command
)

func TestSplitCLIArgsShortFlags(t *testing.T) {
	for _, tc := range []struct {
		args, words, flags string
	}{
		// A value flag at the end of a cluster takes the next word, whatever it looks like.
		{"api POST -ho out.bin --help=false /x", "api POST /x", "-h -o out.bin --help=false"},
		{"api POST -hq . --help=false /x", "api POST /x", "-h -q . --help=false"},
		{"api POST -hq --data /x", "api POST /x", "-h -q --data"},
		{"api POST -hq -- /x", "api POST /x", "-h -q --"},
		{"im +messages-send -hq . --data {}", "im +messages-send", "-h -q . --data {}"},
		// The rest of the token is the value, even when it spells other flags.
		{"api POST -hoout.bin /x", "api POST /x", "-h -o=out.bin"},
		{"api POST -oh /x", "api POST /x", "-o=h"},
		{"api POST -o=f /x", "api POST /x", "-o=f"},
		{"api POST -ho=f /x", "api POST /x", "-h -o=f"},
		{"api POST -o= /x", "api POST /x", "-o=="},
		{"-hoout.bin api POST /x", "api POST /x", "-h -o=out.bin"},
		// Switches take nothing.
		{"api POST -hv /x", "api POST /x", "-h -v"},
		{"-hv api POST /x", "api POST /x", "-h -v"},
		{"api POST -hh=false /x", "api POST /x", "-h -h=false"},
		// Two-character flags, and a value flag with nothing after it.
		{"im -o f +messages-send", "im +messages-send", "-o f"},
		{"im --help --help --as bot +messages-send", "im +messages-send", "--help --help --as bot"},
		{"im --help +messages-send --as bot", "im +messages-send", "--help --as bot"},
		{"api --help -o f -- GET", "api", "--help -o f -- GET"},
		{"api POST /x -h", "api POST /x", "-h"},
		{"api POST /x -ho", "api POST /x", "-h -o"},
	} {
		words, flags, unknown, unresolved := SplitCLIArgs(strings.Fields(tc.args), clusterSwitches, clusterValues)
		if unknown || unresolved || strings.Join(words, " ") != tc.words || strings.Join(flags, " ") != tc.flags {
			t.Errorf("%q: words=%q flags=%q unknown=%v unresolved=%v", tc.args, words, flags, unknown, unresolved)
		}
	}
	for _, args := range []string{
		"api POST -x f /x", "api POST -hx f /x", "api POST -xh /x", "api POST -h= /x", "api POST -hé /x", "-x api POST /x",
		"api POST -b f /x", "api POST -hb f /x", // a letter that takes a value only in some commands
		// lark-cli finds the command first, and that pass pairs these flags with other words.
		"-ho api f POST /x", "im -hq +messages-send .", "im messages -hq create .",
		"-h -o api f POST /x", "--help -o api f POST /x", "-h --as api user POST /x", "--help -- api POST /x",
		"-h POST api /x", "--help POST api /x", "im --help +messages-send messages create",
		"im --help +messages-send -hq messages -hq create",
	} {
		if words, _, _, unresolved := SplitCLIArgs(strings.Fields(args), clusterSwitches, clusterValues); !unresolved {
			t.Errorf("%q: resolved to %q", args, words)
		}
		if ReadonlyArgs(strings.Fields(strings.Replace(args, "POST", "GET", 1)), clusterSwitches, clusterValues, nil) {
			t.Errorf("%q: accepted as read-only", args)
		}
	}
}

// Only a "--" that no flag took ends the flags, and a cluster past it stays as it was written (#53177, #25899).
func TestSplitTerminatedCLIArgsClusters(t *testing.T) {
	for _, tc := range []struct{ args, words, flags, rest string }{
		{"api -ho out --help=false --data {} -- POST /x", "api", "-h -o out --help=false --data {}", "-- POST /x"},
		{"api POST -hq -- --data {} -- /x", "api POST", "-h -q -- --data {}", "-- /x"},
		{"api POST -hq -- /x", "api POST /x", "-h -q --", ""},
		{"api POST -hoout -- /x -hq .", "api POST", "-h -o=out", "-- /x -hq ."},
		{"api POST -- /x -z", "api POST", "", "-- /x -z"},
		{"api POST /x -ho --", "api POST /x", "-h -o --", ""},
	} {
		words, flags, rest, unknown, unresolved := SplitTerminatedCLIArgs(strings.Fields(tc.args), clusterSwitches, clusterValues)
		if unknown || unresolved || strings.Join(words, " ") != tc.words || strings.Join(flags, " ") != tc.flags || strings.Join(rest, " ") != tc.rest {
			t.Errorf("%q: words=%q flags=%q rest=%q unknown=%v unresolved=%v", tc.args, words, flags, rest, unknown, unresolved)
		}
	}
	// What makes the command doubtful before "--" is not forgotten there.
	for _, args := range []string{"api -hx -- POST /x", "-ho api -- POST /x", "--help -- api POST /x", "im --help +send -hq messages -- create"} {
		if _, _, _, _, unresolved := SplitTerminatedCLIArgs(strings.Fields(args), clusterSwitches, clusterValues); !unresolved {
			t.Errorf("%q: resolved", args)
		}
	}
}

// A read-only call has to be provable, and `-qo out` is easily taken for an output file.
func TestReadonlyArgsRefusesAttachedShortValues(t *testing.T) {
	for _, args := range []string{"docs search -qo out", "docs search -ho=f", "docs search -hoout"} {
		if ReadonlyArgs(strings.Fields(args), clusterSwitches, clusterValues, nil) {
			t.Errorf("%q: accepted as read-only", args)
		}
	}
}

// cobraRun is an independent model of what lark-cli does with argv: Cobra's Find picks the command, then pflag parses
// the other tokens for it. It knows the switches -h, -v and --help and the values -o, -q and --as. ok is false when
// lark-cli stops with a usage error. split says a flag before the last command word took a value that Find had not
// skipped with it, or that Find skipped a word pflag reads as an operand.
func cobraRun(args []string) (words []string, values map[string]string, split, ok bool) {
	tree := map[string][]string{"": {"api", "im"}, "im": {"+send", "messages"}, "im messages": {"create"}}
	operands := map[string]int{"api": 2, "im +send": 0, "im messages create": 0}
	isFlag := func(s string) bool { return len(s) > 1 && s[0] == '-' }

	// Find restarts from the first remaining token at every level. No flag is known to be a switch yet.
	command := map[int]bool{} // tokens that are command words
	skippedWith := map[int]int{}
	path, last := "", 0
	for len(tree[path]) > 0 {
		clear(skippedWith)
		found := -1
		for i := 0; i < len(args) && found < 0; i++ {
			switch {
			case command[i]:
			case !isFlag(args[i]):
				found = i
			case !strings.Contains(args[i], "=") && (len(args[i]) == 2 || strings.HasPrefix(args[i], "--")):
				flag := i
				for i++; command[i]; i++ {
				}
				skippedWith[i] = flag
			}
		}
		if found < 0 || !slices.Contains(tree[path], args[found]) {
			return nil, nil, false, false
		}
		path, last = strings.TrimSpace(path+" "+args[found]), max(last, found)
		command[found] = true
	}

	// pflag: interspersed flags, clusters one letter at a time.
	var rest []int
	for i := range args {
		if !command[i] {
			rest = append(rest, i)
		}
	}
	words, values = strings.Fields(path), map[string]string{}
	n := 0
	for len(rest) > 0 {
		at := rest[0]
		token := args[at]
		rest = rest[1:]
		next := func() (string, bool) {
			if len(rest) == 0 {
				return "", false
			}
			i := rest[0]
			rest = rest[1:]
			if flag, skipped := skippedWith[i]; at < last && (!skipped || flag != at) {
				split = true
			}
			return args[i], true
		}
		if !isFlag(token) {
			_, skipped := skippedWith[at]
			split = split || skipped && at < last
			words = append(words, token)
			n++
			continue
		}
		if strings.HasPrefix(token, "--") {
			key, val, inline := strings.Cut(token, "=")
			if key == "--help" && !inline {
				val = "true"
			} else if key == "--as" && !inline {
				if val, inline = next(); !inline {
					return nil, nil, false, false
				}
			}
			values[key] = val
			continue
		}
		for s := token[1:]; s != ""; {
			key := "-" + s[:1]
			if !strings.Contains("hvoq", s[:1]) {
				return nil, nil, false, false
			}
			takes := s[0] == 'o' || s[0] == 'q'
			switch {
			case len(s) > 2 && s[1] == '=':
				values[key], s = s[2:], ""
			case !takes:
				values[key], s = "true", s[1:]
			case len(s) > 1:
				values[key], s = s[1:], ""
			default:
				if values[key], ok = next(); !ok {
					return nil, nil, false, false
				}
				s = ""
			}
		}
	}
	return words, values, split, n == operands[path]
}

// For every argv lark-cli would run, the gate either reads the same command, operands and flag values or refuses it.
// It refuses only when Cobra's two passes pair a flag with different words before the command was found, or under a resource
// command, which the gate cannot tell from a group with more subcommands (#53177).
func TestRapidSplitCLIArgsMatchesCobra(t *testing.T) {
	commands := [][]string{{"api", "GET", "/x"}, {"im", "+send"}, {"im", "messages", "create"}}
	rapid.Check(t, func(t *rapid.T) {
		args := slices.Clone(rapid.SampledFrom(commands).Draw(t, "command"))
		flag := rapid.Custom(func(t *rapid.T) string {
			if rapid.IntRange(0, 3).Draw(t, "long") == 0 {
				return rapid.SampledFrom([]string{"--help", "--help=false", "--as", "--as=bot"}).Draw(t, "name")
			}
			letters := rapid.StringOfN(rapid.SampledFrom([]rune("hhvoqx")), 1, 3, -1).Draw(t, "letters")
			return "-" + letters + rapid.SampledFrom([]string{"", "", "", "=false", "=", ".", "out"}).Draw(t, "suffix")
		})
		word := rapid.SampledFrom([]string{".", "out", "GET", "/y", "api", "im", "+send", "messages", "create"})
		for range rapid.IntRange(0, 3).Draw(t, "flags") {
			at := rapid.IntRange(0, len(args)).Draw(t, "at")
			args = slices.Insert(args, at, flag.Draw(t, "flag"))
			if rapid.Bool().Draw(t, "value") { // its value, or a word displaced by the command lookup
				args = slices.Insert(args, rapid.IntRange(at+1, len(args)).Draw(t, "valueAt"), word.Draw(t, "word"))
			}
		}

		want, values, split, runs := cobraRun(args)
		if !runs {
			return // lark-cli stops with a usage error, so no route is reached
		}
		words, flags, unknown, unresolved := SplitCLIArgs(args, clusterSwitches, clusterValues)
		if unresolved {
			if !split && want[len(want)-1] != "create" {
				t.Fatalf("%q runs %q but was refused", args, want)
			}
			return
		}
		if unknown || !slices.Equal(words, want) {
			t.Fatalf("%q runs %q, gate read %q (unknown=%v)", args, want, words, unknown)
		}
		got := map[string]string{}
		for i := 0; i < len(flags); i++ {
			key, val, inline := strings.Cut(flags[i], "=")
			switch {
			case len(key) != 2 && !strings.HasPrefix(key, "--"):
				t.Fatalf("%q: cluster %q left in the flags", args, flags[i])
			case !inline && clusterSwitches[key]:
				val = "true"
			case !inline:
				i++
				val = flags[i]
			}
			got[key] = val
		}
		if !maps.Equal(got, values) {
			t.Fatalf("%q: flags are %q, gate read %q", args, values, got)
		}
	})
}
