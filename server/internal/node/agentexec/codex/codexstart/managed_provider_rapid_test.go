package codexstart

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/pelletier/go-toml/v2"
	"pgregory.net/rapid"
)

type providerArgKind uint8

const (
	providerArgUnrelated providerArgKind = iota
	providerArgOther
	providerArgDotted
	providerArgWebsockets
	providerArgCompaction
	providerArgProfile
	providerArgQuotedTable
	providerArgExplicitTable
)

type providerArgCase struct {
	args, normalized []string
	kind             providerArgKind
	chosen           bool
	explicit         bool
	managed          bool
	websockets       bool
	compaction       bool
}

type providerArgsCase struct {
	original, normalized []string
	options              []providerArgCase
	separator, suffix    []string
}

func drawProviderArgs(rt *rapid.T, allowChosen, forceSeparator bool) providerArgsCase {
	var generated providerArgsCase
	count := rapid.IntRange(0, 7).Draw(rt, "option count")
	for i := range count {
		kind := providerArgKind(rapid.IntRange(0, 7).Draw(rt, "option kind"))
		if !allowChosen && (kind == providerArgOther || kind == providerArgProfile || kind == providerArgExplicitTable) {
			kind = providerArgDotted
		}
		option := providerArgCase{kind: kind}
		switch kind {
		case providerArgUnrelated:
			option.args = []string{rapid.SampledFrom([]string{"--json", "--no-alt-screen", "--sandbox=workspace-write", "-mtest-model"}).Draw(rt, "unrelated")}
		case providerArgProfile:
			option.args = []string{rapid.SampledFrom([]string{"--oss", "-p", "--profile"}).Draw(rt, "profile flag")}
			if option.args[0] == "-p" || option.args[0] == "--profile" {
				option.args = append(option.args, "work")
			}
			option.chosen, option.explicit = true, true
		default:
			quoted := rapid.SampledFrom([]string{`"persona-launcher"`, `'persona-launcher'`}).Draw(rt, "provider id")
			key := providerKey + ".field"
			switch kind {
			case providerArgOther:
				key = rapid.SampledFrom([]string{"model_provider", "profile", "model_providers"}).Draw(rt, "explicit key")
				option.chosen, option.explicit = true, true
			case providerArgWebsockets:
				key = providerKey + ".supports_websockets"
				option.managed, option.websockets = true, true
			case providerArgCompaction:
				key = rapid.SampledFrom([]string{providerKey + ".capabilities", providerKey + ".capabilities.remote_compaction"}).Draw(rt, "compaction key")
				option.managed, option.compaction = true, true
			case providerArgQuotedTable:
				key = "model_providers." + quoted
			case providerArgExplicitTable:
				key = providerKey
				option.chosen = true
			default:
				key = providerKey + ".field"
				option.managed = true
			}
			if rapid.Bool().Draw(rt, "quoted dotted key") {
				switch kind {
				case providerArgDotted, providerArgWebsockets:
					key = strings.Replace(key, providerKey, "model_providers."+quoted, 1)
				case providerArgCompaction:
					key = strings.Replace(key, providerKey, "model_providers."+quoted, 1)
				}
			}
			key += rapid.SampledFrom([]string{"", " "}).Draw(rt, "key space")
			value := rapid.SampledFrom([]string{"true", `"value"`}).Draw(rt, "config value")
			args := providerConfigArgs(rapid.IntRange(0, 4).Draw(rt, "config spelling"), key, value)
			option.args = args
			option.normalized = slices.Clone(args)
			for _, quote := range []string{`"persona-launcher"`, `'persona-launcher'`} {
				quotedPrefix := "model_providers." + quote + "."
				if strings.HasPrefix(strings.TrimSpace(key), quotedPrefix) {
					for j, arg := range option.normalized {
						option.normalized[j] = strings.Replace(arg, quotedPrefix, providerKey+".", 1)
					}
					break
				}
			}
			_ = i
		}
		generated.options = append(generated.options, option)
		generated.original = append(generated.original, option.args...)
		generated.normalized = append(generated.normalized, option.normalizedOrArgs()...)
	}
	if forceSeparator || rapid.Bool().Draw(rt, "separator") {
		generated.separator = []string{"--"}
		generated.suffix = rapid.SliceOfN(rapid.SampledFrom([]string{
			"prompt", "--config=model_provider=prompt", "-c", providerKey + ".mark_after_separator=true", "--", "-p", "tail",
		}), 0, 5).Draw(rt, "suffix")
		tail := append(slices.Clone(generated.separator), generated.suffix...)
		generated.original = append(generated.original, tail...)
		generated.normalized = append(generated.normalized, tail...)
	}
	return generated
}

func providerConfigArgs(form int, key, value string) []string {
	assignment := key + "=" + value
	switch form {
	case 0:
		return []string{"-c", assignment}
	case 1:
		return []string{"-c=" + assignment}
	case 2:
		return []string{"-c" + assignment}
	case 3:
		return []string{"--config", assignment}
	default:
		return []string{"--config=" + assignment}
	}
}

func (c providerArgCase) normalizedOrArgs() []string {
	if c.normalized != nil {
		return c.normalized
	}
	return c.args
}

func providerExpected(cases []providerArgCase) (chosen, explicit, websockets, compaction bool) {
	for _, c := range cases {
		chosen = chosen || c.chosen
		explicit = explicit || c.explicit
		websockets = websockets || c.websockets
		compaction = compaction || c.compaction
	}
	return chosen, explicit, websockets, compaction
}

func TestRapidScanProviderOverrides(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		c := drawProviderArgs(rt, true, false)
		chosen, _, websockets, compaction := providerExpected(c.options)
		original := slices.Clone(c.original)

		raw := slices.Clone(c.original)
		rawFlags := scanProviderOverrides(raw, false)
		if !slices.Equal(raw, original) {
			rt.Fatalf("scan without normalization mutated args: got %q, want %q", raw, original)
		}
		if rawFlags.chosen != chosen || rawFlags.websockets != websockets || rawFlags.compaction != compaction {
			rt.Fatalf("raw flags = %+v, chosen=%v websockets=%v compaction=%v", rawFlags, chosen, websockets, compaction)
		}

		got := slices.Clone(c.original)
		flags := scanProviderOverrides(got, true)
		if !slices.Equal(got, c.normalized) {
			rt.Fatalf("normalized args = %q, want %q", got, c.normalized)
		}
		if flags.chosen != chosen || flags.websockets != websockets || flags.compaction != compaction {
			rt.Fatalf("normalized flags = %+v, chosen=%v websockets=%v compaction=%v", flags, chosen, websockets, compaction)
		}
	})
}

func TestRapidManagedProviderArgs(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		c := drawProviderArgs(rt, true, false)
		chosen, explicit, websockets, compactionOverride := providerExpected(c.options)
		base := rapid.SampledFrom([]string{"", "https://gateway.example", "https://gateway.example/", "https://gateway.example/v1", "https://gateway.example/api/v1/"}).Draw(rt, "base URL")
		var env []string
		if base != "" {
			env = []string{"OPENAI_BASE_URL=" + base, "OPENAI_API_KEY=test"}
		}
		options := proto.CodexProviderOptions{
			SupportsWebsockets: proto.BoolOf(rapid.Bool().Draw(rt, "websockets option")),
			RemoteCompaction:   rapid.SampledFrom([]proto.CodexRemoteCompaction{"", proto.CodexCompactionV2, proto.CodexCompactionUnsupported}).Draw(rt, "compaction option"),
		}
		before := slices.Clone(c.original)
		got := ManagedProviderArgs(c.original, env, "", options)
		if !slices.Equal(c.original, before) {
			rt.Fatalf("ManagedProviderArgs mutated args: got %q, want %q", c.original, before)
		}
		if explicit && len(got) != 0 {
			rt.Fatalf("explicit provider/profile generated a table: args=%q got=%q", c.original, got)
		}
		if base == "" || chosen {
			if len(got) != 0 {
				rt.Fatalf("base=%q chosen=%v generated %q", base, chosen, got)
			}
			return
		}
		if len(got) != 4 || !strings.HasPrefix(got[3], providerKey+"={") {
			rt.Fatalf("generated provider = %q", got)
		}
		var decoded map[string]any
		if err := toml.Unmarshal([]byte(got[3]), &decoded); err != nil {
			rt.Fatalf("decode %q: %v", got[3], err)
		}
		table := decoded["model_providers"].(map[string]any)["persona-launcher"].(map[string]any)
		if table["base_url"] != proto.CanonicalProtocolURL(base, "responses") {
			rt.Fatalf("base=%q table base_url=%q, want %q", base, table["base_url"], proto.CanonicalProtocolURL(base, "responses"))
		}
		_, hasWebsockets := table["supports_websockets"]
		if websockets {
			if hasWebsockets {
				rt.Fatalf("websocket subkey did not suppress table field: args=%q table=%q", c.original, got[3])
			}
		} else if hasWebsockets != (options.SupportsWebsockets != proto.BoolUnset) {
			rt.Fatalf("websocket field presence with args=%q table=%q", c.original, got[3])
		}
		_, hasCapabilities := table["capabilities"]
		if compactionOverride {
			if hasCapabilities {
				rt.Fatalf("compaction subkey did not suppress table field: args=%q table=%q", c.original, got[3])
			}
		} else if hasCapabilities != (options.RemoteCompaction != "") {
			rt.Fatalf("compaction field presence with args=%q table=%q", c.original, got[3])
		}
	})
}

func TestRapidProviderArgsCanonicalBaseURL(t *testing.T) {
	schemes := []string{"http", "https", "HTTPS"}
	hosts := []string{"gateway.example", "Gateway.Example", "127.0.0.1:9", "user:pass@gateway.example"}
	paths := []string{"", "/", "/v1", "/v1/", "/api/v1", "/v1beta", "/v1/responses", "/v1/responses/"}
	queries := []string{"", "?api-version=1", "?next=https://other.example/"}
	fragments := []string{"", "#frag"}
	rapid.Check(t, func(rt *rapid.T) {
		var base string
		if rapid.Bool().Draw(rt, "arbitrary") {
			base = rapid.String().Draw(rt, "raw base URL")
		} else {
			base = rapid.SampledFrom(schemes).Draw(rt, "scheme") + "://" +
				rapid.SampledFrom(hosts).Draw(rt, "host") +
				rapid.SampledFrom(paths).Draw(rt, "path") +
				rapid.SampledFrom(queries).Draw(rt, "query") +
				rapid.SampledFrom(fragments).Draw(rt, "fragment")
		}
		args := ProviderArgs(base, true, "", nil, proto.CodexProviderOptions{})
		var decoded map[string]any
		if err := toml.Unmarshal([]byte(args[3]), &decoded); err != nil {
			rt.Fatalf("decode %q for base %q: %v", args[3], base, err)
		}
		table := decoded["model_providers"].(map[string]any)["persona-launcher"].(map[string]any)
		got, ok := table["base_url"].(string)
		if !ok {
			rt.Fatalf("base %q: table base_url missing in %q", base, args[3])
		}
		want := proto.CanonicalProtocolURL(base, "responses")
		if got != want {
			rt.Fatalf("base %q: table base_url=%q, want %q", base, got, want)
		}
		if again := proto.CanonicalProtocolURL(got, "responses"); again != got {
			rt.Fatalf("base %q: canonical base_url not idempotent: %q -> %q", base, got, again)
		}
		repeat := ProviderArgs(got, true, "", nil, proto.CodexProviderOptions{})
		var decodedAgain map[string]any
		if err := toml.Unmarshal([]byte(repeat[3]), &decodedAgain); err != nil {
			rt.Fatalf("decode repeat %q: %v", repeat[3], err)
		}
		if againBase := decodedAgain["model_providers"].(map[string]any)["persona-launcher"].(map[string]any)["base_url"]; againBase != got {
			rt.Fatalf("base %q: ProviderArgs not idempotent: %q -> %q", base, got, againBase)
		}
		if base != "" {
			env := []string{"OPENAI_BASE_URL=" + base, "OPENAI_API_KEY=test"}
			if managed := ManagedProviderArgs(nil, env, "", proto.CodexProviderOptions{}); !slices.Equal(managed, args) {
				rt.Fatalf("base %q: ManagedProviderArgs=%q, want ProviderArgs=%q", base, managed, args)
			}
		}
	})
}

func TestRapidBuildManagedProviderArgvOrdering(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		env := []string{"OPENAI_BASE_URL=https://gateway.example/v1"}
		options := proto.CodexProviderOptions{
			SupportsWebsockets: proto.BoolOf(rapid.Bool().Draw(rt, "websockets option")),
			RemoteCompaction:   rapid.SampledFrom([]proto.CodexRemoteCompaction{"", proto.CodexCompactionV2, proto.CodexCompactionUnsupported}).Draw(rt, "compaction option"),
		}
		launcher := drawProviderArgs(rt, false, true)
		caller := drawProviderArgs(rt, false, false)
		launcherBefore, callerBefore := slices.Clone(launcher.original), slices.Clone(caller.original)
		got := BuildManagedLaunchArgv("codex", caller.original, launcher.original, options, "", env, "", nil)
		if !slices.Equal(launcher.original, launcherBefore) || !slices.Equal(caller.original, callerBefore) {
			rt.Fatalf("BuildManagedLaunchArgv mutated launcher=%q caller=%q", launcher.original, caller.original)
		}

		firstSeparator := slices.Index(got, "--")
		table := -1
		for i, arg := range got[:firstSeparator] {
			if strings.HasPrefix(arg, providerKey+"={") {
				table = i
				break
			}
		}
		if table < 3 || got[table-3] != "-c" || got[table-2] != `model_provider="persona-launcher"` || got[table-1] != "-c" {
			rt.Fatalf("generated provider table missing from %q", got)
		}
		withoutProvider := slices.Concat(got[:table-3], got[table+1:])
		expected := []string{"codex"}
		for _, c := range launcher.options {
			expected = append(expected, c.normalizedOrArgs()...)
		}
		for _, c := range caller.options {
			expected = append(expected, c.normalizedOrArgs()...)
		}
		expected = append(expected, "--")
		expected = append(expected, launcher.suffix...)
		if len(caller.separator) > 0 {
			expected = append(expected, caller.suffix...)
		}
		if !slices.Equal(withoutProvider, expected) {
			rt.Fatalf("argv without provider = %q, want %q; full argv=%q", withoutProvider, expected, got)
		}

		cursor := table + 1
		optionEnd := slices.Index(got, "--")
		seenCaller := false
		for _, group := range []struct {
			options []providerArgCase
			caller  bool
		}{{launcher.options, false}, {caller.options, true}} {
			for _, c := range group.options {
				if !c.managed {
					continue
				}
				at := findProviderSegment(got[cursor:optionEnd], c.normalizedOrArgs())
				if at < 0 {
					rt.Fatalf("managed override %q missing after table or out of order in %q", c.normalizedOrArgs(), got)
				}
				if group.caller {
					seenCaller = true
				} else if seenCaller {
					rt.Fatalf("launcher override followed caller override in %q", got)
				}
				cursor += at + len(c.normalizedOrArgs())
			}
		}
	})
}

func findProviderSegment(args, want []string) int {
	if len(want) == 0 {
		return 0
	}
	for i := 0; i+len(want) <= len(args); i++ {
		if slices.Equal(args[i:i+len(want)], want) {
			return i
		}
	}
	return -1
}
