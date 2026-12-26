package nodeupdate

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// LegacyMaxSize is the 256 MiB executable cap enforced by pre-#35419 nodes.
	LegacyMaxSize = 256 << 20

	// LegacyInvalidBeginError is the opaque error returned by pre-#35495 nodes when
	// node.update.begin rejects size, sha256, or version.
	LegacyInvalidBeginError = "invalid node executable size, sha256, or version"

	// CodeBootstrapSizeCliff is the stable diagnostic code identifying a pre-#35419
	// node rejecting a >256 MiB executable over RPC node.update.begin.
	CodeBootstrapSizeCliff = "node_update_bootstrap_size_cliff"
)

// ValidBeginMetadata reports whether p carries a syntactically valid SHA-256 digest
// and non-empty version within the protocol length bound.
func ValidBeginMetadata(p proto.NodeUpdateBeginParams) bool {
	sum, err := hex.DecodeString(p.SHA256)
	if err != nil || len(sum) != sha256.Size {
		return false
	}
	return strings.TrimSpace(p.Version) != "" && len(p.Version) <= 256
}

// IsBootstrapSizeCliff reports whether err from node.update.begin proves the target
// node enforces a legacy (<=256 MiB) executable size cap that rejects p.
//
// It returns (limitBytes, true) for:
//   - explicit post-#35495 size-limit rejections whose reported maximum is <= LegacyMaxSize
//     (and strictly less than p.Size);
//   - the opaque pre-#35495 rejection when LegacyMaxSize < p.Size <= MaxSize and p carries
//     valid sha256 and version metadata, so size is the only failing Begin check.
//
// Ordinary sha256/version errors, <=256 MiB packages, and >512 MiB packages rejected by
// post-#35419 nodes return (0, false).
func IsBootstrapSizeCliff(p proto.NodeUpdateBeginParams, err error) (int64, bool) {
	if err == nil || p.Size <= LegacyMaxSize {
		return 0, false
	}
	msg := err.Error()
	if strings.Contains(msg, "invalid node executable size:") && strings.Contains(msg, "exceeds the maximum") {
		if limit, ok := parseExceedsMaximumBytes(msg); ok {
			if limit <= LegacyMaxSize && p.Size > limit {
				return limit, true
			}
			return 0, false
		}
		if p.Size <= MaxSize {
			return LegacyMaxSize, true
		}
		return 0, false
	}
	if strings.Contains(msg, LegacyInvalidBeginError) && p.Size <= MaxSize && ValidBeginMetadata(p) {
		return LegacyMaxSize, true
	}
	return 0, false
}

func parseExceedsMaximumBytes(msg string) (int64, bool) {
	const marker = "exceeds the maximum "
	_, rest, ok := strings.Cut(msg, marker)
	if !ok {
		return 0, false
	}
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0, false
	}
	n, err := strconv.ParseInt(rest[:end], 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}
