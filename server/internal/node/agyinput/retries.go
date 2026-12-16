package agyinput

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agypromptnotice"
)

// RetriesFileName is the companion's bounded list of automatic prompt-retry markers.
const RetriesFileName = ".persona-prompt-retries"

const (
	maxRetryBytes   = 64 << 10
	maxRetryEntries = 64
	maxRetryInput   = 1_000_000
	maxRetryTime    = 8.64e15
)

const (
	retryStepOther = iota
	retryStepInput
	retryStepWork
	retryStepError
)

var (
	reTransient401Code   = lazyre.New(`\b401\b`)
	reTransient401Status = lazyre.New(`(?i)\bUNAUTHENTICATED\b`)
	reTransient401Msg    = lazyre.New(`(?i)missing (?:the )?(?:required )?(?:authentication |auth )?credentials?\b`)
	reSignedOut          = lazyre.New(`(?i)\b(?:signed out|logged out|not signed in|not logged in|(?:log|sign)[ -]?in required|please (?:sign|log)[ -]?in|invalid_grant|re-?authenticat\w*|refresh[ _-]?token\b.*\b(?:expired|revoked|invalid)|(?:expired|revoked|invalid) refresh[ _-]?token|revoked\b.*\b(?:log[ -]?in|credentials?))\b`)
)

// RetryStep describes one transcript step for retry deduplication.
type RetryStep struct {
	index        int
	kind         int
	createdAt    string
	steered      bool
	textHash     string
	transient401 bool
}

// ClassifyRetryStep builds a retry descriptor from raw Antigravity transcript step fields.
func ClassifyRetryStep(index int, stepType, source, status, createdAt, errText, content, clientMsgID string, hasTools, stepSteered bool, steered *Steered) RetryStep {
	switch {
	case stepType == "USER_INPUT" && (source == "" || source == "USER_EXPLICIT"):
		cmp := agypromptnotice.ComparableText(compat.StripAgyCompactionRecovery(compat.CleanAgyUserText(content)))
		sum := sha256.Sum256([]byte(cmp))
		return RetryStep{
			index:     index,
			kind:      retryStepInput,
			createdAt: createdAt,
			steered:   stepSteered || steered.MatchesClientMsgID(clientMsgID),
			textHash:  hex.EncodeToString(sum[:]),
		}
	case stepType == "GENERIC" || stepType == "CHECKPOINT" || hasTools ||
		(stepType == "PLANNER_RESPONSE" && (strings.TrimSpace(content) != "" || agypromptnotice.PlannerFailure(status, errText, content).Kind() != "")):
		return RetryStep{index: index, kind: retryStepWork, createdAt: createdAt}
	case stepType == "ERROR_MESSAGE":
		return RetryStep{
			index:        index,
			kind:         retryStepError,
			createdAt:    createdAt,
			transient401: IsTransient401Error(errText, content),
		}
	default:
		return RetryStep{index: index, kind: retryStepOther, createdAt: createdAt}
	}
}

// IsTransient401Error reports whether an ERROR_MESSAGE step matches the companion's retryable transient 401 wording.
func IsTransient401Error(errText, content string) bool {
	text := errText + " " + content
	return reTransient401Code.MatchString(text) &&
		reTransient401Status.MatchString(text) &&
		reTransient401Msg.MatchString(text) &&
		!reSignedOut.MatchString(text)
}

type retryEntry struct {
	base       int
	inputCount int
	textHash   string
	startedAt  float64
	retriedAt  float64
	endedAt    float64
	hasEndedAt bool
}

// Retries matches automatic prompt-retry duplicates persisted by the Antigravity companion.
type Retries struct {
	entries []retryEntry
}

// StatRetries returns the retry marker file's regular-file info for cache invalidation, or nil when absent or unsafe.
func StatRetries(root *os.Root) os.FileInfo {
	if root == nil {
		return nil
	}
	info, err := root.Lstat(RetriesFileName)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	return info
}

type retryEntryJSON struct {
	Base       *int     `json:"base"`
	InputCount *int     `json:"inputCount"`
	TextHash   string   `json:"textHash"`
	StartedAt  *float64 `json:"startedAt"`
	RetriedAt  *float64 `json:"retriedAt"`
	EndedAt    *float64 `json:"endedAt"`
}

func validRetryTime(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= maxRetryTime
}

// ReadRetries loads the companion's retry marker receipt file from an already-rooted conversation directory.
func ReadRetries(root *os.Root) *Retries {
	if root == nil {
		return nil
	}
	info := StatRetries(root)
	if info == nil || info.Size() <= 0 || info.Size() > maxRetryBytes {
		return nil
	}
	raw, err := root.ReadFile(RetriesFileName)
	if err != nil || len(raw) == 0 || len(raw) > maxRetryBytes {
		return nil
	}
	var file struct {
		Version int               `json:"version"`
		Retries []json.RawMessage `json:"retries"`
	}
	if json.Unmarshal(raw, &file) != nil || file.Version != 1 || len(file.Retries) > maxRetryEntries {
		return nil
	}
	entries := make([]retryEntry, 0, len(file.Retries))
	for _, item := range file.Retries {
		var parsed retryEntryJSON
		if json.Unmarshal(item, &parsed) != nil || parsed.Base == nil || parsed.InputCount == nil ||
			parsed.StartedAt == nil || parsed.RetriedAt == nil {
			continue
		}
		if *parsed.Base < -1 || *parsed.Base > maxRetryInput ||
			*parsed.InputCount <= 0 || *parsed.InputCount > maxRetryInput ||
			!validRetryTime(*parsed.StartedAt) || !validRetryTime(*parsed.RetriedAt) {
			continue
		}
		hasEndedAt := parsed.EndedAt != nil
		var endedAt float64
		if hasEndedAt {
			if !validRetryTime(*parsed.EndedAt) {
				continue
			}
			endedAt = *parsed.EndedAt
		}
		hash := strings.ToLower(parsed.TextHash)
		if len(hash) != sha256.Size*2 {
			continue
		}
		if _, err := hex.DecodeString(hash); err != nil {
			continue
		}
		entries = append(entries, retryEntry{
			base:       *parsed.Base,
			inputCount: *parsed.InputCount,
			textHash:   hash,
			startedAt:  *parsed.StartedAt,
			retriedAt:  *parsed.RetriedAt,
			endedAt:    endedAt,
			hasEndedAt: hasEndedAt,
		})
	}
	if len(entries) == 0 {
		return nil
	}
	return &Retries{entries: entries}
}

func atOrAfterMs(at, bound float64) bool {
	if math.Mod(at, 1000) == 0 {
		bound = math.Floor(bound/1000) * 1000
	}
	return at >= bound
}

func parseStepTimeMs(raw string) (float64, bool) {
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil || parsed.IsZero() {
		return 0, false
	}
	return float64(parsed.UnixMilli()), true
}

// Hidden returns a boolean slice marking which steps should be hidden as companion-confirmed retry duplicates
// (or pre-retry transient 401 ERROR_MESSAGE steps), matching prompt-session.ts withoutRetriedInputs.
// Returns nil when no steps are hidden.
func (r *Retries) Hidden(steps []RetryStep) []bool {
	if r == nil || len(r.entries) == 0 || len(steps) == 0 {
		return nil
	}
	var hidden []bool
	markHidden := func(i int) {
		if hidden == nil {
			hidden = make([]bool, len(steps))
		}
		hidden[i] = true
	}
	for _, retry := range r.entries {
		inputs := 0
		first := false
		for i, step := range steps {
			if hidden != nil && hidden[i] {
				continue
			}
			isInput := step.kind == retryStepInput
			if isInput {
				inputs++
			}
			if step.index <= retry.base || inputs < retry.inputCount {
				continue
			}
			atMs, hasAt := parseStepTimeMs(step.createdAt)
			if hasAt && (!atOrAfterMs(atMs, retry.startedAt) || (retry.hasEndedAt && atMs > retry.endedAt)) {
				break
			}
			if isInput {
				if step.steered || step.textHash != retry.textHash {
					break
				}
				if first {
					if hasAt && atOrAfterMs(atMs, retry.retriedAt) {
						markHidden(i)
					}
					break
				}
				first = true
				continue
			}
			switch step.kind {
			case retryStepWork:
				goto nextRetry
			case retryStepError:
				if hasAt && atMs <= retry.retriedAt && step.transient401 {
					markHidden(i)
				} else {
					goto nextRetry
				}
			}
		}
	nextRetry:
	}
	return hidden
}
