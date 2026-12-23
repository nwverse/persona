package inboxtranslate

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestBackgroundTargetsReuseReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const reuseFor = 30 * time.Second
		c := New(fakeHost{platformtest.NewBase(t)})
		languages := []string{"ja", "zh-Hans"}
		calls := 0
		var readErr error
		fetch := func(_ context.Context, params assistantwire.InboxConfigParams) (assistantwire.InboxConfig, error) {
			calls++
			if !params.Cached || !params.Translate {
				t.Errorf("background config params = %+v; want cached settings and translation targets", params)
			}
			return assistantwire.InboxConfig{Translate: languages}, readErr
		}
		check := func(enabled bool, want []string, wantCalls int) {
			t.Helper()
			if got := c.BackgroundTargets(t.Context(), enabled, reuseFor, fetch); !slices.Equal(got, want) || calls != wantCalls {
				t.Fatalf("enabled=%v: languages=%v, reads=%d; want %v, %d", enabled, got, calls, want, wantCalls)
			}
		}
		check(false, nil, 0)
		check(true, languages, 1)
		check(false, nil, 1)
		readErr = errors.New("configuration unavailable")
		time.Sleep(reuseFor - time.Millisecond) // sleep-ok: advance the synctest clock to just before expiry
		check(true, languages, 1)
		time.Sleep(time.Millisecond) // sleep-ok: advance the synctest clock to expiry
		check(true, nil, 2)
		readErr = nil
		time.Sleep(reuseFor - time.Millisecond) // sleep-ok: advance the synctest clock to just before retry
		check(true, nil, 2)
		time.Sleep(time.Millisecond) // sleep-ok: advance the synctest clock to retry
		check(true, languages, 3)
	})
}

// The background pass selects a mail and target with one pure rule. These table cases pin every branch of
// MailPassCandidate so the root pass stays a thin book-owner around it; the end-to-end pass behaviour is covered by
// the root's integration tests and their assertions are unchanged.
func TestMailPassCandidate(t *testing.T) {
	const (
		english  = "Can we move the design review to Tuesday afternoon? I'm travelling."
		chinese  = "周四我临时要出差，分享能不能挪到周二下午？"
		japanese = "来週の会議はキャンセルになりました。よろしくお願いします。"
		last     = "rev-7"
		fp       = "model-fp-1"
	)
	current := &assistantwire.InboxTranslation{Of: last, ModelFingerprint: fp}
	staleRevision := &assistantwire.InboxTranslation{Of: "rev-6", ModelFingerprint: fp}
	otherModel := &assistantwire.InboxTranslation{Of: last, ModelFingerprint: "model-fp-2"}

	cases := []struct {
		name         string
		mail         bool
		open         bool
		uidCount     int
		bodyCurrent  bool
		stored       *assistantwire.InboxTranslation
		last         string
		fingerprint  string
		titlePreview string
		target       string
		want         bool
	}{
		{name: "foreign open current mail needs translation", mail: true, open: true, uidCount: 3, bodyCurrent: true,
			stored: nil, last: last, fingerprint: fp, titlePreview: english, target: "zh-Hans", want: true},
		{name: "not a mail", mail: false, open: true, uidCount: 0, bodyCurrent: true,
			stored: nil, last: last, fingerprint: fp, titlePreview: english, target: "zh-Hans", want: false},
		{name: "closed item", mail: true, open: false, uidCount: 3, bodyCurrent: true,
			stored: nil, last: last, fingerprint: fp, titlePreview: english, target: "zh-Hans", want: false},
		{name: "no UID yet", mail: true, open: true, uidCount: 0, bodyCurrent: true,
			stored: nil, last: last, fingerprint: fp, titlePreview: english, target: "zh-Hans", want: false},
		{name: "body behind the last revision", mail: true, open: true, uidCount: 3, bodyCurrent: false,
			stored: nil, last: last, fingerprint: fp, titlePreview: english, target: "zh-Hans", want: false},
		{name: "translation current for revision and model", mail: true, open: true, uidCount: 3, bodyCurrent: true,
			stored: current, last: last, fingerprint: fp, titlePreview: english, target: "zh-Hans", want: false},
		{name: "translation from an older revision is redone", mail: true, open: true, uidCount: 3, bodyCurrent: true,
			stored: staleRevision, last: last, fingerprint: fp, titlePreview: english, target: "zh-Hans", want: true},
		{name: "translation by another model is redone", mail: true, open: true, uidCount: 3, bodyCurrent: true,
			stored: otherModel, last: last, fingerprint: fp, titlePreview: english, target: "zh-Hans", want: true},
		{name: "same script as target", mail: true, open: true, uidCount: 3, bodyCurrent: true,
			stored: nil, last: last, fingerprint: fp, titlePreview: chinese, target: "zh-Hans", want: false},
		{name: "Chinese mail is foreign to Japanese", mail: true, open: true, uidCount: 3, bodyCurrent: true,
			stored: nil, last: last, fingerprint: fp, titlePreview: chinese, target: "ja", want: true},
		{name: "Japanese mail is foreign to Chinese", mail: true, open: true, uidCount: 3, bodyCurrent: true,
			stored: nil, last: last, fingerprint: fp, titlePreview: japanese, target: "zh-Hans", want: true},
		{name: "Japanese mail is same script as Japanese target", mail: true, open: true, uidCount: 3, bodyCurrent: true,
			stored: nil, last: last, fingerprint: fp, titlePreview: japanese, target: "ja", want: false},
		{name: "too little text to judge script", mail: true, open: true, uidCount: 3, bodyCurrent: true,
			stored: nil, last: last, fingerprint: fp, titlePreview: "OK", target: "zh-Hans", want: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := MailPassCandidate(c.mail, c.open, c.uidCount, c.bodyCurrent, c.stored, c.last, c.fingerprint, c.titlePreview, c.target)
			if got != c.want {
				t.Fatalf("MailPassCandidate() = %v, want %v", got, c.want)
			}
		})
	}
}
