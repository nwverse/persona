package extwire

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path"
	"strings"

	"github.com/nwverse/persona/server/internal/wireids"
)

type PageDigest string
type PageRevision string
type WebBundlePageID string
type WebBundleInstallID string
type WebBundleActivationID string
type WebBundleTier string

const (
	WebBundleStatic     WebBundleTier = "static"
	WebBundlePrivileged WebBundleTier = "privileged"
)

func (d PageDigest) Valid() bool {
	if len(d) != sha256.Size*2 || string(d) != strings.ToLower(string(d)) {
		return false
	}
	_, err := hex.DecodeString(string(d))
	return err == nil
}

// PageSnapshotRef addresses a slot owned by one owner and one manager. The
// current install is resolved by the Hub, independently of the public page name.
type PageSnapshotRef struct {
	Owner       string              `json:"owner"`
	Manager     string              `json:"manager"`
	ExtensionID wireids.ExtensionID `json:"extension_id"`
	PageID      WebBundlePageID     `json:"page_id"`
}

func (r PageSnapshotRef) Valid() bool {
	for _, id := range []string{r.Owner, r.Manager, string(r.ExtensionID), string(r.PageID)} {
		if id == "" || len(id) > 256 || strings.ContainsAny(id, "/\x00\r\n") {
			return false
		}
	}
	return true
}

type PageSnapshotIdentity struct {
	PageSnapshotRef
	InstallID WebBundleInstallID `json:"install_id"`
}

type PageSnapshotFile struct {
	Path   string     `json:"path"`
	SHA256 PageDigest `json:"sha256"`
	Bytes  int        `json:"bytes"`
}

type StaticScanSummary struct {
	Findings []string `json:"findings"`
}

type PageFileChange struct {
	Path   string     `json:"path"`
	Before PageDigest `json:"before,omitempty"`
	After  PageDigest `json:"after,omitempty"`
}

// PageSnapshot is the sealed output of the server package verifier. Digest is
// its canonical digest over the identity, tier, entry, manifest, action contract,
// and the privileged backend artifact. The Hub assigns the activation and
// revision. Publisher is populated only by the verified market-signature path.
type PageSnapshot struct {
	Identity              PageSnapshotIdentity `json:"identity"`
	Digest                PageDigest           `json:"digest"`
	Tier                  WebBundleTier        `json:"tier"`
	Entry                 string               `json:"entry"`
	Files                 []PageSnapshotFile   `json:"files"`
	Contents              map[string][]byte    `json:"contents"`
	ActionContract        json.RawMessage      `json:"action_contract"`
	BackendArtifactDigest PageDigest           `json:"backend_artifact_digest,omitempty"`
	Permissions           json.RawMessage      `json:"permissions,omitempty"`
	StaticScanSummary     StaticScanSummary    `json:"static_scan_summary"`
	UpgradeDiff           []PageFileChange     `json:"upgrade_diff"`
	Publisher             string               `json:"verified_publisher,omitempty"`
}

func (s PageSnapshot) Valid() bool {
	actions := bytes.TrimSpace(s.ActionContract)
	validActions := json.Valid(actions) && (actions[0] == '{' || actions[0] == '[' || s.Tier == WebBundleStatic && bytes.Equal(actions, []byte("null")))
	return s.Identity.PageSnapshotRef.Valid() && s.Identity.InstallID != "" && len(s.Identity.InstallID) <= 256 &&
		s.Digest.Valid() && (s.Tier == WebBundleStatic && s.BackendArtifactDigest == "" ||
		s.Tier == WebBundlePrivileged && s.BackendArtifactDigest.Valid()) &&
		validActions && (len(s.Permissions) == 0 || json.Valid(s.Permissions))
}

// CompleteFiles checks that every manifest entry is available byte-for-byte to
// the reviewer and that the manifest includes the entry point.
func (s PageSnapshot) CompleteFiles() bool {
	if len(s.Files) != len(s.Contents) {
		return false
	}
	entry := false
	seen := make(map[string]bool, len(s.Files))
	for _, f := range s.Files {
		if f.Path == "" || f.Path == "." || f.Path == ".." || path.Clean(f.Path) != f.Path ||
			strings.HasPrefix(f.Path, "../") || path.IsAbs(f.Path) || strings.ContainsAny(f.Path, "\\\x00") || seen[f.Path] {
			return false
		}
		seen[f.Path] = true
		contents, ok := s.Contents[f.Path]
		if !ok || len(contents) != f.Bytes {
			return false
		}
		sum := sha256.Sum256(contents)
		if PageDigest(hex.EncodeToString(sum[:])) != f.SHA256 {
			return false
		}
		entry = entry || f.Path == s.Entry
	}
	return entry
}

type PageSnapshotActivation struct {
	ActivationID WebBundleActivationID `json:"activation_id"`
	PageRevision PageRevision          `json:"page_revision"`
}

// Publish replaces the expected activation. A new installation, changed digest
// or explicit rollback gets a new activation even if a historic digest returns.
type WebBundlePublish struct {
	Snapshot           PageSnapshot          `json:"snapshot"`
	PreviousActivation WebBundleActivationID `json:"previous_activation,omitempty"`
}

type WebBundleRetire struct {
	Ref          PageSnapshotRef       `json:"ref"`
	ActivationID WebBundleActivationID `json:"activation_id"`
}
