package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLauncherHealthUsageLimitDoesNotProbeFreshEvidence(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	ctx := context.Background()
	line, reset := sessionLimitLine(3 * time.Hour)
	s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: line, Kind: models.ErrKindUsageLimit, ResetsAt: &reset, Source: models.HealthSourceSession})
	delete(f.checks, "l4/work")
	s.models().RecordStartSuccess(ctx, "l4", "work")
	if r, bad := s.models().LauncherUnusableNow(ctx, "l4", "work"); !bad || r.Kind != models.ErrKindUsageLimit {
		t.Fatalf("fresh limit or terminal start was treated as recovery: %+v, unusable=%v", r, bad)
	}
	if n := checkedCount(f, "l4/work"); n != 0 {
		t.Fatalf("fresh usage limit ran %d probes", n)
	}
}

func TestLauncherHealthQuotaRecoveryCadenceBeforeReset(t *testing.T) {
	for _, knownReset := range []bool{false, true} {
		t.Run(fmt.Sprintf("reset-known-%v", knownReset), func(t *testing.T) {
			s, f := launcherHealthHub(t)
			f.hello.Agents.LauncherHealth.Enabled = nil
			ctx := context.Background()
			var reset *time.Time
			if knownReset {
				at := time.Now().Add(48 * time.Hour)
				reset = &at
			}
			s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "usage limit reached", Kind: models.ErrKindUsageLimit, ResetsAt: reset, Source: models.HealthSourceSession})
			f.checks["l4/work"] = proto.LauncherCheck{Error: "usage limit reached"}
			s.models().HealthRound(ctx, true)
			if checkedCount(f, "l4/work") != 0 {
				t.Fatal("fresh failure was reprobed immediately")
			}
			editHealth(s, "l4", "work", func(r *models.LauncherHealth) { r.CheckedAt = time.Now().Add(-models.HealthQuotaRecheck - time.Second) })
			s.models().HealthRound(ctx, true)
			if checkedCount(f, "l4/work") != 1 || healthState(s, "l4", "work").Kind != models.ErrKindUsageLimit {
				t.Fatal("due quota failure was not rechecked/retained")
			}
			s.models().HealthRound(ctx, true)
			if checkedCount(f, "l4/work") != 1 {
				t.Fatal("failure was reprobed within the recovery interval")
			}
			delete(f.checks, "l4/work")
			editHealth(s, "l4", "work", func(r *models.LauncherHealth) { r.CheckedAt = time.Now().Add(-models.HealthQuotaRecheck - time.Second) })
			s.models().HealthRound(ctx, true)
			if checkedCount(f, "l4/work") != 2 || healthState(s, "l4", "work").State != models.HealthOK {
				t.Fatal("successful check did not correct quota before its reset")
			}
		})
	}
}
