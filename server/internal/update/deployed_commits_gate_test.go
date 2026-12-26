package update

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// These property tests pin the release-history gate added for the deployed
// commits manifest: the descriptor must bind the bytes to their digest, and
// the file must start at the release commit. REVIEW.md asks parsers and gates
// to carry rapid properties; the fixed table below keeps every boundary the
// properties shrink toward as a regression example.

func rapidHexSHA(rt *rapid.T, name string) string {
	return rapid.StringMatching(`[0-9a-f]{40}`).Draw(rt, name)
}

// gateHistory is a well-formed manifest generated from its own fields. The
// generator never calls the parser under test: the oracle for acceptance is
// the documented file shape (header, repo line, first commit line equal to
// head).
type gateHistory struct {
	text       string
	gateHead   string // exact value passed to the gate (may be upper case)
	normalRepo string
}

func validGateHistory(rt *rapid.T, name string) gateHistory {
	head := rapidHexSHA(rt, name+".head")
	upper := rapid.Bool().Draw(rt, name+".upper")
	gateHead, first := head, head
	if upper {
		gateHead, first = strings.ToUpper(head), strings.ToUpper(head)
	}
	owner := rapid.StringMatching(`[a-z]{1,10}`).Draw(rt, name+".owner")
	project := rapid.StringMatching(`[a-z]{1,10}`).Draw(rt, name+".project")
	repo := owner + "/" + project
	if rapid.Bool().Draw(rt, name+".repoGit") {
		repo += ".git"
	}
	if rapid.Bool().Draw(rt, name+".repoUpper") {
		repo = strings.ToUpper(repo)
	}

	var b strings.Builder
	b.WriteString(DeployedCommitsHeader + "\n")
	if rapid.Bool().Draw(rt, name+".blankAfterHeader") {
		b.WriteByte('\n')
	}
	b.WriteString("# repo: " + repo + "\n")
	if rapid.Bool().Draw(rt, name+".baseLine") {
		b.WriteString("# base: " + rapidHexSHA(rt, name+".base") + "\n")
	}
	if rapid.Bool().Draw(rt, name+".prLine") {
		prHead := rapidHexSHA(rt, name+".prHead")
		prNumber := strconv.Itoa(rapid.IntRange(1, 9999).Draw(rt, name+".prNumber"))
		b.WriteString("# pr: " + prNumber + " " + prHead + "\n")
	}
	if rapid.Bool().Draw(rt, name+".blankBeforeCommit") {
		b.WriteByte('\n')
	}
	subject := rapid.StringMatching(`[a-z0-9 #()._-]{1,40}`).Draw(rt, name+".subject")
	b.WriteString(first + " " + subject + "\n")
	for i := 0; i < rapid.IntRange(0, 3).Draw(rt, name+".olderCount"); i++ {
		if rapid.Bool().Draw(rt, name+".olderValid") {
			b.WriteString(rapidHexSHA(rt, name+".older"+strconv.Itoa(i)) + " older change\n")
		} else {
			b.WriteString("not-a-sha " + rapid.StringMatching(`[a-z ]{1,20}`).Draw(rt, name+".junk"+strconv.Itoa(i)) + "\n")
		}
	}
	if rapid.Bool().Draw(rt, name+".trailingBlank") {
		b.WriteByte('\n')
	}
	normalRepo := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(repo), ".git"))
	return gateHistory{text: b.String(), gateHead: gateHead, normalRepo: normalRepo}
}

// gateDescriptor builds the manifest descriptor for data exactly as the
// release builder does.
func gateDescriptor(data []byte) *File {
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	return &File{
		Name:         DeployedCommitsName,
		Size:         int64(len(data)),
		SHA256:       digest,
		BinarySHA256: digest,
	}
}

// firstCommitLineIndex returns the index of the first non-comment,
// non-blank line, which is the deployed head line.
func firstCommitLineIndex(lines []string) int {
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			return i
		}
	}
	return -1
}

func replaceFirstCommitSHA(text, sha string) string {
	lines := strings.Split(text, "\n")
	idx := firstCommitLineIndex(lines)
	if idx < 0 {
		return text
	}
	_, rest, _ := strings.Cut(lines[idx], " ")
	lines[idx] = sha + " " + rest
	return strings.Join(lines, "\n")
}

// mutateFirstCommitSubject flips one byte of the first commit line's subject,
// leaving its SHA prefix untouched.
func mutateFirstCommitSubject(text string) string {
	lines := strings.Split(text, "\n")
	idx := firstCommitLineIndex(lines)
	if idx < 0 {
		return text
	}
	line := lines[idx]
	space := strings.IndexByte(line, ' ')
	if space < 0 || space+1 >= len(line) {
		return text
	}
	b := []byte(line)
	b[space+1] = flipSubjectByte(b[space+1])
	lines[idx] = string(b)
	return strings.Join(lines, "\n")
}

func flipSubjectByte(b byte) byte {
	if b == 'a' {
		return 'b'
	}
	return 'a'
}

func withoutRepoLine(text string) string {
	var kept []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "# repo:") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// TestRapidReleaseHistoryGateAcceptsWellFormedManifests: every generated
// manifest in the documented shape passes both layers, and the parsed head and
// repository come back normalized.
func TestRapidReleaseHistoryGateAcceptsWellFormedManifests(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		h := validGateHistory(rt, "valid")
		data := []byte(h.text)
		f := gateDescriptor(data)

		if err := validateReleaseDeployedCommits(f, data, h.gateHead); err != nil {
			rt.Fatalf("well-formed history rejected: %v\ntext=%q head=%q", err, h.text, h.gateHead)
		}
		got := releaseDeploymentHistory(h.text, h.gateHead)
		if got == nil {
			rt.Fatalf("releaseDeploymentHistory returned nil for %q", h.text)
		}
		if want := strings.ToLower(h.gateHead); got.Head() != want {
			rt.Fatalf("Head() = %q, want %q", got.Head(), want)
		}
		if got.Repository() != h.normalRepo {
			rt.Fatalf("Repository() = %q, want %q", got.Repository(), h.normalRepo)
		}
	})
}

// TestRapidReleaseHistoryGateRejectsEveryInvalidShape mutates one dimension at
// a time. Every rejection class is visited explicitly (0-7 descriptor/byte
// integrity, 8-18 history shape or head), while the underlying manifest is
// generated by rapid so the boundaries are explored beyond the fixed table.
// Text/head mutations keep a self-consistent descriptor so the failure must
// come from the history gate (a plain error, not errMismatch);
// descriptor/byte mutations keep the text a valid history and must fail the
// integrity layer (IsMismatch).
func TestRapidReleaseHistoryGateRejectsEveryInvalidShape(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		for kind := 0; kind <= 18; kind++ {
			h := validGateHistory(rt, "invalid")
			text, head := h.text, h.gateHead
			data := []byte(text)
			f := gateDescriptor(data)
			wantMismatch := false

			switch kind {
			case 0: // wrong name
				f.Name = "deployed-commits.txt.bak"
				wantMismatch = true
			case 1: // binary digest differs from the plain digest
				f.BinarySHA256 = strings.Repeat("0", 64)
				wantMismatch = true
			case 2: // size one byte short
				f.Size--
				wantMismatch = true
			case 3: // size one byte long
				f.Size++
				wantMismatch = true
			case 4: // digest field is not the content digest
				for {
					wrong := rapid.StringMatching(`[0-9a-f]{64}`).Draw(rt, "wrongDigest")
					if wrong != f.SHA256 {
						f.SHA256 = wrong
						break
					}
				}
				wantMismatch = true
			case 5: // digest uppercase (builder emits lower-case hex); digits-only
				// digests make ToUpper a no-op, so guarantee a different field.
				upperDigest := strings.ToUpper(f.SHA256)
				if upperDigest == f.SHA256 {
					upperDigest = "a" + strings.Repeat("0", 63)
				}
				f.SHA256 = upperDigest
				wantMismatch = true
			case 6: // a subject byte changed but the descriptor still names the old bytes
				text = mutateFirstCommitSubject(text)
				data = []byte(text)
				wantMismatch = true
			case 7: // an extra trailing comment line changes the bytes, descriptor unchanged
				text += "# trailing comment\n"
				data = []byte(text)
				wantMismatch = true
			case 8: // header not exactly v1
				text = strings.Replace(text, DeployedCommitsHeader, "# persona deployed commits v2", 1)
				data = []byte(text)
				f = gateDescriptor(data)
			case 9: // no repo line
				text = withoutRepoLine(text)
				data = []byte(text)
				f = gateDescriptor(data)
			case 10: // repo line uses an unrecognized key
				text = strings.Replace(text, "# repo:", "# repository:", 1)
				data = []byte(text)
				f = gateDescriptor(data)
			case 11: // head too short or empty
				head = rapid.OneOf(
					rapid.Just(""),
					rapid.Just(strings.Repeat("a", 7)),
					rapid.Just(strings.Repeat("a", 12)),
					rapid.Just(strings.Repeat("a", 39)),
				).Draw(rt, "shortHead")
			case 12: // head has 40 chars but is not hex
				head = strings.Repeat("g", 39) + "0"
			case 13: // head is a full SHA the first commit line does not start at
				for {
					other := rapidHexSHA(rt, "otherHead")
					if other != strings.ToLower(h.gateHead) {
						head = other
						break
					}
				}
			case 14: // first commit line names a different SHA than the manifest commit
				for {
					other := rapidHexSHA(rt, "firstOther")
					if other != strings.ToLower(h.gateHead) {
						text = replaceFirstCommitSHA(text, other)
						break
					}
				}
				data = []byte(text)
				f = gateDescriptor(data)
			case 15: // no commit line at all
				text = DeployedCommitsHeader + "\n# repo: o/r\n"
				data = []byte(text)
				f = gateDescriptor(data)
			case 16: // a non-comment line precedes the head commit
				text = DeployedCommitsHeader + "\n# repo: o/r\n" +
					"unrelated line before the head\n" + h.gateHead + " head subject\n"
				data = []byte(text)
				f = gateDescriptor(data)
			case 17: // first commit upper-case while the gate head is lower-case.
				// A digits-only SHA has no upper case, so generate one with a
				// letter and build the minimal manifest around it.
				var letterHead string
				for {
					candidate := rapidHexSHA(rt, "letterHead")
					if strings.ContainsAny(candidate, "abcdef") {
						letterHead = candidate
						break
					}
				}
				head = letterHead
				text = DeployedCommitsHeader + "\n# repo: o/r\n" + strings.ToUpper(letterHead) + " head subject\n"
				data = []byte(text)
				f = gateDescriptor(data)
			case 18: // empty bytes with a self-consistent zero-size descriptor
				text, data = "", []byte{}
				f = gateDescriptor(data)
			}

			err := validateReleaseDeployedCommits(f, data, head)
			if err == nil {
				rt.Fatalf("invalid manifest accepted (kind=%d): head=%q text=%q file=%+v", kind, head, text, f)
			}
			if IsMismatch(err) != wantMismatch {
				rt.Fatalf("kind=%d: IsMismatch(%v) = %v, want %v", kind, err, IsMismatch(err), wantMismatch)
			}

			history := releaseDeploymentHistory(string(data), head)
			if wantMismatch {
				// Integrity-only mutations leave the history itself parseable.
				if history == nil {
					rt.Fatalf("kind=%d: valid history rejected by releaseDeploymentHistory: %q", kind, string(data))
				}
			} else if history != nil {
				rt.Fatalf("kind=%d: history accepted for invalid text/head: %+v", kind, history)
			}
		}
	})
}

// TestReleaseDeployedCommitsGateFixedExamples records minimized boundary
// examples for every rejection class, including the empty-file and size
// edges, as permanent regression tests (REVIEW.md property-test rule).
func TestReleaseDeployedCommitsGateFixedExamples(t *testing.T) {
	const head = "cccccccccccccccccccccccccccccccccccccccc"
	validText := DeployedCommitsHeader + "\n# repo: example/persona\n" + head + " feat: release (#42)\n"

	type example struct {
		name         string
		text         string
		head         string
		file         *File
		wantMismatch bool
		historyOK    bool // releaseDeploymentHistory still parses despite the descriptor mutation
	}
	fileFor := func(text string) *File { return gateDescriptor([]byte(text)) }
	fileWith := func(mod func(*File)) *File {
		f := fileFor(validText)
		mod(f)
		return f
	}

	tests := []example{
		{name: "valid", text: validText, head: head, file: fileFor(validText), historyOK: true},
		{
			name:         "wrong name",
			text:         validText,
			head:         head,
			file:         fileWith(func(f *File) { f.Name = "other.txt" }),
			wantMismatch: true,
			historyOK:    true,
		},
		{
			name:         "binary digest differs",
			text:         validText,
			head:         head,
			file:         fileWith(func(f *File) { f.BinarySHA256 = strings.Repeat("0", 64) }),
			wantMismatch: true,
			historyOK:    true,
		},
		{
			name:         "size one short",
			text:         validText,
			head:         head,
			file:         fileWith(func(f *File) { f.Size-- }),
			wantMismatch: true,
			historyOK:    true,
		},
		{
			name:         "size one long",
			text:         validText,
			head:         head,
			file:         fileWith(func(f *File) { f.Size++ }),
			wantMismatch: true,
			historyOK:    true,
		},
		{
			name: "digest uppercase",
			text: validText,
			head: head,
			file: fileWith(func(f *File) {
				upper := strings.ToUpper(f.SHA256)
				if upper == f.SHA256 {
					f.SHA256 = "a" + strings.Repeat("0", 63)
					return
				}
				f.SHA256 = upper
			}),
			wantMismatch: true,
			historyOK:    true,
		},
		{
			name:         "content tampered but digest old",
			text:         strings.Replace(validText, "#42", "#43", 1),
			head:         head,
			file:         fileFor(validText),
			wantMismatch: true,
			historyOK:    true,
		},
		{
			name:      "header version wrong",
			text:      strings.Replace(validText, DeployedCommitsHeader, "# persona deployed commits v2", 1),
			head:      head,
			file:      fileFor(strings.Replace(validText, DeployedCommitsHeader, "# persona deployed commits v2", 1)),
			historyOK: false,
		},
		{
			name:      "repo line missing",
			text:      DeployedCommitsHeader + "\n" + head + " feat: release (#42)\n",
			head:      head,
			file:      fileFor(DeployedCommitsHeader + "\n" + head + " feat: release (#42)\n"),
			historyOK: false,
		},
		{
			name:      "repo key unrecognized",
			text:      strings.Replace(validText, "# repo:", "# repository:", 1),
			head:      head,
			file:      fileFor(strings.Replace(validText, "# repo:", "# repository:", 1)),
			historyOK: false,
		},
		{name: "empty head", text: validText, head: "", file: fileFor(validText), historyOK: false},
		{name: "seven char head", text: validText, head: head[:7], file: fileFor(validText), historyOK: false},
		{name: "twelve char head", text: validText, head: head[:12], file: fileFor(validText), historyOK: false},
		{name: "thirty nine char head", text: validText, head: head[:39], file: fileFor(validText), historyOK: false},
		{name: "forty one char head", text: validText, head: head + "0", file: fileFor(validText), historyOK: false},
		{name: "non hex head", text: validText, head: strings.Repeat("g", 40), file: fileFor(validText), historyOK: false},
		{name: "head mismatch", text: validText, head: strings.Repeat("d", 40), file: fileFor(validText), historyOK: false},
		{
			name:      "first commit differs",
			text:      strings.Replace(validText, head, strings.Repeat("d", 40), 1),
			head:      head,
			file:      fileFor(strings.Replace(validText, head, strings.Repeat("d", 40), 1)),
			historyOK: false,
		},
		{
			name:      "no commit line",
			text:      DeployedCommitsHeader + "\n# repo: example/persona\n",
			head:      head,
			file:      fileFor(DeployedCommitsHeader + "\n# repo: example/persona\n"),
			historyOK: false,
		},
		{
			name:      "junk line before head",
			text:      DeployedCommitsHeader + "\n# repo: example/persona\nnot-a-commit\n" + head + " x\n",
			head:      head,
			file:      fileFor(DeployedCommitsHeader + "\n# repo: example/persona\nnot-a-commit\n" + head + " x\n"),
			historyOK: false,
		},
		{
			name:      "uppercase first commit with lower head",
			text:      strings.Replace(validText, head, strings.ToUpper(head), 1),
			head:      head,
			file:      fileFor(strings.Replace(validText, head, strings.ToUpper(head), 1)),
			historyOK: false,
		},
		{name: "empty bytes zero size", text: "", head: head, file: gateDescriptor(nil), historyOK: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte(tc.text)
			err := validateReleaseDeployedCommits(tc.file, data, tc.head)
			if tc.name == "valid" {
				if err != nil {
					t.Fatalf("valid example rejected: %v", err)
				}
				if got := releaseDeploymentHistory(tc.text, tc.head); got == nil || got.Head() != head {
					t.Fatalf("history = %+v", got)
				}
				return
			}
			if err == nil {
				t.Fatal("invalid example accepted")
			}
			if IsMismatch(err) != tc.wantMismatch {
				t.Fatalf("IsMismatch(%v) = %v, want %v", err, IsMismatch(err), tc.wantMismatch)
			}
			if got := releaseDeploymentHistory(tc.text, tc.head); (got != nil) != tc.historyOK {
				t.Fatalf("releaseDeploymentHistory = %+v, historyOK=%v", got, tc.historyOK)
			}
		})
	}

	// Matching upper-case head and first line parse, with the head normalized
	// back to lower case.
	upperText := strings.Replace(validText, head, strings.ToUpper(head), 1)
	if err := validateReleaseDeployedCommits(fileFor(upperText), []byte(upperText), strings.ToUpper(head)); err != nil {
		t.Fatalf("upper-case matching head rejected: %v", err)
	}
	if got := releaseDeploymentHistory(upperText, strings.ToUpper(head)); got == nil || got.Head() != head {
		t.Fatalf("upper-case history = %+v", got)
	}
}
