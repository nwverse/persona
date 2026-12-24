package repositorywire

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Code handoffs (docs/server/code-handoff.md): a computer that can read a repository sends one commit's files from
// named folders to one other computer, takes that computer's changes back onto a branch of their own, and has the
// copy deleted. The manager carries the packages between the two nodes and holds them only in memory; each node keeps
// its own record and checks every step against it.

const (
	// On the computer that has the repository.
	MethodCodeHandoffPack  = "code_handoff.pack"  // CodeHandoffPackRequest → CodeHandoffPackage
	MethodCodeHandoffApply = "code_handoff.apply" // CodeHandoffApplyRequest → CodeHandoffApplied
	// On the computer that works on the copy.
	MethodCodeHandoffOpen    = "code_handoff.open"    // CodeHandoffOpenRequest → CodeHandoffOpened
	MethodCodeHandoffCollect = "code_handoff.collect" // CodeHandoffCollectRequest → CodeHandoffPackage
	MethodCodeHandoffReopen  = "code_handoff.reopen"  // CodeHandoffRef → CodeHandoffState
	MethodCodeHandoffSeal    = "code_handoff.seal"    // CodeHandoffSealRequest → CodeHandoffState
	// On either: the package's bytes, and the removal of what the node keeps for the handoff.
	MethodCodeHandoffRead    = nodeproto.CodeHandoffReadMethod    // CodeHandoffReadRequest → CodeHandoffChunk
	MethodCodeHandoffReceive = nodeproto.CodeHandoffReceiveMethod // CodeHandoffReceiveRequest → CodeHandoffReceived
	MethodCodeHandoffPurge   = "code_handoff.purge"               // CodeHandoffPurgeRequest → CodeHandoffPurged
	MethodCodeHandoffStatus  = "code_handoff.status"              // CodeHandoffRef → CodeHandoffState
)

// The refusals a caller may act on.
const (
	CodeHandoffDenied       = "code_handoff_denied"        // the grant does not allow it
	CodeHandoffExpired      = "code_handoff_expired"       // past its time
	CodeHandoffClosed       = "code_handoff_closed"        // revoked, returned or deleted
	CodeHandoffUnknown      = "code_handoff_unknown"       // this computer keeps no such handoff
	CodeHandoffMismatch     = "code_handoff_mismatch"      // a hash, task, computer or commit is not the recorded one
	CodeHandoffPath         = "code_handoff_path"          // a path outside the folders, or one never carried
	CodeHandoffSecret       = "code_handoff_secret"        // a file that looks like a credential
	CodeHandoffUnsupported  = "code_handoff_unsupported"   // a submodule, a Git LFS file, a link that leaves the folders
	CodeHandoffTooLarge     = "code_handoff_too_large"     // over the size or the number of files
	CodeHandoffNoAccess     = "code_handoff_no_access"     // the computer cannot read the repository now
	CodeHandoffUnreturned   = "code_handoff_unreturned"    // deleting would lose changes nobody has
	CodeHandoffIgnoredFiles = "code_handoff_ignored_files" // files .gitignore leaves out would be deleted with the copy
	CodeHandoffBusy         = "code_handoff_busy"          // another step of this handoff is running
)

const (
	CodeHandoffDefaultBytes = 200 << 20
	CodeHandoffMaxBytes     = 1 << 30
	CodeHandoffMaxFiles     = 20_000
	CodeHandoffChunkBytes   = 1 << 20
	CodeHandoffDefaultLife  = 7 * 24 * time.Hour
	CodeHandoffMaxLife      = 30 * 24 * time.Hour
)

// CodeHandoffID names one handoff on the manager and both nodes: "ho_" and 24 lower-case hex digits.
type CodeHandoffID string

// Valid reports whether id has that form, so it is safe as one path segment and in a branch name.
func (id CodeHandoffID) Valid() bool {
	if len(id) != 27 || id[:3] != "ho_" {
		return false
	}
	for _, c := range id[3:] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Branch is the branch a returned handoff is written to in the source repository.
func (id CodeHandoffID) Branch() string { return "persona/handoff/" + string(id) }

// CodeHandoffAccess is what the receiving computer may do with the copy. There is no level that may push.
type CodeHandoffAccess string

const (
	CodeHandoffRead CodeHandoffAccess = "read" // read it; no change is taken back
	CodeHandoffEdit CodeHandoffAccess = "edit" // change it and send the changes back; never push
)

func (a CodeHandoffAccess) Valid() bool { return a == CodeHandoffRead || a == CodeHandoffEdit }

// CodeHandoffGrant binds a handoff to one task, one pair of computers and one set of permissions.
type CodeHandoffGrant struct {
	ID       CodeHandoffID     `json:"id"`
	TodoID   wireids.TodoID    `json:"todo_id"`
	SourceID wireids.MachineID `json:"source_id"`
	TargetID wireids.MachineID `json:"target_id"`
	Access   CodeHandoffAccess `json:"access"`
	// Delegate allows the receiving Agent to have more than one session work in the copy, on the same computer.
	Delegate  bool      `json:"delegate,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
	MaxBytes  int64     `json:"max_bytes"`
}

// CodeHandoffFile is one file of a manifest: Mode is Git's (100644, 100755 or 120000). A link's Target is its text.
type CodeHandoffFile struct {
	Path   string `json:"path"`
	Mode   string `json:"mode"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Target string `json:"target,omitempty"`
}

// CodeHandoffManifest is what was sent. Omitted counts the commit's files inside Dirs that were left out; their names
// stay on the source, which refuses a return that writes one.
type CodeHandoffManifest struct {
	Version    int               `json:"version"`
	Grant      CodeHandoffGrant  `json:"grant"`
	Repository string            `json:"repository"`
	Commit     string            `json:"commit"`
	Dirs       []string          `json:"dirs"`
	Files      []CodeHandoffFile `json:"files"`
	Omitted    int               `json:"omitted,omitempty"`
}

// CodeHandoffManifestVersion is the manifest and return format this build reads and writes.
const CodeHandoffManifestVersion = 1

// Digest identifies the manifest: the SHA-256 of its JSON.
func (m CodeHandoffManifest) Digest() string { return codeHandoffDigest(m) }

// CodeHandoffOp is what a return does to one path.
type CodeHandoffOp string

const (
	CodeHandoffAdd    CodeHandoffOp = "add"
	CodeHandoffModify CodeHandoffOp = "modify"
	CodeHandoffDelete CodeHandoffOp = "delete"
)

// CodeHandoffChange is one path a return changes; File holds the new content's facts and is empty for a deletion.
type CodeHandoffChange struct {
	Op   CodeHandoffOp   `json:"op"`
	File CodeHandoffFile `json:"file"`
}

// CodeHandoffReturn is what came back, against the manifest it names.
type CodeHandoffReturn struct {
	Version        int                 `json:"version"`
	Grant          CodeHandoffGrant    `json:"grant"`
	Commit         string              `json:"commit"`
	ManifestDigest string              `json:"manifest_digest"`
	Changes        []CodeHandoffChange `json:"changes"`
}

func codeHandoffDigest(v any) string {
	raw, _ := json.Marshal(v) // plain structs of strings and numbers always marshal
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// CodeHandoffRef names a handoff.
type CodeHandoffRef struct {
	ID CodeHandoffID `json:"id"`
}

// CodeHandoffPackRequest asks the source node to pack Commit's files under Dirs ("." is the whole repository).
// Within, when set, is the calling Agent's folder: the repository must be the one it works in.
type CodeHandoffPackRequest struct {
	Grant      CodeHandoffGrant `json:"grant"`
	Repository string           `json:"repository"`
	Commit     string           `json:"commit"`
	Dirs       []string         `json:"dirs"`
	Exclude    []string         `json:"exclude,omitempty"`
	Within     string           `json:"within,omitempty"`
	// Check stops after the access and content checks: nothing is written and Size and SHA256 stay empty.
	Check bool `json:"check,omitempty"`
}

// CodeHandoffPackage is a package ready to be read. Root is the repository's folder on the source.
type CodeHandoffPackage struct {
	ID             CodeHandoffID `json:"id"`
	Size           int64         `json:"size"`
	SHA256         string        `json:"sha256"`
	ManifestDigest string        `json:"manifest_digest"`
	Root           string        `json:"root,omitempty"`
	Commit         string        `json:"commit"`
	// Remote is the address of the repository's remote without any sign-in, "" when it has none.
	Remote       string   `json:"remote,omitempty"`
	Dirs         []string `json:"dirs,omitempty"`
	Files          int           `json:"files"`
	Bytes          int64         `json:"bytes"`
	Omitted        int           `json:"omitted,omitempty"`
	OmittedNames   []string      `json:"omitted_names,omitempty"`
	// ContentDigest is the state of the copy that was collected; deleting it later requires the same state.
	ContentDigest string `json:"content_digest,omitempty"`
	Changed       int    `json:"changed,omitempty"`
}

type CodeHandoffReadRequest struct {
	ID     CodeHandoffID `json:"id"`
	SHA256 string        `json:"sha256"`
	Offset int64         `json:"offset"`
}

type CodeHandoffChunk struct {
	Data []byte `json:"data"`
}

// CodeHandoffReceiveRequest appends Data at Offset to the package of Size bytes that hashes to SHA256. With no Data it
// asks how much the node already has, so a dropped transfer goes on from there.
type CodeHandoffReceiveRequest struct {
	Grant  CodeHandoffGrant `json:"grant"`
	Size   int64            `json:"size"`
	SHA256 string           `json:"sha256"`
	Offset int64            `json:"offset"`
	Data   []byte           `json:"data,omitempty"`
}

type CodeHandoffReceived struct {
	Have int64 `json:"have"`
}

type CodeHandoffOpenRequest struct {
	Grant          CodeHandoffGrant `json:"grant"`
	SHA256         string           `json:"sha256"`
	ManifestDigest string           `json:"manifest_digest"`
}

type CodeHandoffOpened struct {
	Path  string `json:"path"`
	Files int    `json:"files"`
}

// CodeHandoffCollectRequest closes the copy and packs its changes. DropIgnored accepts that files .gitignore leaves out
// are deleted with it; Rescue collects from a copy that expired or was revoked.
type CodeHandoffCollectRequest struct {
	ID          CodeHandoffID `json:"id"`
	DropIgnored bool          `json:"drop_ignored,omitempty"`
	Rescue      bool          `json:"rescue,omitempty"`
}

type CodeHandoffApplyRequest struct {
	Grant          CodeHandoffGrant `json:"grant"`
	SHA256         string           `json:"sha256"`
	ManifestDigest string           `json:"manifest_digest"`
}

// CodeHandoffApplied says the changes are stored in the source repository and read back. BaseMoved: the branch the
// repository had checked out no longer points at the commit that was sent.
type CodeHandoffApplied struct {
	Branch    string `json:"branch"`
	Commit    string `json:"commit"`
	Changed   int    `json:"changed"`
	BaseMoved bool   `json:"base_moved,omitempty"`
}

// CodeHandoffSealRequest stops the access to a copy without deleting it.
type CodeHandoffSealRequest struct {
	ID     CodeHandoffID `json:"id"`
	Reason string        `json:"reason"` // CodeHandoffExpired or CodeHandoffClosed
}

// CodeHandoffPurgeProof is why a copy may be deleted.
type CodeHandoffPurgeProof string

const (
	CodeHandoffPurgeReturned  CodeHandoffPurgeProof = "returned"  // the source stored ContentDigest
	CodeHandoffPurgeUnchanged CodeHandoffPurgeProof = "unchanged" // the node finds no change in it
	CodeHandoffPurgeDiscard   CodeHandoffPurgeProof = "discard"   // the owner gave the changes up
)

type CodeHandoffPurgeRequest struct {
	ID            CodeHandoffID         `json:"id"`
	Proof         CodeHandoffPurgeProof `json:"proof"`
	ContentDigest string                `json:"content_digest,omitempty"`
}

// CodeHandoffPurged is the result of a removal: Deleted only once the node looked again and nothing was there.
type CodeHandoffPurged struct {
	Deleted bool      `json:"deleted"`
	Files   int       `json:"files"`
	Bytes   int64     `json:"bytes"`
	At      time.Time `json:"at"`
}

// CodeHandoffPhase is where a node's copy stands.
type CodeHandoffPhase string

const (
	CodeHandoffReceiving CodeHandoffPhase = "receiving"
	CodeHandoffActive    CodeHandoffPhase = "active"
	CodeHandoffFrozen    CodeHandoffPhase = "frozen" // collected, waiting for the source to store it
	CodeHandoffSealed    CodeHandoffPhase = "sealed" // expired or revoked, its content kept
	CodeHandoffPurging   CodeHandoffPhase = "purging"
	CodeHandoffPurgedNow CodeHandoffPhase = "purged"
)

type CodeHandoffState struct {
	Phase CodeHandoffPhase `json:"phase"`
	Path  string           `json:"path,omitempty"`
	// Unreturned counts the paths that differ from what was sent and that the source does not have.
	Unreturned int `json:"unreturned,omitempty"`
	// Running counts the sessions that were told to stop and have not.
	Running int `json:"running,omitempty"`
}

// CodeHandoffModes are the permission modes a session may run in under an access level, the default first. A read-only
// session is enforced as such on top of its mode.
func CodeHandoffModes(a CodeHandoffAccess) []string {
	if a == CodeHandoffEdit {
		return []string{"default", "acceptEdits", "plan"}
	}
	return []string{"plan"}
}

// CodeHandoffModeAllowed reports whether a session under a may run in mode.
func CodeHandoffModeAllowed(a CodeHandoffAccess, mode string) bool {
	return slices.Contains(CodeHandoffModes(a), mode)
}
