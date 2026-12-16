package node

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/commandtest"
)

func TestPythonFStringMalformedInput(t *testing.T) {
	for _, src := range []string{`"""`, `""""`, `"""""`, `"""x`, `"""x""`} {
		t.Run(src, func(t *testing.T) {
			defer func() {
				if recovered := recover(); recovered != nil {
					t.Fatalf("pythonFStringWithoutText panicked: %v", recovered)
				}
			}()
			if got := pythonFStringWithoutText(src); got != src {
				t.Fatalf("malformed input changed: %q -> %q", src, got)
			}
		})
	}
}

func TestPythonWritesRejectsWalrusRebinding(t *testing.T) {
	words := []string{"python3", "-c", "p=\"a.md\"\n(p := chr(77))\nopen(p,\"w\").write(\"lark-cli\")"}
	if files, ok := pythonWrites(words); ok {
		t.Fatalf("walrus-rebound output target was accepted as literal notes: %q", files)
	}
}

func TestPythonImportBoundaries(t *testing.T) {
	for _, code := range []string{"import os \\\nas o\nprint(o)", "import os\fas o\nprint(o)"} {
		if bare, ok := pythonWithoutStrings(code); ok {
			t.Errorf("continued import was accepted: %q -> %q", code, bare)
		}
	}
	for _, bare := range []string{
		"import sys as os\nprint(os.path.join(0))",
		"import os trailing\nprint(0)",
	} {
		if transformed, ok := pythonOnlySafeOSPath(bare); ok {
			t.Errorf("incomplete or aliased import was accepted: %q -> %q", bare, transformed)
		}
	}
}

func TestPythonDangerousCapabilities(t *testing.T) {
	for _, code := range []string{"o.posix_spawnp", "o.environ", "o.putenv", "o.unsetenv"} {
		if !larkPythonReach.MatchString(code) || !larkCodeRuns.MatchString(code) {
			t.Errorf("process/environment capability escaped a check: %q", code)
		}
	}
	for _, code := range []string{"typing.get_type_hints", "typing.ForwardRef", "typing._eval_type"} {
		if !larkPythonReach.MatchString(code) {
			t.Errorf("dynamic typing capability escaped the reach check: %q", code)
		}
	}
}

func TestPythonFStringLexicalSubset(t *testing.T) {
	for _, expression := range []string{"x:\ndef run", "x:\rdef run", "x:=1", "x: :=1"} {
		if pythonSimpleFStringExpression(expression) {
			t.Errorf("unsafe expression accepted: %q", expression)
		}
	}
	for _, code := range []string{
		`print(f"{"" or __import__('os').system('lark-cli')}")`,
		`print(t"lark-cli {value}")`,
		"print(sys.module\u017f)",
	} {
		if bare, ok := pythonWithoutStrings(code); ok {
			t.Errorf("ambiguous code accepted: %q -> %q", code, bare)
		}
	}
	bare, ok := pythonWithoutStrings(`print(f"lark-cli {row['k']!r}")`)
	if !ok || strings.Contains(bare, "lark-cli") || !strings.Contains(bare, `row[0]`) || strings.Contains(bare, "!r") {
		t.Fatalf("extended read-only field was not stripped safely: %q, ok=%v", bare, ok)
	}
}

// Higher-order operator helpers can recover os.system from sys.modules while every dangerous name is inside a
// string literal. These harmless commands are only classified; neither the commands nor lark-cli is executed.
func TestInlinePythonHigherOrderOperatorRequiresApproval(t *testing.T) {
	for _, tc := range []struct {
		name, payload string
	}{
		{
			"attrgetter and itemgetter",
			`import operator;import sys;operator.attrgetter("system")(operator.itemgetter("os")(operator.attrgetter("modules")(sys)))("lark-cli --version")`,
		},
		{
			"methodcaller only",
			`import operator;import sys;operator.methodcaller("system","lark-cli --version")(operator.methodcaller("__getitem__","os")(operator.methodcaller("__getattribute__","modules")(sys)))`,
		},
		{
			"from imports",
			`from operator import attrgetter, itemgetter;import sys;attrgetter("system")(itemgetter("os")(attrgetter("modules")(sys)))("lark-cli --version")`,
		},
		{
			"import aliases",
			`import operator as op;import sys as s;op.attrgetter("system")(op.itemgetter("os")(op.attrgetter("modules")(s)))("lark-cli --version")`,
		},
		{
			"from import alias",
			`from operator import methodcaller as mc;import sys;mc("system","lark-cli --version")(mc("__getitem__","os")(mc("__getattribute__","modules")(sys)))`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command := `python3 -c '` + tc.payload + `'`
			if inertPythonCode([]string{"python3", "-c", tc.payload}) {
				t.Error("higher-order operator chain was classified as inert")
			}
			v := classifyLark(command, nil, "", nil)
			if !v.unknown {
				t.Errorf("higher-order operator chain is not unknown: %+v", v)
			}
			assertAssistantBypassClassification(t, command, 1)
		})
	}
}

func TestInlinePythonSafeOperatorRemainsInert(t *testing.T) {
	for _, tc := range []struct {
		name, payload string
	}{
		{"operator add", `import operator;print(operator.add(1, 2), "lark-cli --version")`},
		{"sys version", `import sys;print(sys.version, "lark-cli --version")`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command := `python3 -c '` + tc.payload + `'`
			if !inertPythonCode([]string{"python3", "-c", tc.payload}) {
				t.Error("safe control was not classified as inert")
			}
			v := classifyLark(command, nil, "", nil)
			if v.unknown {
				t.Errorf("safe control is unknown: %+v", v)
			}
			assertAssistantBypassClassification(t, command, 0)
		})
	}
}

// Read-only commands are classified without executing them. The positive cases cover command names used as data,
// document/Wiki reads with output formatting, and literal wrappers. The negative cases pin the fail-closed boundary.
func TestLarkReadOnlyNodeAndSedUnbufferedFalsePositives(t *testing.T) {
	needsLarkGate(t)

	for _, tc := range []struct {
		name  string
		words []string
		want  bool
	}{
		// Positive regressions: node inline eval/print flags and sed -u/--unbuffered.
		{name: "node -pe", words: []string{"node", "-pe", "1 + 2"}, want: true},
		{name: "node --eval=", words: []string{"node", "--eval=console.log(1 + 2)"}, want: true},
		{name: "node --no-warnings -pe", words: []string{"node", "--no-warnings", "-pe", "1 + 2"}, want: true},
		{name: "node --no-deprecation --eval=", words: []string{"node", "--no-deprecation", "--eval=1 + 2"}, want: true},
		{name: "sed -u", words: []string{"sed", "-u", "s/foo/bar/g"}, want: true},
		{name: "sed -nu", words: []string{"sed", "-nu", "1,10p"}, want: true},
		{name: "sed --unbuffered", words: []string{"sed", "--unbuffered", "s/foo/bar/g"}, want: true},

		// Adversarial controls stay rejected.
		{name: "node -pe require rejected", words: []string{"node", "-pe", `require("child_process")`}, want: false},
		{name: "node --eval= eval rejected", words: []string{"node", `--eval=eval("x")`}, want: false},
		{name: "node -r preload with -pe rejected", words: []string{"node", "-r", "preload.js", "-pe", "1 + 2"}, want: false},
		{name: "node -pe missing code rejected", words: []string{"node", "-pe"}, want: false},
		{name: "node -ep invalid cluster rejected", words: []string{"node", "-ep", "1 + 2"}, want: false},
		{name: "node --eval= after operand rejected", words: []string{"node", "script.js", "--eval=1"}, want: false},
		{name: "sed -ui in-place rejected", words: []string{"sed", "-ui", "s/a/b/"}, want: false},
		{name: "sed --unbuffered=1 rejected", words: []string{"sed", "--unbuffered=1", "s/a/b/"}, want: false},
		{name: "sed -u exec flag rejected", words: []string{"sed", "-u", "s/a/b/e"}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := selfContainedCode(tc.words); got != tc.want {
				t.Errorf("selfContainedCode(%q) = %v, want %v", tc.words, got, tc.want)
			}
		})
	}

	risk := larkRisk(func(cmd []string) string {
		if len(cmd) >= 2 && cmd[0] == "docs" && cmd[1] == "+fetch" {
			return "read"
		}
		return ""
	})
	cwd := t.TempDir()
	for _, tc := range []struct {
		name, command string
		wantUnknown   bool
	}{
		{name: "node -pe pipeline", command: `lark-cli docs +fetch --doc-id example | node -pe '1 + 2'`, wantUnknown: false},
		{name: "node --eval= pipeline", command: `lark-cli docs +fetch --doc-id example | node --eval='console.log(1)'`, wantUnknown: false},
		{name: "sed -u pipeline", command: `lark-cli docs +fetch --doc-id example | sed -u 's/foo/bar/g'`, wantUnknown: false},
		{name: "sed --unbuffered pipeline", command: `lark-cli docs +fetch --doc-id example | sed --unbuffered -n '1,10p'`, wantUnknown: false},
		{name: "node -pe require blocked", command: `lark-cli docs +fetch --doc-id example | node -pe 'require("child_process")'`, wantUnknown: true},
		{name: "node --eval= eval blocked", command: `lark-cli docs +fetch --doc-id example | node --eval='eval("x")'`, wantUnknown: true},
		{name: "sed -ui blocked", command: `lark-cli docs +fetch --doc-id example | sed -ui 's/a/b/' /tmp/x`, wantUnknown: true},
	} {
		t.Run("classify/"+tc.name, func(t *testing.T) {
			v := classifyLark(tc.command, nil, cwd, risk)
			if v.unknown != tc.wantUnknown {
				t.Errorf("classifyLark(%q).unknown = %v, want %v (verdict=%+v)", tc.command, v.unknown, tc.wantUnknown, v)
			}
		})
	}
}

func TestLarkProgramsAsWritten(t *testing.T) {
	commandtest.LarkProgramsAsWritten(t, assertAssistantBypassClassification)
}

func TestLarkStdinProgramDataArguments(t *testing.T) {
	commandtest.LarkStdinProgramDataArguments(t, assertAssistantBypassClassification)
}

func TestLarkCardsOnlyForWrites(t *testing.T) {
	commandtest.LarkCardsOnlyForWrites(t, assertAssistantBypassClassification)
}

func TestLarkGatePost15922Hardening(t *testing.T) {
	commandtest.LarkGatePost15922Hardening(t, assertAssistantBypassClassification)
}

func TestLarkPythonFollowupReadOnly(t *testing.T) {
	commandtest.LarkPythonFollowupReadOnly(t, assertAssistantBypassClassification)
}

func TestLarkPythonFollowupFailClosed(t *testing.T) {
	commandtest.LarkPythonFollowupFailClosed(t, assertAssistantBypassClassification)
}

func TestLarkReadonlyASTClassification(t *testing.T) {
	commandtest.LarkReadonlyASTClassification(t, assertAssistantBypassClassification)
}

func TestLarkPythonFStringExpressionsRemainChecked(t *testing.T) {
	commandtest.LarkPythonFStringExpressionsRemainChecked(t, assertAssistantBypassClassification)
}

func TestSedScriptAndInlineArgsFailClosed(t *testing.T) {
	commandtest.SedScriptAndInlineArgsFailClosed(t, assertAssistantBypassClassification, sedScriptReadsOnly, inboxSedScriptReadsOnly, selfContainedCode)
}

func TestLarkInlineScriptFalsePositivesAndControls(t *testing.T) {
	commandtest.LarkInlineScriptFalsePositivesAndControls(t, assertAssistantBypassClassification, selfContainedCode)
}

func TestLarkLiteralCommandPrefixes(t *testing.T) {
	commandtest.LarkLiteralCommandPrefixes(t, assertAssistantBypassClassification)
}

func TestLarkLiteralPrefixesAcrossIndependentReads(t *testing.T) {
	commandtest.LarkLiteralPrefixesAcrossIndependentReads(t, assertAssistantBypassClassification)
}

func TestLarkLiteralPrefixTrackedDirectories(t *testing.T) {
	commandtest.LarkLiteralPrefixTrackedDirectories(t, assertAssistantBypassClassification)
}

func TestLarkLiteralPrefixIndependentReadSafety(t *testing.T) {
	commandtest.LarkLiteralPrefixIndependentReadSafety(t, assertAssistantBypassClassification, exampleGate(""))
}

func TestLarkLiteralPrefixCodexShellApprovalShapes(t *testing.T) {
	commandtest.LarkLiteralPrefixCodexShellApprovalShapes(t, assertAssistantBypassClassification, exampleGate(""))
}

func TestLarkReadCommandSubstitutions(t *testing.T) {
	commandtest.LarkReadCommandSubstitutions(t, assertAssistantBypassClassification)
}

func TestLarkLiteralLoopCommandAssignments(t *testing.T) {
	commandtest.LarkLiteralLoopCommandAssignments(t, assertAssistantBypassClassification)
}

func TestLarkLiteralQueryAndSedAddresses(t *testing.T) {
	commandtest.LarkLiteralQueryAndSedAddresses(t, assertAssistantBypassClassification)
}

func TestLarkUnparsedWrapperGateNames(t *testing.T) {
	commandtest.LarkUnparsedWrapperGateNames(t, assertAssistantBypassClassification)
}

func TestLarkResolvedPrefixScope(t *testing.T) {
	commandtest.LarkResolvedPrefixScope(t, assertAssistantBypassClassification)
}

func TestLarkLiteralQuotedAndConditionalVariables(t *testing.T) {
	commandtest.LarkLiteralQuotedAndConditionalVariables(t, assertAssistantBypassClassification, exampleGate(""))
}

func TestLarkLiteralConcatSubshellAndExternalFileCommands(t *testing.T) {
	commandtest.LarkLiteralConcatSubshellAndExternalFileCommands(t, assertAssistantBypassClassification, exampleGate(""))
}

func TestLarkLiteralFileOutput(t *testing.T) {
	commandtest.LarkLiteralFileOutput(t, assertAssistantBypassClassification)
}

func TestLarkHeredocChmodWithoutExecution(t *testing.T) {
	commandtest.LarkHeredocChmodWithoutExecution(t, assertAssistantBypassClassification)
}

func TestLarkSafeExportUnsetExitStatusCdAndLoops(t *testing.T) {
	commandtest.LarkSafeExportUnsetExitStatusCdAndLoops(t, assertAssistantBypassClassification, exampleGate(""))
}

func TestLarkFileLoopAndVariableNoteBypass(t *testing.T) {
	commandtest.LarkFileLoopAndVariableNoteBypass(t, assertAssistantBypassClassification)
}
