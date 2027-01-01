package storage_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestCallErrorPublicCategoriesHaveAllThreeLocales(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		if message := i18n.T(lang, "extension-storage.cleanup_failed", i18n.Args{"path": "fixture-path"}); !strings.Contains(message, "fixture-path") {
			t.Fatal("missing cleanup path", lang, message)
		}
		for _, err := range []error{storage.ErrDenied, storage.ErrInvalid, storage.ErrQuota, storage.ErrConflict, storage.ErrNotFound, storage.ErrStale, storage.ErrExpired, storage.ErrCorrupt, storage.ErrUnavailable, context.Canceled, context.DeadlineExceeded, &extension.CommitUnknownError{Err: errors.New("secret SQL")}} {
			value := storage.CallError(i18n.With(t.Context(), lang), err)
			if strings.Contains(value.Error(), "extension-storage.") || strings.Contains(value.Error(), "secret SQL") {
				t.Fatal("untranslated or private storage error", lang, value)
			}
		}
	}
}
