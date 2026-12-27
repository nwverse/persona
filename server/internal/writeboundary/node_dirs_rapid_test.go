//go:build darwin || linux

package writeboundary

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// TestRapidKnownAgyDirsAndEngineRoots checks home expansion, cleaning, absolute filtering and
// deduplication for Antigravity state directories.
func TestRapidKnownAgyDirsAndEngineRoots(t *testing.T) {
	base := rapidCanonicalTempDir(t)
	home := filepath.Join(base, "home")
	rapidMustMkdirAll(t, home)
	hits := map[string]int{}
	required := []string{
		"case:abs", "case:home-relative", "case:relative", "case:whitespace",
		"case:empty", "case:messy", "case:default-dup", "filtered", "deduped",
		"cleaned", "home-empty", "input-empty", "engine-nil", "engine-empty-dir", "engine-multi",
	}
	rapid.Check(t, func(t *rapid.T) {
		seg := rapid.StringMatching(`[a-z0-9_-]{1,8}`).Draw(t, "seg")
		defaultDir := filepath.Join(home, ".gemini", "antigravity-cli")
		cases := []struct {
			name  string
			input string
		}{
			{"abs", "/work/" + seg},
			{"home-relative", "~/custom-" + seg},
			{"relative", "relative/" + seg},
			{"whitespace", "  /work/  " + seg + "  "},
			{"empty", ""},
			{"messy", "/work/" + seg + "/./sub/.."},
			{"default-dup", defaultDir},
		}
		oracle := func(input string) []string {
			var out []string
			add := func(p string) {
				p = rapidOracleExpandHome(home, strings.TrimSpace(p))
				if p == "" || !filepath.IsAbs(p) {
					return
				}
				p = filepath.Clean(p)
				if !slices.Contains(out, p) {
					out = append(out, p)
				}
			}
			add(input)
			add(defaultDir)
			return out
		}
		for _, tc := range cases {
			hits["case:"+tc.name]++
			want := oracle(tc.input)
			got := KnownAgyDirs(tc.input, home)
			if !slices.Equal(got, want) {
				t.Fatalf("%s KnownAgyDirs(%q) = %v, want %v", tc.name, tc.input, got, want)
			}
			if again := KnownAgyDirs(tc.input, home); !slices.Equal(got, again) {
				t.Fatalf("%s KnownAgyDirs not deterministic: %v vs %v", tc.name, got, again)
			}
			if (tc.name == "relative" || tc.name == "empty") && slices.Equal(got, []string{defaultDir}) {
				hits["filtered"]++
			}
			if tc.name == "default-dup" && len(got) == 1 {
				hits["deduped"]++
			}
			if tc.name == "messy" && len(got) == 2 && got[0] == "/work/"+seg {
				hits["cleaned"]++
			}
		}
		if got := KnownAgyDirs("/work/"+seg, ""); !slices.Equal(got, []string{"/work/" + seg}) {
			t.Fatalf("KnownAgyDirs with empty home = %v", got)
		}
		hits["home-empty"]++
		if got := KnownAgyDirs("", home); !slices.Equal(got, []string{defaultDir}) {
			t.Fatalf("KnownAgyDirs empty input = %v, want [%s]", got, defaultDir)
		}
		hits["input-empty"]++

		if got := AgyEngineRoots(nil); len(got) != 0 {
			t.Fatalf("AgyEngineRoots(nil) = %v", got)
		}
		hits["engine-nil"]++
		if got := AgyEngineRoots([]string{""}); !slices.Equal(got, []string{"brain", "conversations", "logs", "tmp"}) {
			t.Fatalf("AgyEngineRoots([\"\"]) = %v", got)
		}
		hits["engine-empty-dir"]++
		dirs := []string{"/a/" + seg, "/b/" + rapid.StringMatching(`[a-z]{1,4}`).Draw(t, "other")}
		var wantEngine []string
		for _, dir := range dirs {
			for _, name := range []string{"brain", "conversations", "logs", "tmp"} {
				wantEngine = append(wantEngine, filepath.Join(dir, name))
			}
		}
		gotEngine := AgyEngineRoots(dirs)
		if !slices.Equal(gotEngine, wantEngine) {
			t.Fatalf("AgyEngineRoots(%v) = %v, want %v", dirs, gotEngine, wantEngine)
		}
		if again := AgyEngineRoots(dirs); !slices.Equal(gotEngine, again) {
			t.Fatalf("AgyEngineRoots not deterministic")
		}
		hits["engine-multi"]++
	})
	rapidRequireBranchHits(t, hits, required)
}

// TestRapidAgyChannelExtraDirsAndFixedRoots checks channel config-dir trimming and the fixed
// Claude/Codex sandbox root lists and Codex workspace policy.
func TestRapidAgyChannelExtraDirsAndFixedRoots(t *testing.T) {
	hits := map[string]int{}
	required := []string{
		"env:nil", "env:absent", "env:empty", "env:blank", "env:value", "env:other",
		"claude", "codex-empty", "codex-nonempty", "policy-nil", "policy-roots",
	}
	rapid.Check(t, func(t *rapid.T) {
		envCases := []struct {
			name string
			env  map[string]string
			want []string
		}{
			{"nil", nil, nil},
			{"absent", map[string]string{"HOME": "/x"}, nil},
			{"empty", map[string]string{"ANTIGRAVITY_CLI_CONFIG_DIR": ""}, nil},
			{"blank", map[string]string{"ANTIGRAVITY_CLI_CONFIG_DIR": "   \t "}, nil},
			{"value", map[string]string{"ANTIGRAVITY_CLI_CONFIG_DIR": "  /path with space/agy  "}, []string{"/path with space/agy"}},
			{"other", map[string]string{"OTHER": "/x"}, nil},
		}
		for _, tc := range envCases {
			hits["env:"+tc.name]++
			got := AgyChannelExtraDirs(tc.env)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("AgyChannelExtraDirs(%s) = %v, want %v", tc.name, got, tc.want)
			}
			if again := AgyChannelExtraDirs(tc.env); !slices.Equal(got, again) {
				t.Fatalf("AgyChannelExtraDirs(%s) not deterministic", tc.name)
			}
		}

		seg := rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(t, "seg")
		token := rapid.SampledFrom(rapidDangerTokens).Draw(t, "token")
		config := "/tmp/claude-" + seg + "-" + token
		memoryKey := "mem-" + seg
		wantClaude := []string{filepath.Join(config, "projects", memoryKey)}
		for _, name := range []string{"debug", "session-env", "shell-snapshots", "todos", "tasks", "plans", "telemetry"} {
			wantClaude = append(wantClaude, filepath.Join(config, name))
		}
		gotClaude := ClaudeSandboxRoots(config, memoryKey)
		if !slices.Equal(gotClaude, wantClaude) {
			t.Fatalf("ClaudeSandboxRoots = %v, want %v", gotClaude, wantClaude)
		}
		if again := ClaudeSandboxRoots(config, memoryKey); !slices.Equal(gotClaude, again) {
			t.Fatalf("ClaudeSandboxRoots not deterministic")
		}
		hits["claude"]++

		if got := CodexSandboxRoots(""); got != nil {
			t.Fatalf("CodexSandboxRoots(\"\") = %v, want nil", got)
		}
		hits["codex-empty"]++
		codexHome := "/tmp/codex-" + seg + "-" + token
		var wantCodex []string
		for _, name := range []string{"sessions", "archived_sessions", "logs", "log", "tmp", "shell_snapshots", "memories", "sqlite"} {
			wantCodex = append(wantCodex, filepath.Join(codexHome, name))
		}
		gotCodex := CodexSandboxRoots(codexHome)
		if !slices.Equal(gotCodex, wantCodex) {
			t.Fatalf("CodexSandboxRoots = %v, want %v", gotCodex, wantCodex)
		}
		if again := CodexSandboxRoots(codexHome); !slices.Equal(gotCodex, again) {
			t.Fatalf("CodexSandboxRoots not deterministic")
		}
		hits["codex-nonempty"]++

		if got := CodexBoundaryPolicy(nil); !reflect.DeepEqual(got, map[string]any{
			"type": "workspaceWrite", "writableRoots": []string(nil), "networkAccess": true,
			"excludeTmpdirEnvVar": true, "excludeSlashTmp": true,
		}) {
			t.Fatalf("CodexBoundaryPolicy(nil) = %#v", got)
		}
		hits["policy-nil"]++
		roots := []string{filepath.Join(config, "one"), filepath.Join(config, "two")}
		gotPolicy := CodexBoundaryPolicy(roots)
		if gotPolicy["type"] != "workspaceWrite" || gotPolicy["networkAccess"] != true ||
			gotPolicy["excludeTmpdirEnvVar"] != true || gotPolicy["excludeSlashTmp"] != true ||
			!reflect.DeepEqual(gotPolicy["writableRoots"], roots) || len(gotPolicy) != 5 {
			t.Fatalf("CodexBoundaryPolicy = %#v", gotPolicy)
		}
		if again := CodexBoundaryPolicy(roots); !reflect.DeepEqual(gotPolicy, again) {
			t.Fatalf("CodexBoundaryPolicy not deterministic")
		}
		hits["policy-roots"]++
	})
	rapidRequireBranchHits(t, hits, required)
}

func rapidOracleGuardConfigPaths(codexHomeEnv, cwd, home string) []string {
	codexHome := rapidOracleExpandHome(home, codexHomeEnv)
	if codexHome == "" {
		codexHome = filepath.Join(home, ".codex")
	}
	paths := []string{filepath.Join(codexHome, "config.toml")}
	var project []string
	for dir := cwd; dir != ""; dir = filepath.Dir(dir) {
		file := filepath.Join(dir, ".codex", "config.toml")
		if file != paths[0] {
			project = append(project, file)
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	for i := len(project) - 1; i >= 0; i-- {
		paths = append(paths, project[i])
	}
	return paths
}

// TestRapidCodexGuardConfigPaths checks ordering, uniqueness and home-dedup of Codex guard
// config paths from user home down to cwd.
func TestRapidCodexGuardConfigPaths(t *testing.T) {
	base := rapidCanonicalTempDir(t)
	home := filepath.Join(base, "home")
	rapidMustMkdirAll(t, home)
	hits := map[string]int{}
	required := []string{"env:default", "env:home-relative", "env:abs", "cwd:repo", "cwd:under-home", "dedupe-skip", "outside-home", "unique"}
	rapid.Check(t, func(t *rapid.T) {
		seg := rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(t, "seg")
		envCases := []struct {
			name  string
			input string
		}{
			{"default", ""},
			{"home-relative", "~/custom-" + seg},
			{"abs", filepath.Join(base, "custom-codex-"+seg)},
		}
		cwdCases := []struct {
			name string
			cwd  string
		}{
			{"repo", filepath.Join(base, "repo-"+seg, "sub", "deep")},
			{"under-home", filepath.Join(home, "proj-"+seg, "sub")},
		}
		for _, envCase := range envCases {
			hits["env:"+envCase.name]++
			for _, cwdCase := range cwdCases {
				hits["cwd:"+cwdCase.name]++
				got := CodexGuardConfigPaths(envCase.input, cwdCase.cwd, home)
				want := rapidOracleGuardConfigPaths(envCase.input, cwdCase.cwd, home)
				if !slices.Equal(got, want) {
					t.Fatalf("CodexGuardConfigPaths(%q, %q) = %v, want %v", envCase.input, cwdCase.cwd, got, want)
				}
				if again := CodexGuardConfigPaths(envCase.input, cwdCase.cwd, home); !slices.Equal(got, again) {
					t.Fatalf("CodexGuardConfigPaths not deterministic: %v vs %v", got, again)
				}
				if len(got) == 0 || got[len(got)-1] != filepath.Join(cwdCase.cwd, ".codex", "config.toml") {
					t.Fatalf("last guard path = %v", got)
				}
				seen := map[string]bool{}
				for _, path := range got {
					if seen[path] {
						t.Fatalf("duplicate guard path %q in %v", path, got)
					}
					seen[path] = true
				}
				hits["unique"]++
				if envCase.name == "default" && cwdCase.name == "under-home" {
					for _, path := range got {
						if path == filepath.Join(home, ".codex", "config.toml") {
							hits["dedupe-skip"]++
						}
					}
				} else if cwdCase.name == "repo" {
					hits["outside-home"]++
				}
			}
		}
	})
	rapidRequireBranchHits(t, hits, required)
}

// TestRapidCodexSymlinkLinkChecksAndBoundaryRoots checks sensitive dot-directory symlink
// detection and ValidateCodexBoundaryRoots containment and fail-closed cases on real directories.
func TestRapidCodexSymlinkLinkChecksAndBoundaryRoots(t *testing.T) {
	base := rapidCanonicalTempDir(t)
	home := filepath.Join(base, "home")
	rapidMustMkdirAll(t, home)
	target := filepath.Join(base, "target")
	rapidMustMkdirAll(t, target)
	names := []string{".aws", ".codex", ".agents", ".git"}

	type rootCase struct {
		name         string
		dir          string
		firstSymlink string
	}
	makeRoot := func(name string, symlinks []string, dirs []string, files []string) rootCase {
		dir := filepath.Join(base, "links-"+name)
		rapidMustMkdirAll(t, dir)
		for _, n := range dirs {
			rapidMustMkdirAll(t, filepath.Join(dir, n))
		}
		for _, n := range files {
			rapidMustWriteFile(t, filepath.Join(dir, n), "file")
		}
		for _, n := range symlinks {
			rapidMustSymlink(t, target, filepath.Join(dir, n))
		}
		first := ""
		for _, n := range names {
			if slices.Contains(symlinks, n) {
				first = n
				break
			}
		}
		return rootCase{name: name, dir: dir, firstSymlink: first}
	}
	linkRoots := []rootCase{
		makeRoot("absent", nil, nil, nil),
		makeRoot("dirs", nil, names, nil),
		makeRoot("files", nil, nil, names),
		makeRoot("links", names, nil, nil),
		makeRoot("mixed", []string{".aws"}, []string{".codex"}, []string{".agents"}),
		makeRoot("codex-only", []string{".codex"}, nil, nil),
	}

	hits := map[string]int{}
	var required []string
	for _, rc := range linkRoots {
		required = append(required, "linkroot:"+rc.name)
	}
	for _, name := range []string{
		"cb-nil", "cb-error", "no-link", "single-link", "multi-root",
		"validate:inside-sub", "validate:root-itself", "validate:alias-root", "validate:cwd-symlink",
		"validate:sibling-prefix", "validate:outside", "validate:missing-cwd", "validate:no-roots",
		"validate:filtered-roots", "validate:dot-symlink", "validate:ok", "validate:err",
	} {
		required = append(required, name)
	}

	rootDir := filepath.Join(base, "root")
	root2 := filepath.Join(base, "root2")
	outside := filepath.Join(base, "outside")
	rootBad := filepath.Join(base, "rootBad")
	for _, dir := range []string{filepath.Join(rootDir, "sub"), filepath.Join(root2, "sub"), outside, rootBad} {
		rapidMustMkdirAll(t, dir)
	}
	file := filepath.Join(base, "file")
	rapidMustWriteFile(t, file, "file")
	loopName := "loop-validate"
	loopPath := filepath.Join(base, loopName)
	rapidMustSymlink(t, loopName, loopPath)
	aliasRoot := filepath.Join(base, "aliasRoot")
	rapidMustSymlink(t, rootDir, aliasRoot)
	cwdLink := filepath.Join(base, "cwdLink")
	rapidMustSymlink(t, filepath.Join(rootDir, "sub"), cwdLink)
	rapidMustSymlink(t, outside, filepath.Join(rootBad, ".aws"))

	validateCases := []struct {
		name     string
		roots    []string
		cwd      string
		wantOK   bool
		wantName string
	}{
		{"inside-sub", []string{rootDir}, filepath.Join(rootDir, "sub"), true, ""},
		{"root-itself", []string{rootDir}, rootDir, true, ""},
		{"alias-root", []string{aliasRoot}, filepath.Join(rootDir, "sub"), true, ""},
		{"cwd-symlink", []string{rootDir}, cwdLink, true, ""},
		{"sibling-prefix", []string{rootDir}, filepath.Join(root2, "sub"), false, ""},
		{"outside", []string{rootDir}, outside, false, ""},
		{"missing-cwd", []string{rootDir}, filepath.Join(base, "missing"), false, ""},
		{"no-roots", nil, filepath.Join(rootDir, "sub"), false, ""},
		{"filtered-roots", []string{file, loopPath, "/", rootDir}, filepath.Join(rootDir, "sub"), true, ""},
		{"dot-symlink", []string{rootBad}, rootBad, false, ".aws"},
	}

	rapid.Check(t, func(t *rapid.T) {
		for _, rc := range linkRoots {
			hits["linkroot:"+rc.name]++
			for _, cbErr := range []bool{false, true} {
				sentinel := errors.New("symlink callback stop")
				var calls []string
				err := CheckCodexSandboxRootLinks([]string{rc.dir}, func(name string) error {
					calls = append(calls, name)
					if cbErr {
						return sentinel
					}
					return nil
				})
				if cbErr {
					hits["cb-error"]++
				} else {
					hits["cb-nil"]++
				}
				if rc.firstSymlink == "" {
					hits["no-link"]++
					if err != nil || len(calls) != 0 {
						t.Fatalf("%s: expected no symlink, got err=%v calls=%v", rc.name, err, calls)
					}
					continue
				}
				hits["single-link"]++
				if len(calls) != 1 || calls[0] != rc.firstSymlink {
					t.Fatalf("%s: calls = %v, want [%s]", rc.name, calls, rc.firstSymlink)
				}
				if cbErr && !errors.Is(err, sentinel) {
					t.Fatalf("%s: err = %v, want sentinel", rc.name, err)
				}
				if !cbErr && err != nil {
					t.Fatalf("%s: err = %v, want nil", rc.name, err)
				}
			}
		}
		// Multiple roots: the first root without symlinks is skipped and the later link is reported.
		var calls []string
		err := CheckCodexSandboxRootLinks([]string{filepath.Join(base, "links-absent"), filepath.Join(base, "links-codex-only")}, func(name string) error {
			calls = append(calls, name)
			return nil
		})
		if err != nil || !slices.Equal(calls, []string{".codex"}) {
			t.Fatalf("multi-root link check: err=%v calls=%v", err, calls)
		}
		hits["multi-root"]++

		for _, tc := range validateCases {
			hits["validate:"+tc.name]++
			var gotNames []string
			sentinel := errors.New("dot symlink rejected")
			gotRoots, err := ValidateCodexBoundaryRoots(home, tc.cwd, tc.roots, func(name string) error {
				gotNames = append(gotNames, name)
				return sentinel
			})
			if tc.wantOK {
				hits["validate:ok"]++
				wantRoots := rapidOracleCanonicalRoots(home, tc.roots)
				if err != nil || len(gotNames) != 0 || !slices.Equal(gotRoots, wantRoots) {
					t.Fatalf("%s: roots=%v err=%v names=%v wantRoots=%v", tc.name, gotRoots, err, gotNames, wantRoots)
				}
				continue
			}
			hits["validate:err"]++
			if err == nil {
				t.Fatalf("%s: expected error, got roots %v", tc.name, gotRoots)
			}
			if tc.wantName != "" {
				if !errors.Is(err, sentinel) || !slices.Equal(gotNames, []string{tc.wantName}) {
					t.Fatalf("%s: err=%v names=%v want callback %s", tc.name, err, gotNames, tc.wantName)
				}
			} else if len(gotNames) != 0 {
				t.Fatalf("%s: unexpected callback names %v", tc.name, gotNames)
			}
		}
	})
	rapidRequireBranchHits(t, hits, required)
}

func rapidTestTOMLScalar(raw string) (any, bool) {
	if len(raw) < 2 {
		return nil, false
	}
	q := raw[0]
	if raw[len(raw)-1] != q || (q != '"' && q != '\'') {
		return nil, false
	}
	body := raw[1 : len(raw)-1]
	if q == '\'' {
		if strings.ContainsRune(body, '\'') {
			return nil, false
		}
		return body, true
	}
	var b strings.Builder
	for i := 0; i < len(body); i++ {
		c := body[i]
		if c == '"' {
			return nil, false
		}
		if c == '\\' {
			if i+1 >= len(body) {
				return nil, false
			}
			switch body[i+1] {
			case '\\':
				b.WriteByte('\\')
			case '"':
				b.WriteByte('"')
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			default:
				return nil, false
			}
			i++
			continue
		}
		b.WriteByte(c)
	}
	return b.String(), true
}

func rapidTOMLBasic(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\', '"':
			b.WriteByte('\\')
			b.WriteByte(s[i])
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		default:
			b.WriteByte(s[i])
		}
	}
	b.WriteByte('"')
	return b.String()
}

func rapidTOMLScalarFor(s string, literal bool) string {
	if literal && !strings.ContainsRune(s, '\'') {
		return "'" + s + "'"
	}
	return rapidTOMLBasic(s)
}

func rapidTOMLArray(t *rapid.T, encoded []string, style string, trailing bool) string {
	comment := rapid.StringMatching(`[A-Za-z0-9 _-]{0,10}`).Draw(t, "comment")
	if len(encoded) == 0 {
		if style == "commented" {
			return "[ # " + comment + "\n ]"
		}
		return "[]"
	}
	var body string
	switch style {
	case "inline":
		body = "[ " + strings.Join(encoded, ", ") + " ]"
	case "multiline":
		body = "[\n  " + strings.Join(encoded, ",\n  ") + "\n]"
	default:
		body = "[\n  # " + comment + "\n  " + strings.Join(encoded, ",\n  # between\n  ") + "\n]"
	}
	if trailing {
		if style == "inline" {
			body = strings.TrimSuffix(body, " ]") + ", ]"
		} else {
			body = strings.TrimSuffix(body, "\n]") + ",\n  # trailing " + comment + "\n]"
		}
	}
	return body
}

// TestRapidTOMLPathArrayAndCodexConfigWritableRoots round-trips quoted paths with metacharacters
// through TOMLPathArray and CodexConfigWritableRoots across basic/literal scalars, comments,
// multiline arrays, trailing commas and malformed inputs.
func TestRapidTOMLPathArrayAndCodexConfigWritableRoots(t *testing.T) {
	hits := map[string]int{}
	var required []string
	for _, token := range rapidDangerTokens {
		required = append(required, "token-basic:"+token)
		if !strings.ContainsRune(token, '\'') {
			required = append(required, "token-literal:"+token)
		}
	}
	styles := []string{"inline", "multiline", "commented"}
	for _, style := range styles {
		required = append(required, "style:"+style, "trailing:"+style+":true", "trailing:"+style+":false")
	}
	for _, name := range []string{
		"empty-array", "empty-commented", "empty-list-items",
		"invalid:not-array", "invalid:unquoted", "invalid:unterminated-basic",
		"invalid:unterminated-literal", "invalid:missing-comma", "invalid:non-string-token",
		"invalid:bad-escape", "invalid:parse-scalar-false", "invalid:parse-scalar-nonstring",
		"config:section", "config:other-sections", "config:key-spaces", "config:multiline-array",
		"config:wrong-section", "config:key-outside", "config:wrong-key", "config:no-array",
		"config:nonstring-scalar", "config:duplicate-entries",
	} {
		required = append(required, name)
	}
	rapid.Check(t, func(t *rapid.T) {
		// Every token is round-tripped in basic form and, when representable, in literal form.
		for _, token := range rapidDangerTokens {
			path := "/work/" + token + "/end"
			hits["token-basic:"+token]++
			raw := "[ " + rapidTOMLBasic(path) + " ]"
			if got := TOMLPathArray(raw, rapidTestTOMLScalar); !slices.Equal(got, []string{path}) {
				t.Fatalf("basic token %q: TOMLPathArray(%s) = %v, want [%s]", token, raw, got, path)
			}
			if !strings.ContainsRune(token, '\'') {
				hits["token-literal:"+token]++
				litRaw := "['" + path + "']"
				if got := TOMLPathArray(litRaw, rapidTestTOMLScalar); !slices.Equal(got, []string{path}) {
					t.Fatalf("literal token %q: TOMLPathArray(%s) = %v, want [%s]", token, litRaw, got, path)
				}
			}
		}

		// Randomized arrays mixing basic and literal scalars, styles and trailing commas.
		seg := rapid.StringMatching(`[a-z0-9]{1,6}`).Draw(t, "seg")
		count := rapid.IntRange(1, 4).Draw(t, "count")
		paths := make([]string, 0, count)
		encoded := make([]string, 0, count)
		for i := 0; i < count; i++ {
			token := rapid.SampledFrom(rapidDangerTokens).Draw(t, "path_token")
			path := "/work/" + seg + "/" + token
			if i == 1 && rapid.Bool().Draw(t, "duplicate") {
				path = paths[0]
			}
			paths = append(paths, path)
			literal := rapid.Bool().Draw(t, "literal")
			encoded = append(encoded, rapidTOMLScalarFor(path, literal))
		}
		for _, style := range styles {
			hits["style:"+style]++
			for _, trailing := range []bool{false, true} {
				if trailing {
					hits["trailing:"+style+":true"]++
				} else {
					hits["trailing:"+style+":false"]++
				}
				raw := rapidTOMLArray(t, encoded, style, trailing)
				got := TOMLPathArray(raw, rapidTestTOMLScalar)
				if !slices.Equal(got, paths) {
					t.Fatalf("style=%s trailing=%v raw=%q: got %v, want %v", style, trailing, raw, got, paths)
				}
			}
		}

		if got := TOMLPathArray("[]", rapidTestTOMLScalar); got == nil || len(got) != 0 {
			t.Fatalf("empty array = %#v, want non-nil empty", got)
		}
		hits["empty-array"]++
		if got := TOMLPathArray("[ # comment\n ]", rapidTestTOMLScalar); got == nil || len(got) != 0 {
			t.Fatalf("commented empty array = %#v, want non-nil empty", got)
		}
		hits["empty-commented"]++
		if got := TOMLPathArray("", rapidTestTOMLScalar); got != nil {
			t.Fatalf("empty raw = %v, want nil", got)
		}
		hits["empty-list-items"]++

		invalid := []struct {
			name string
			raw  string
		}{
			{"not-array", "abc"},
			{"unquoted", "[abc]"},
			{"unterminated-basic", `["abc]`},
			{"unterminated-literal", `['abc]`},
			{"missing-comma", `["a" "b"]`},
			{"non-string-token", "[123]"},
			{"bad-escape", `["bad\q"]`},
		}
		for _, tc := range invalid {
			hits["invalid:"+tc.name]++
			if got := TOMLPathArray(tc.raw, rapidTestTOMLScalar); got != nil {
				t.Fatalf("%s: TOMLPathArray(%q) = %v, want nil", tc.name, tc.raw, got)
			}
		}
		hits["invalid:parse-scalar-false"]++
		if got := TOMLPathArray(`["ok"]`, func(string) (any, bool) { return nil, false }); got != nil {
			t.Fatalf("parseScalar false returned %v", got)
		}
		hits["invalid:parse-scalar-nonstring"]++
		if got := TOMLPathArray(`["ok"]`, func(string) (any, bool) { return 42, true }); got != nil {
			t.Fatalf("parseScalar nonstring returned %v", got)
		}

		// CodexConfigWritableRoots section gating and multiline continuation.
		array := rapidTOMLArray(t, encoded, "inline", false)
		if len(paths) > 1 {
			array = "[\n  " + strings.Join(encoded[:2], ",\n  ") + "\n]"
		}
		configCases := []struct {
			name    string
			body    string
			want    []string
			wantNil bool
		}{
			{"section", "[sandbox_workspace_write]\nwritable_roots = " + array + "\n", paths[:min(len(paths), 2)], false},
			{"other-sections", "[other]\nx = 1\n[sandbox_workspace_write]\nwritable_roots = " + array + "\n[after]\ny = 2\n", paths[:min(len(paths), 2)], false},
			{"key-spaces", "[sandbox_workspace_write]\n  writable_roots   =   " + array + "  \n", paths[:min(len(paths), 2)], false},
			{"multiline-array", "[sandbox_workspace_write]\nwritable_roots = " + array + "\n", paths[:min(len(paths), 2)], false},
			{"wrong-section", "[sandbox_workspace_write_extra]\nwritable_roots = " + array + "\n", nil, true},
			{"key-outside", "writable_roots = " + array + "\n[sandbox_workspace_write]\n", nil, true},
			{"wrong-key", "[sandbox_workspace_write]\nwritable_root = " + array + "\n", nil, true},
			{"no-array", "[sandbox_workspace_write]\nwritable_roots = nope\n", nil, true},
			{"nonstring-scalar", "[sandbox_workspace_write]\nwritable_roots = [123]\n", nil, true},
		}
		for _, tc := range configCases {
			hits["config:"+tc.name]++
			got := CodexConfigWritableRoots(tc.body, rapidTestTOMLScalar)
			if tc.wantNil {
				if got != nil {
					t.Fatalf("%s: CodexConfigWritableRoots = %v, want nil", tc.name, got)
				}
			} else if !slices.Equal(got, tc.want) {
				t.Fatalf("%s: CodexConfigWritableRoots = %v, want %v (body=%q)", tc.name, got, tc.want, tc.body)
			}
		}
		dupPath := paths[0]
		dupBody := "[sandbox_workspace_write]\nwritable_roots = [ " + rapidTOMLBasic(dupPath) + ", " + rapidTOMLScalarFor(dupPath, false) + " ]\n"
		hits["config:duplicate-entries"]++
		if got := CodexConfigWritableRoots(dupBody, rapidTestTOMLScalar); !slices.Equal(got, []string{dupPath, dupPath}) {
			t.Fatalf("duplicate entries = %v, want [%s %s]", got, dupPath, dupPath)
		}
	})
	rapidRequireBranchHits(t, hits, required)
}

// TestRapidWrapSandboxCmd checks argv composition, Dir/Env preservation, immutability of the
// original command and shell-free execution of arguments containing metacharacters.
func TestRapidWrapSandboxCmd(t *testing.T) {
	base := rapidCanonicalTempDir(t)
	hits := map[string]int{}
	required := []string{
		"prefix-env", "prefix-env-only", "prefix-empty", "dir-env-preserved",
		"original-untouched", "output-exact", "exec-env", "exec-env-only", "exec-empty",
		"tokens:slash", "tokens:quote", "tokens:semicolon",
	}
	iter := 0
	rapid.Check(t, func(t *rapid.T) {
		iter++
		token := rapidDangerTokens[iter%len(rapidDangerTokens)]
		switch {
		case strings.Contains(token, `\`):
			hits["tokens:slash"]++
		case strings.Contains(token, `"`):
			hits["tokens:quote"]++
		case strings.Contains(token, ";"):
			hits["tokens:semicolon"]++
		}
		danger1 := rapidDangerName(t, "arg1", iter)
		danger2 := rapidDangerName(t, "arg2", iter)
		cmd := exec.Command("/usr/bin/printf", "%s|", danger1, danger2)
		cmd.Dir = base
		cmd.Env = append(os.Environ(), "RAPID_MARK=keep")
		origPath := cmd.Path
		origArgs := slices.Clone(cmd.Args)
		origDir := cmd.Dir
		origEnv := slices.Clone(cmd.Env)
		prefixes := []struct {
			name   string
			prefix []string
		}{
			{"prefix-env", []string{"/usr/bin/env", "RAPID_VAR=" + danger1}},
			{"prefix-env-only", []string{"/usr/bin/env"}},
			{"prefix-empty", nil},
		}
		for _, pc := range prefixes {
			wrapped := WrapSandboxCmd(pc.prefix, cmd)
			wantArgs := append(slices.Clone(pc.prefix), cmd.Path)
			wantArgs = append(wantArgs, cmd.Args[1:]...)
			if !slices.Equal(wrapped.Args, wantArgs) {
				t.Fatalf("%s: wrapped.Args = %q, want %q", pc.name, wrapped.Args, wantArgs)
			}
			wantPath := cmd.Path
			if len(pc.prefix) > 0 {
				wantPath = pc.prefix[0]
			}
			if wrapped.Path != wantPath {
				t.Fatalf("%s: wrapped.Path = %q, want %q", pc.name, wrapped.Path, wantPath)
			}
			if wrapped.Dir != base || !slices.Equal(wrapped.Env, origEnv) {
				t.Fatalf("%s: Dir/Env not preserved", pc.name)
			}
			if cmd.Path != origPath || !slices.Equal(cmd.Args, origArgs) || cmd.Dir != origDir || !slices.Equal(cmd.Env, origEnv) {
				t.Fatalf("%s: original cmd mutated", pc.name)
			}
			hits[pc.name]++
			hits["dir-env-preserved"]++
			hits["original-untouched"]++
		}
		pick := prefixes[iter%len(prefixes)]
		wrapped := WrapSandboxCmd(pick.prefix, cmd)
		out, err := wrapped.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: execution failed: %v (%s)", pick.name, err, out)
		}
		wantOut := danger1 + "|" + danger2 + "|"
		if string(out) != wantOut {
			t.Fatalf("%s: output = %q, want %q", pick.name, out, wantOut)
		}
		hits["output-exact"]++
		hits["exec-"+strings.TrimPrefix(pick.name, "prefix-")]++
	})
	rapidRequireBranchHits(t, hits, required)
}
