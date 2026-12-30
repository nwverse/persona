package nodeupdate

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestIsBootstrapSizeCliffCases(t *testing.T) {
	validSHA := strings.Repeat("a", 64)
	validParams := func(size int64) proto.NodeUpdateBeginParams {
		return proto.NodeUpdateBeginParams{
			Size:    size,
			SHA256:  validSHA,
			Version: "v2026.12.26-abc123",
		}
	}

	cases := []struct {
		name      string
		params    proto.NodeUpdateBeginParams
		err       error
		wantOK    bool
		wantLimit int64
	}{
		{
			name:      "legacy-opaque-error-just-above-256m",
			params:    validParams(LegacyMaxSize + 1),
			err:       errors.New(LegacyInvalidBeginError),
			wantOK:    true,
			wantLimit: LegacyMaxSize,
		},
		{
			name:      "legacy-opaque-error-observed-257m-wrapped-rpc",
			params:    validParams(270_000_288),
			err:       errors.New("internal: " + LegacyInvalidBeginError),
			wantOK:    true,
			wantLimit: LegacyMaxSize,
		},
		{
			name:      "legacy-opaque-error-at-512m-upper-bound",
			params:    validParams(MaxSize),
			err:       errors.New(LegacyInvalidBeginError),
			wantOK:    true,
			wantLimit: LegacyMaxSize,
		},
		{
			name:      "detailed-256m-error",
			params:    validParams(270_000_288),
			err:       errors.New("invalid node executable size: 270000288 bytes (257.49 MiB) exceeds the maximum 268435456 bytes (256 MiB)"),
			wantOK:    true,
			wantLimit: LegacyMaxSize,
		},
		{
			name:   "detailed-512m-error-is-not-256m-cliff",
			params: validParams(MaxSize + 1024),
			err:    errors.New("invalid node executable size: 536871936 bytes (512.00 MiB) exceeds the maximum 536870912 bytes (512 MiB)"),
			wantOK: false,
		},
		{
			name:   "legacy-opaque-error-at-exact-256m-not-cliff",
			params: validParams(LegacyMaxSize),
			err:    errors.New(LegacyInvalidBeginError),
			wantOK: false,
		},
		{
			name:   "legacy-opaque-error-small-binary-not-cliff",
			params: validParams(84_828_320),
			err:    errors.New(LegacyInvalidBeginError),
			wantOK: false,
		},
		{
			name:   "legacy-opaque-error-above-512m-not-256m-cliff",
			params: validParams(MaxSize + 1),
			err:    errors.New(LegacyInvalidBeginError),
			wantOK: false,
		},
		{
			name:   "legacy-opaque-error-with-bad-sha256-not-cliff",
			params: proto.NodeUpdateBeginParams{Size: LegacyMaxSize + 4096, SHA256: "not-hex", Version: "v1"},
			err:    errors.New(LegacyInvalidBeginError),
			wantOK: false,
		},
		{
			name:   "legacy-opaque-error-with-empty-version-not-cliff",
			params: proto.NodeUpdateBeginParams{Size: LegacyMaxSize + 4096, SHA256: validSHA, Version: "   "},
			err:    errors.New(LegacyInvalidBeginError),
			wantOK: false,
		},
		{
			name:   "legacy-opaque-error-with-too-long-version-not-cliff",
			params: proto.NodeUpdateBeginParams{Size: LegacyMaxSize + 4096, SHA256: validSHA, Version: strings.Repeat("v", 257)},
			err:    errors.New(LegacyInvalidBeginError),
			wantOK: false,
		},
		{
			name:   "post-35495-hash-or-version-error-not-cliff",
			params: validParams(270_000_288),
			err:    errors.New("invalid node executable sha256 or version"),
			wantOK: false,
		},
		{
			name:   "non-positive-size-error-not-cliff",
			params: validParams(270_000_288),
			err:    errors.New("invalid node executable size: size must be greater than zero"),
			wantOK: false,
		},
		{
			name:   "busy-update-in-progress-not-cliff",
			params: validParams(270_000_288),
			err:    errors.New("another node update is in progress"),
			wantOK: false,
		},
		{
			name:   "nil-error-not-cliff",
			params: validParams(270_000_288),
			err:    nil,
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			limit, ok := IsBootstrapSizeCliff(tc.params, tc.err)
			if ok != tc.wantOK || limit != tc.wantLimit {
				t.Fatalf("IsBootstrapSizeCliff(%+v, %v) = (%d, %v), want (%d, %v)",
					tc.params, tc.err, limit, ok, tc.wantLimit, tc.wantOK)
			}
		})
	}
}

func TestBootstrapSizeCliffClassifierProperties(t *testing.T) {
	validSHA := strings.Repeat("b", 64)

	t.Run("size-within-legacy-cap-never-triggers", rapid.MakeCheck(func(t *rapid.T) {
		size := rapid.Int64Range(-1024, LegacyMaxSize).Draw(t, "size")
		errMsg := rapid.SampledFrom([]string{
			LegacyInvalidBeginError,
			"invalid node executable size: 1 bytes (0.00 MiB) exceeds the maximum 268435456 bytes (256 MiB)",
			"invalid node executable sha256 or version",
			"another node update is in progress",
		}).Draw(t, "errMsg")
		p := proto.NodeUpdateBeginParams{Size: size, SHA256: validSHA, Version: "v1"}
		if limit, ok := IsBootstrapSizeCliff(p, errors.New(errMsg)); ok || limit != 0 {
			t.Fatalf("size=%d err=%q classified as (%d, %v), want (0, false)", size, errMsg, limit, ok)
		}
	}))

	t.Run("legacy-error-in-256m-to-512m-with-valid-metadata-always-triggers", rapid.MakeCheck(func(t *rapid.T) {
		size := rapid.Int64Range(LegacyMaxSize+1, MaxSize).Draw(t, "size")
		version := rapid.StringMatching(`[A-Za-z0-9][A-Za-z0-9._-]{0,40}`).Draw(t, "version")
		sha := rapid.StringMatching(`[0-9a-fA-F]{64}`).Draw(t, "sha")
		prefix := rapid.SampledFrom([]string{"", "internal: ", "rpc error: "}).Draw(t, "prefix")
		p := proto.NodeUpdateBeginParams{Size: size, SHA256: sha, Version: version}
		limit, ok := IsBootstrapSizeCliff(p, errors.New(prefix+LegacyInvalidBeginError))
		if !ok || limit != LegacyMaxSize {
			t.Fatalf("size=%d version=%q classified as (%d, %v), want (%d, true)", size, version, limit, ok, LegacyMaxSize)
		}
	}))

	t.Run("invalid-metadata-never-triggers-on-legacy-opaque-error", rapid.MakeCheck(func(t *rapid.T) {
		size := rapid.Int64Range(LegacyMaxSize+1, MaxSize).Draw(t, "size")
		badKind := rapid.IntRange(0, 2).Draw(t, "badKind")
		p := proto.NodeUpdateBeginParams{Size: size, SHA256: validSHA, Version: "v1"}
		switch badKind {
		case 0:
			p.SHA256 = rapid.SampledFrom([]string{"", "deadbeef", strings.Repeat("g", 64)}).Draw(t, "badSHA")
		case 1:
			p.Version = rapid.SampledFrom([]string{"", " ", "\t\n"}).Draw(t, "emptyVersion")
		case 2:
			p.Version = strings.Repeat("x", rapid.IntRange(257, 300).Draw(t, "longLen"))
		}
		if limit, ok := IsBootstrapSizeCliff(p, errors.New(LegacyInvalidBeginError)); ok || limit != 0 {
			t.Fatalf("invalid metadata %+v classified as (%d, %v), want (0, false)", p, limit, ok)
		}
	}))

	t.Run("detailed-size-error-honors-reported-limit", rapid.MakeCheck(func(t *rapid.T) {
		reportedLimit := rapid.Int64Range(64<<20, MaxSize).Draw(t, "reportedLimit")
		size := rapid.Int64Range(LegacyMaxSize+1, MaxSize+(64<<20)).Draw(t, "size")
		msg := fmt.Sprintf("invalid node executable size: %d bytes (%.2f MiB) exceeds the maximum %d bytes (%d MiB)",
			size, float64(size)/(1<<20), reportedLimit, reportedLimit>>20)
		p := proto.NodeUpdateBeginParams{Size: size, SHA256: validSHA, Version: "v1"}
		limit, ok := IsBootstrapSizeCliff(p, errors.New(msg))
		wantOK := reportedLimit <= LegacyMaxSize && size > reportedLimit
		if ok != wantOK {
			t.Fatalf("size=%d reportedLimit=%d -> (%d, %v), want ok=%v", size, reportedLimit, limit, ok, wantOK)
		}
		if wantOK && limit != reportedLimit {
			t.Fatalf("limit = %d, want %d", limit, reportedLimit)
		}
	}))

	t.Run("ordinary-non-size-errors-never-trigger", rapid.MakeCheck(func(t *rapid.T) {
		size := rapid.Int64Range(LegacyMaxSize+1, MaxSize).Draw(t, "size")
		errMsg := rapid.SampledFrom([]string{
			"invalid node executable sha256 or version",
			"invalid node executable size: size must be greater than zero",
			"another node update is in progress",
			"node already runs the target version",
			"unsupported node update encoding \"zstd\"",
			"context deadline exceeded",
		}).Draw(t, "errMsg")
		p := proto.NodeUpdateBeginParams{Size: size, SHA256: validSHA, Version: "v1"}
		if limit, ok := IsBootstrapSizeCliff(p, errors.New(errMsg)); ok || limit != 0 {
			t.Fatalf("non-size error %q at size=%d classified as (%d, %v), want (0, false)", errMsg, size, limit, ok)
		}
	}))
}
