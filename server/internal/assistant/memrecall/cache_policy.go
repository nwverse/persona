package memrecall

import (
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memorycontrols"
)

// cacheCommitGuardEnabled opts into rejecting reads whose generation or
// invalidation token changed before commit. Both gates are required; unset or
// non-"1" values preserve the original BatchCache behavior.
func cacheCommitGuardEnabled() bool {
	return memorycontrols.ParseLegacyEnv(os.Getenv).CacheGuard()
}

const (
	// CacheFresh is how long a healthy memory-extension batch is reused before a
	// background refresh runs.
	CacheFresh = time.Minute
	// CacheRetryBase is the initial retry interval after a failed memory-extension read.
	CacheRetryBase = 10 * time.Second
	// CacheRetryMax caps the exponential retry backoff (10s -> 20s -> 30s).
	CacheRetryMax = 30 * time.Second
	// CacheStaleMax is the longest a previous good batch is served stale while refresh
	// reads continue to fail on the same generation.
	CacheStaleMax = 15 * time.Minute
)

// RetryBackoff returns the bounded exponential retry interval for consecutive failures:
// 1st failure -> 10s, 2nd -> 20s, 3rd and beyond -> 30s.
func RetryBackoff(failures int) time.Duration {
	switch {
	case failures <= 1:
		return CacheRetryBase
	case failures == 2:
		return 2 * CacheRetryBase
	default:
		return CacheRetryMax
	}
}

// CacheRefreshWindow returns the refresh interval for the current cache state:
// CacheFresh when healthy, or RetryBackoff(failures) after a failed read.
func CacheRefreshWindow(failed bool, failures int) time.Duration {
	if !failed {
		return CacheFresh
	}
	return RetryBackoff(failures)
}

// CacheShouldKeepStale reports whether a failed read may keep the previous non-empty
// good batch, including across configuration generation changes, until a new generation
// answers successfully or CacheStaleMax has elapsed since the outage began. sameGen is
// retained at the call boundary to make the cross-generation behavior explicit.
func CacheShouldKeepStale(sameGen, hasPrevBatch bool, staleSince, now time.Time) bool {
	_ = sameGen
	return hasPrevBatch && !staleSince.IsZero() && now.Sub(staleSince) <= CacheStaleMax
}

// CacheStaleExpired reports whether a retained batch during ongoing failures has exceeded
// CacheStaleMax since the first failure and must be cleared to avoid unbounded staleness.
func CacheStaleExpired(failed bool, staleSince, now time.Time) bool {
	return failed && !staleSince.IsZero() && now.Sub(staleSince) > CacheStaleMax
}
