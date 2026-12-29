package inboxcontext

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
)

type receiptStore interface {
	Setting(context.Context, string, any) (bool, error)
	PutSetting(context.Context, string, any) error
}

func receiptKey(kind, identity string) string {
	return fmt.Sprintf("inbox.%s.%x", kind, sha256.Sum256([]byte(identity)))
}

// PublishSynthetic serializes with other Inbox rounds at the caller. A failed
// save leaves the event eligible for the existing status-claim retry.
func PublishSynthetic(ctx context.Context, st receiptStore, identity string, thing connector.InboxThing, save func(connector.InboxThing) error) (bool, error) {
	if st == nil {
		return false, fmt.Errorf("synthetic Inbox item requires persistent storage")
	}
	key := receiptKey(thing.Kind, identity)
	var resolved time.Time
	if thing.Kind == "review_conflict" {
		if _, err := st.Setting(ctx, key+".resolved", &resolved); err != nil {
			return false, err
		}
		if !resolved.IsZero() {
			if !thing.At.After(resolved) {
				return false, nil
			}
			suffix := "@" + resolved.UTC().Format(time.RFC3339Nano)
			thing.Thread += suffix
			thing.Last += suffix
		}
	}
	var receipt time.Time
	if _, err := st.Setting(ctx, key, &receipt); err != nil {
		return false, err
	}
	// Keep the original receipt key and value type across upgrades.
	if !receipt.IsZero() && !resolved.After(receipt) {
		return false, nil
	}
	if err := save(thing); err != nil {
		return false, err
	}
	if err := st.PutSetting(ctx, key, thing.At); err != nil {
		return false, err
	}
	return true, nil
}

// ResolveConflict advances a shared PR/head only after its current episode
// was published. Repeated clean polls and older responses are harmless.
func ResolveConflict(ctx context.Context, st receiptStore, url, head string, at time.Time) error {
	if st == nil || at.IsZero() {
		return nil
	}
	_, link, err := repository.ParseTaskLink(url)
	if err != nil || link.Kind != "pull_request" {
		return nil
	}
	key := receiptKey("review_conflict", link.CanonicalURL+"\n"+head)
	var receipt, resolved time.Time
	if _, err := st.Setting(ctx, key, &receipt); err != nil || receipt.IsZero() || !at.After(receipt) {
		return err
	}
	if _, err := st.Setting(ctx, key+".resolved", &resolved); err != nil || resolved.After(receipt) {
		return err
	}
	return st.PutSetting(ctx, key+".resolved", at)
}

type syntheticPublisher func(context.Context, string, string, connector.InboxThing) (bool, error)

func PublishConflict(ctx context.Context, lang i18n.Lang, url, title, head, base string, at time.Time, publish syntheticPublisher) error {
	id, link, err := repository.ParseTaskLink(url)
	if err != nil || link.Kind != "pull_request" {
		return nil
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	_, err = publish(ctx, id.Provider, link.CanonicalURL+"\n"+head, ReviewConflict(lang, link.CanonicalURL, id.Path, title, head, base, at))
	return err
}

// A newer observation supersedes an old event. An older snapshot cannot
// disprove a new notification, even when the head differs.
func StalePRWake(ctx context.Context, st receiptStore, kind, url, head string, at time.Time, state, currentHead string, clean bool, checked time.Time) bool {
	if head == "" || at.IsZero() || kind != "review_conflict" && kind != DeploymentSkipKind {
		return false
	}
	if !checked.Before(at) {
		if state == "closed" || state == "merged" {
			return true
		}
		if state == "open" && currentHead != "" && (!strings.EqualFold(head, currentHead) || kind == "review_conflict" && clean) {
			return true
		}
	}
	if kind == "review_conflict" && st != nil {
		var resolved time.Time
		_, err := st.Setting(ctx, receiptKey(kind, url+"\n"+head)+".resolved", &resolved)
		return err == nil && resolved.After(at)
	}
	return false
}

func PublishDeploymentSkip(ctx context.Context, f assistantwire.DeploymentFailure, now time.Time, lang i18n.Lang, source string, publish syntheticPublisher) (string, error) {
	identityKey, thing, err := DeploymentSkip(f, now, lang)
	if err != nil {
		return "", err
	}
	added, err := publish(ctx, source, identityKey, thing)
	if err != nil {
		return "", err
	}
	if added {
		return "inbox_recorded", nil
	}
	return "inbox_duplicate", nil
}
