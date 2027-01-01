package contextbudget_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/assistant/logicalhistory/contextbudget"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestStandInLKG100RoundsKeepAuthorizedSection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b contextbudget.Book
		oldStanding := standingBlock("old rule alpha")
		cachedStanding := standingBlock("cached rule beta", "cached rule gamma")
		before, after := "- Tasks: keep before", "- Notes: keep after"
		seedStandingSnapshot(t, &b, "mac", "s-lkg-100", before, oldStanding, after)

		release := make(chan struct{})
		var cacheOnlyCalls atomic.Int64
		read := func(ctx context.Context) (any, bool, error) {
			contextbudget.AuthorizedWithStandingLKG(ctx, func(rctx context.Context) string {
				if assistantwire.MemoryReadFlagsOf(rctx).LKGOnly {
					cacheOnlyCalls.Add(1)
					return memrecall.ReportStandingScoped(rctx, cachedStanding, "qa-scope", false)
				}
				<-release
				return ""
			})
			<-release
			return assistantwire.ContextResult{Text: "- Tasks: late"}, true, nil
		}

		for round := range 100 {
			res, _ := ask(t, &b, "mac", "s-lkg-100", read)
			if !strings.Contains(res.Text, cachedStanding) || strings.Contains(res.Text, oldStanding) {
				t.Fatalf("round %d did not replace old standing with the valid LKG section:\n%s", round, res.Text)
			}
			if !strings.Contains(res.Text, before) || !strings.Contains(res.Text, after) {
				t.Fatalf("round %d changed non-standing background:\n%s", round, res.Text)
			}
		}
		if got := cacheOnlyCalls.Load(); got != 100 {
			t.Fatalf("cache-only resolver calls = %d, want 100", got)
		}
		close(release)
		synctest.Wait()
	})
}

func TestStandInInvalidLKG100RoundsStripOldSection(t *testing.T) {
	for _, mode := range []string{"unconfirmed_empty", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var b contextbudget.Book
				oldStanding := standingBlock("withdrawn rule alpha", "withdrawn rule beta")
				before, after := "- Tasks: keep before", "- Notes: keep after"
				seedStandingSnapshot(t, &b, "mac", "s-lkg-invalid-"+mode, before, oldStanding, after)

				release := make(chan struct{})
				read := func(ctx context.Context) (any, bool, error) {
					contextbudget.AuthorizedWithStandingLKG(ctx, func(rctx context.Context) string {
						if assistantwire.MemoryReadFlagsOf(rctx).LKGOnly {
							if mode == "timeout" {
								<-rctx.Done()
								return ""
							}
							return memrecall.ReportStanding(rctx, "", false)
						}
						<-release
						return ""
					})
					<-release
					return assistantwire.ContextResult{Text: "- Tasks: late"}, true, nil
				}

				for round := range 100 {
					res, _ := ask(t, &b, "mac", "s-lkg-invalid-"+mode, read)
					if strings.Contains(res.Text, oldStanding) {
						t.Fatalf("round %d retained withdrawn standing:\n%s", round, res.Text)
					}
					if !strings.Contains(res.Text, before) || !strings.Contains(res.Text, after) {
						t.Fatalf("round %d changed non-standing background:\n%s", round, res.Text)
					}
				}
				close(release)
				synctest.Wait()
			})
		})
	}
}
