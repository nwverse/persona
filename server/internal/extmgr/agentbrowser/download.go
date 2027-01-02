package agentbrowser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// MaxDownloadBytes is the size ceiling shared with extmgr browser downloads.
const MaxDownloadBytes = proto.MaxTerminalUploadBytes

// ValidDownloadFilename applies the exact filename hygiene used by extmgr browser downloads:
// a non-empty base name without path separators, NUL bytes or traversal segments.
func ValidDownloadFilename(name string) bool {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") || path.Base(name) != name {
		return false
	}
	for i := 0; i < len(name); i++ {
		if name[i] < 0x20 || name[i] == 0x7f {
			return false
		}
	}
	return true
}

// ValidateBrowserDownloadInfo verifies a non-agent browser download's metadata using the same
// filename hygiene, size ceiling and SHA-256 shape as agent downloads.
func ValidateBrowserDownloadInfo(info proto.BrowserDownloadInfo, filename string) error {
	if !ValidDownloadFilename(filename) || info.Name != filename || info.Path == "" {
		return errors.New("the browser machine returned invalid download metadata")
	}
	if info.Size < 0 || info.Size > MaxDownloadBytes {
		return errors.New("download size is outside the allowed ceiling")
	}
	if len(info.SHA256) != sha256.Size*2 {
		return errors.New("the browser machine returned an invalid download SHA-256")
	}
	if _, err := hex.DecodeString(info.SHA256); err != nil {
		return errors.New("the browser machine returned an invalid download SHA-256")
	}
	return nil
}

// ValidateDownloadInfo verifies the target machine's download metadata before any bytes move.
// taskSpace is the isolated agent-<hash>-<slot> namespace the file must come from.
func ValidateDownloadInfo(info proto.BrowserDownloadInfo, filename, taskSpace string) error {
	if !ValidDownloadFilename(filename) || info.Name != filename {
		return errors.New("download metadata does not name the requested file")
	}
	if info.Path == "" || !strings.HasPrefix(info.Path, "/") || path.Clean(info.Path) != info.Path {
		return errors.New("download metadata path is invalid")
	}
	if path.Base(info.Path) != filename || path.Base(path.Dir(info.Path)) != taskSpace {
		return errors.New("download metadata is outside the isolated agent task space")
	}
	if info.Size < 0 || info.Size > MaxDownloadBytes {
		return errors.New("download size is outside the allowed ceiling")
	}
	if len(info.SHA256) != sha256.Size*2 {
		return errors.New("download metadata has an invalid SHA-256 length")
	}
	if _, err := hex.DecodeString(info.SHA256); err != nil {
		return errors.New("download metadata has an invalid SHA-256")
	}
	return nil
}

// ValidateDownloadChunk verifies one chunk's range, length, EOF flag and immutable metadata.
func ValidateDownloadChunk(chunk proto.BrowserDownloadChunk, info proto.BrowserDownloadInfo, offset, length int64) error {
	if chunk.Name != info.Name || chunk.Offset != offset || chunk.Size != info.Size ||
		int64(len(chunk.Data)) != length || chunk.EOF != (offset+length == info.Size) {
		return fmt.Errorf("invalid download chunk at byte %d", offset)
	}
	return nil
}

// VerifyDownloadDigest checks the full transferred byte stream against the expected SHA-256.
func VerifyDownloadDigest(digest []byte, info proto.BrowserDownloadInfo) error {
	if !strings.EqualFold(hex.EncodeToString(digest), info.SHA256) {
		return errors.New("download changed during the transfer: size or SHA-256 mismatch")
	}
	return nil
}

// ValidateUploadedDownload verifies the caller machine's upload receipt against the expected
// metadata and the caller's authorized workspace bounds.
func ValidateUploadedDownload(uploaded proto.UploadedFile, info proto.BrowserDownloadInfo, workspaceRoot string) error {
	if uploaded.Path == "" || uploaded.Size != info.Size || !strings.EqualFold(uploaded.SHA256, info.SHA256) {
		return errors.New("the caller machine did not confirm the download's path, size and SHA-256")
	}
	if uploaded.Name != "" && uploaded.Name != info.Name {
		return errors.New("the caller machine confirmed a different filename")
	}
	if !WithinWorkspace(workspaceRoot, uploaded.Path) || path.Base(strings.ReplaceAll(uploaded.Path, "\\", "/")) != info.Name {
		return errors.New("the download landed outside the caller's authorized workspace bounds")
	}
	return nil
}

// NormalizeWorkspaceRoot validates an absolute caller workspace root and removes trailing separators.
func NormalizeWorkspaceRoot(root string) (string, error) {
	if root == "" || strings.ContainsAny(root, "\x00\r\n") {
		return "", errors.New("a valid workspace root is required")
	}
	norm := strings.ReplaceAll(root, "\\", "/")
	if !workspaceAbsolute(norm) {
		return "", errors.New("the workspace root must be absolute")
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg == "." || seg == ".." {
			return "", errors.New("the workspace root must not contain traversal segments")
		}
	}
	for strings.HasSuffix(norm, "/") && len(norm) > 1 {
		norm = strings.TrimSuffix(norm, "/")
	}
	if norm == "" {
		return "", errors.New("the workspace root must be absolute")
	}
	return joinStyle(root, norm), nil
}

func workspaceAbsolute(p string) bool {
	if strings.HasPrefix(p, "/") {
		return true
	}
	if len(p) >= 3 && p[1] == ':' && p[2] == '/' {
		c := p[0]
		return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
	}
	return false
}

func joinStyle(original, normalized string) string {
	if original == "" || strings.Contains(original, "\\") && !strings.Contains(original, "/") {
		return strings.ReplaceAll(normalized, "/", "\\")
	}
	return normalized
}

// WorkspaceDestination resolves a download filename into the caller's authorized workspace root.
func WorkspaceDestination(root, filename string) (string, error) {
	norm, err := NormalizeWorkspaceRoot(root)
	if err != nil {
		return "", err
	}
	if !ValidDownloadFilename(filename) {
		return "", errors.New("invalid download filename")
	}
	sep := "/"
	if strings.Contains(norm, "\\") && !strings.Contains(norm, "/") {
		sep = "\\"
	}
	base := strings.TrimRight(norm, "/\\")
	if base == "" {
		base = norm
	}
	dest := base + sep + filename
	if !WithinWorkspace(root, dest) {
		return "", errors.New("download destination escapes the caller's workspace bounds")
	}
	return dest, nil
}

// WithinWorkspace reports whether p is a strict descendant of root without traversal segments.
func WithinWorkspace(root, p string) bool {
	r, err := NormalizeWorkspaceRoot(root)
	if err != nil || p == "" || strings.ContainsAny(p, "\x00\r\n") {
		return false
	}
	r = strings.TrimRight(strings.ReplaceAll(r, "\\", "/"), "/")
	q := strings.ReplaceAll(p, "\\", "/")
	for _, seg := range strings.Split(q, "/") {
		if seg == ".." || seg == "." {
			return false
		}
	}
	if r == "" {
		r = ""
	}
	prefix := r + "/"
	if !strings.HasPrefix(q, prefix) {
		return false
	}
	rest := strings.TrimPrefix(q, prefix)
	if rest == "" || strings.HasPrefix(rest, "/") {
		return false
	}
	return true
}

// DownloadOps are the chunked transfer primitives shared by the agent download path.
type downloadOps struct {
	begin  func(ctx context.Context, name string, size int64, sha string) (uploadID string, chunkBytes int, shaOK, destOK bool, err error)
	chunk  func(ctx context.Context, offset, length int64) (proto.BrowserDownloadChunk, error)
	upload func(ctx context.Context, uploadID string, offset int64, data []byte) error
	end    func(ctx context.Context, uploadID, sha string) (proto.UploadedFile, error)
	abort  func(ctx context.Context, uploadID string)
}

// TransferDownload streams a download in chunks, verifies every chunk and the full SHA-256, then
// finishes and confirms the upload. Any mismatch aborts the upload and fails closed.
func transferDownload(ctx context.Context, info proto.BrowserDownloadInfo, ops downloadOps) (proto.UploadedFile, error) {
	if ops.begin == nil || ops.chunk == nil || ops.upload == nil || ops.end == nil {
		return proto.UploadedFile{}, errors.New("download transfer is unavailable")
	}
	uploadID, chunkBytes, shaOK, destOK, err := ops.begin(ctx, info.Name, info.Size, info.SHA256)
	if err != nil {
		return proto.UploadedFile{}, err
	}
	if uploadID == "" {
		return proto.UploadedFile{}, errors.New("the caller machine did not return an upload ID")
	}
	complete := false
	defer func() {
		if complete || ops.abort == nil {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		ops.abort(cleanup, uploadID)
	}()
	if !shaOK {
		return proto.UploadedFile{}, errors.New("update Persona Link on the caller machine to copy downloads with SHA-256 verification")
	}
	if !destOK {
		return proto.UploadedFile{}, errors.New("the caller machine cannot write to the authorized workspace destination")
	}
	limit := min(proto.FileDownloadChunkBytes, proto.UploadChunkBytes)
	if chunkBytes > 0 {
		limit = min(limit, chunkBytes)
	}
	if limit <= 0 {
		return proto.UploadedFile{}, errors.New("the caller machine returned an invalid chunk size")
	}
	digest := sha256.New()
	var offset int64
	for offset < info.Size {
		length := min(int64(limit), info.Size-offset)
		chunk, err := ops.chunk(ctx, offset, length)
		if err != nil {
			return proto.UploadedFile{}, err
		}
		if err := ValidateDownloadChunk(chunk, info, offset, length); err != nil {
			return proto.UploadedFile{}, err
		}
		if err := ops.upload(ctx, uploadID, offset, chunk.Data); err != nil {
			return proto.UploadedFile{}, err
		}
		digest.Write(chunk.Data)
		offset += int64(len(chunk.Data))
	}
	if offset != info.Size {
		return proto.UploadedFile{}, errors.New("download ended before its declared size")
	}
	if err := VerifyDownloadDigest(digest.Sum(nil), info); err != nil {
		return proto.UploadedFile{}, err
	}
	uploaded, err := ops.end(ctx, uploadID, info.SHA256)
	if err != nil {
		return proto.UploadedFile{}, err
	}
	if uploaded.Size != info.Size || !strings.EqualFold(uploaded.SHA256, info.SHA256) {
		return proto.UploadedFile{}, errors.New("the caller machine did not confirm the download's size and SHA-256")
	}
	complete = true
	return uploaded, nil
}
