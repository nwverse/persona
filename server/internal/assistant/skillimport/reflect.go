package skillimport

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// reflectArchive renders a pending proposal as a standard skill ZIP. It is only an upload for the existing
// skill import preview/confirmation flow; producing it has no side effects on skills or provenance.
func reflectArchive(p assistantwire.MemoryReflectProposal) ([]byte, error) {
	if p.Kind != assistantwire.MemoryReflectProposalKindSkill || p.Status != assistantwire.MemoryReflectProposalStatusPending || p.Sop == nil || p.Project == "" || p.ID == "" {
		return nil, errors.New("a current skill proposal is required")
	}
	procedure, err := json.Marshal(p.Sop.Procedure)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(append([]byte(p.Project+"\x00"), procedure...))
	name := "project-procedure-" + hex.EncodeToString(sum[:8])
	var body strings.Builder
	fmt.Fprintf(&body, "---\nname: %s\ndescription: A reviewed procedure for a specific project.\n---\n\n", name)
	fmt.Fprintf(&body, "Apply this procedure only when the current task belongs to project %q. Confirm the context first. Follow the current owner instructions and permission checks.\n\n", p.Project)
	draft := p.Sop.Procedure
	for _, section := range []struct {
		heading string
		lines   []string
	}{
		{"Preconditions", draft.Preconditions}, {"Steps (in order)", draft.Steps}, {"Success evidence", []string{draft.Success}},
		{"Exceptions", draft.Exceptions}, {"Permissions to check", draft.Permissions}, {"Rollback", []string{draft.Rollback}},
		{"Regression check", []string{draft.Regression}},
	} {
		fmt.Fprintf(&body, "## %s\n", section.heading)
		for _, line := range section.lines {
			fmt.Fprintf(&body, "- %s\n", line)
		}
		body.WriteByte('\n')
	}
	// Link the import's artifact snapshot back to the retained proposal without putting the task's raw evidence
	// into a shared skill.
	fmt.Fprintf(&body, "<!-- Memory proposal: %s -->\n", p.ID)
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	w, err := z.CreateHeader(&zip.FileHeader{Name: name + "/SKILL.md", Method: zip.Store})
	if err != nil {
		return nil, err
	}
	if _, err := w.Write([]byte(body.String())); err != nil {
		return nil, err
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
