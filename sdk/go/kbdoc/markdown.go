package kbdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

// Markdown bounds are deliberately independent from the recording document
// bounds. A memory directory is a user-authored collection, so both per-file
// and aggregate limits are enforced before a caller can hand it to Core.
const (
	MaxMarkdownFiles      = 256
	MaxMarkdownFileBytes  = 1 << 20
	MaxMarkdownTotalBytes = 16 << 20
	MaxMarkdownNameLen    = 240
)

// MarkdownMode is the lifecycle of a legacy Markdown collection.
type MarkdownMode string

const (
	MarkdownLegacy   MarkdownMode = "legacy"
	MarkdownPending  MarkdownMode = "pending"
	MarkdownManaged  MarkdownMode = "managed"
	MarkdownReadOnly MarkdownMode = "read_only"
)

// MarkdownWriter is the one component currently allowed to mutate a
// collection. An empty writer is not an implicit grant.
type MarkdownWriter string

const (
	MarkdownWriterLegacy  MarkdownWriter = "legacy"
	MarkdownWriterBuiltin MarkdownWriter = "builtin_markdown"
	MarkdownWriterNone    MarkdownWriter = "none"
)

// MarkdownFile is a logical file in a collection. Name is a relative logical
// name, never a host path. Content is retained verbatim, including frontmatter
// and the user's line endings.
type MarkdownFile struct {
	Name       string    `json:"name"`
	Content    []byte    `json:"content"`
	SHA256     string    `json:"sha256,omitempty"`
	Revision   int64     `json:"revision,omitempty"`
	ModifiedAt time.Time `json:"modified_at,omitzero"`
	ReadOnly   bool      `json:"read_only,omitempty"`
}

// MarkdownSnapshot is the bounded read view of one collection. ExternalEdits
// contains bytes found at a compatibility projection that differ from the
// last Core projection. Such bytes are candidates and are never silently
// adopted by a managed writer.
type MarkdownSnapshot struct {
	Revision      int64          `json:"revision"`
	Mode          MarkdownMode   `json:"mode"`
	Writer        MarkdownWriter `json:"writer"`
	Pending       bool           `json:"pending,omitempty"`
	Files         []MarkdownFile `json:"files,omitempty"`
	ExternalEdits []MarkdownFile `json:"external_edits,omitempty"`
}

// MarkdownImport starts or resumes the one-time legacy import. Online=false
// records a resumable pending state without copying or changing a source file.
type MarkdownImport struct {
	BaseRevision int64          `json:"base_revision"`
	Writer       MarkdownWriter `json:"writer,omitempty"`
	Online       bool           `json:"online"`
}

// MarkdownCommit is a whole-file CAS mutation. Files replace existing files
// and Delete removes files in the same operation. The Core adapter journals
// the old bytes before publishing any replacement.
type MarkdownCommit struct {
	BaseRevision   int64          `json:"base_revision"`
	Writer         MarkdownWriter `json:"writer"`
	IdempotencyKey string         `json:"idempotency_key,omitempty"`
	Files          []MarkdownFile `json:"files,omitempty"`
	Delete         []string       `json:"delete,omitempty"`
}

// MarkdownHandoff changes the active writer under the collection revision.
// Handoff to none leaves the projections available for read-only consumers.
type MarkdownHandoff struct {
	BaseRevision int64          `json:"base_revision"`
	From         MarkdownWriter `json:"from,omitempty"`
	To           MarkdownWriter `json:"to"`
}

// MarkdownReceipt is returned by import, commit and handoff operations.
type MarkdownReceipt struct {
	Revision int64          `json:"revision"`
	Mode     MarkdownMode   `json:"mode"`
	Writer   MarkdownWriter `json:"writer"`
	Imported bool           `json:"imported,omitempty"`
	Changed  bool           `json:"changed,omitempty"`
	Pending  bool           `json:"pending,omitempty"`
	Files    []MarkdownFile `json:"files,omitempty"`
}

// MarkdownSHA256 returns the stable content hash used for revision and
// external-edit detection.
func MarkdownSHA256(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// ValidateMarkdownFile validates a logical Markdown file and, when supplied,
// verifies its claimed content hash.
func ValidateMarkdownFile(f MarkdownFile) error {
	if !validMarkdownName(f.Name) {
		return invalidField("name", "must be a relative markdown name")
	}
	if len(f.Content) > MaxMarkdownFileBytes {
		return invalidField("content", "exceeds the markdown file limit")
	}
	if f.Revision < 0 {
		return invalidField("revision", "must not be negative")
	}
	if f.SHA256 != "" && !strings.EqualFold(f.SHA256, MarkdownSHA256(f.Content)) {
		return invalidField("sha256", "does not match content")
	}
	return nil
}

// ValidateMarkdownImport validates an import request.
func ValidateMarkdownImport(in MarkdownImport) error {
	if in.BaseRevision < 0 {
		return invalidField("base_revision", "must not be negative")
	}
	if in.Writer != "" && in.Writer != MarkdownWriterBuiltin && in.Writer != MarkdownWriterLegacy {
		return invalidField("writer", "must be legacy or builtin_markdown")
	}
	return nil
}

// ValidateMarkdownCommit validates a bounded whole-file CAS mutation.
func ValidateMarkdownCommit(c MarkdownCommit) error {
	if c.BaseRevision < 0 {
		return invalidField("base_revision", "must not be negative")
	}
	if c.Writer != MarkdownWriterBuiltin {
		return invalidField("writer", "must be builtin_markdown")
	}
	if len(c.Files) > MaxMarkdownFiles || len(c.Delete) > MaxMarkdownFiles {
		return invalidField("files", "has too many entries")
	}
	seen := map[string]bool{}
	total := 0
	for i, f := range c.Files {
		if err := ValidateMarkdownFile(f); err != nil {
			return prefixField("files["+itoa(i)+"]", err)
		}
		if seen[f.Name] {
			return invalidField("files["+itoa(i)+"].name", "is duplicated")
		}
		seen[f.Name] = true
		total += len(f.Content)
	}
	for i, name := range c.Delete {
		if !validMarkdownName(name) {
			return prefixField("delete["+itoa(i)+"]", invalidField("name", "must be a relative markdown name"))
		}
		if seen[name] {
			return invalidField("delete["+itoa(i)+"]", "duplicates a replacement")
		}
		seen[name] = true
	}
	if total > MaxMarkdownTotalBytes {
		return invalidField("files", "exceeds the aggregate markdown limit")
	}
	if len(c.IdempotencyKey) > MaxIdempotencyKeyLen {
		return invalidField("idempotency_key", "is too long")
	}
	return nil
}

// ValidateMarkdownHandoff validates a writer transition.
func ValidateMarkdownHandoff(h MarkdownHandoff) error {
	if h.BaseRevision < 0 {
		return invalidField("base_revision", "must not be negative")
	}
	if h.To != MarkdownWriterBuiltin && h.To != MarkdownWriterLegacy && h.To != MarkdownWriterNone {
		return invalidField("to", "must be legacy, builtin_markdown or none")
	}
	if h.From != "" && h.From != MarkdownWriterBuiltin && h.From != MarkdownWriterLegacy && h.From != MarkdownWriterNone {
		return invalidField("from", "must be legacy, builtin_markdown or none")
	}
	return nil
}

func validMarkdownName(name string) bool {
	if name == "" || len(name) > MaxMarkdownNameLen || strings.HasPrefix(name, "/") || strings.ContainsRune(name, '\\') {
		return false
	}
	parts := strings.Split(name, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return strings.HasSuffix(strings.ToLower(name), ".md")
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
