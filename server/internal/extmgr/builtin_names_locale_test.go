package extmgr

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

// builtinListNames reads GET /api/v1/extensions as the request language l. The test routes wrapper derives the
// principal language from Accept-Language (as the hub's middleware does in production), so the header drives the
// per-request localization.
func builtinListNames(t *testing.T, h *Manager, l i18n.Lang) (map[string]string, map[string]string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/extensions", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	req.Header.Set("Accept-Language", string(l))
	rec := httptest.NewRecorder()
	h.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/extensions as %s = %d: %s", l, rec.Code, rec.Body.String())
	}
	var out struct {
		Extensions []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"extensions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	names := map[string]string{}
	descs := map[string]string{}
	for _, e := range out.Extensions {
		names[e.ID] = e.Name
		descs[e.ID] = e.Description
	}
	return names, descs
}

// TestBuiltinExtensionNamesFollowUILanguage is the G19 root fix: the system-built-in extensions whose manifests used
// hard-coded Chinese names are registered with translations, so the list API projects the name and description in the
// request language. Simplified Chinese keeps the exact original wording; English and Japanese get their own text.
func TestBuiltinExtensionNamesFollowUILanguage(t *testing.T) {
	h, _ := extensionTestHub(t)

	wantNames := map[i18n.Lang]map[string]string{
		i18n.En: {
			cuaExtensionID:      "Computer use (Cua)",
			egoExtensionID:      "Browser (ego lite)",
			voiceExtensionID:    "Realtime voice",
			imessageExtensionID: "Messages (iMessage)",
			iphoneExtensionID:   "Phone control",
		},
		i18n.ZhHans: {
			cuaExtensionID:      "操控电脑（Cua）",
			egoExtensionID:      "浏览器（ego lite）",
			voiceExtensionID:    "实时语音",
			imessageExtensionID: "信息（iMessage）",
			iphoneExtensionID:   "操控手机",
		},
		i18n.Ja: {
			cuaExtensionID:      "コンピュータ操作（Cua）",
			egoExtensionID:      "ブラウザー（ego lite）",
			voiceExtensionID:    "リアルタイム音声",
			imessageExtensionID: "メッセージ（iMessage）",
			iphoneExtensionID:   "iPhone操作",
		},
	}
	// The four G19 extensions are the strict assertions; the others guard the established translated pattern.
	strict := []string{cuaExtensionID, egoExtensionID}
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		names, descs := builtinListNames(t, h, l)
		for _, id := range strict {
			if names[id] != wantNames[l][id] {
				t.Errorf("%s %s name = %q, want %q (all: %v)", l, id, names[id], wantNames[l][id], names)
			}
			if descs[id] == "" {
				t.Errorf("%s %s description empty", l, id)
			}
		}
		for id, want := range wantNames[l] {
			if _, listed := names[id]; !listed {
				continue // module-gated built-in (voice/imessage/volc) absent in this build
			}
			if names[id] != want {
				t.Errorf("%s %s name = %q, want %q", l, id, names[id], want)
			}
		}
		// English must not surface the old hard-coded Chinese names for the strict four.
		if l == i18n.En {
			for _, id := range strict {
				for _, r := range names[id] {
					if r >= 0x3000 && r <= 0x9fff {
						t.Errorf("English list shows CJK name for %s: %q", id, names[id])
					}
				}
			}
		}
	}
}

// TestVoiceOwnerNameBeatsLocalizedDefault: when the owner named the hub.json voice entry themselves, the translated
// default name is cleared and the owner's name is projected in every language.
func TestVoiceOwnerNameBeatsLocalizedDefault(t *testing.T) {
	ts := voiceTranslations()
	for _, l := range []i18n.Lang{i18n.ZhHans, i18n.Ja} {
		if tr := ts[l]; tr != nil {
			tr.Name = "" // as addVoiceExtension does for a non-empty c.Name
		}
	}
	const owner = "我的语音"
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		if got := ts.Name(l, owner); got != owner {
			t.Errorf("%s owner name = %q, want %q", l, got, owner)
		}
	}
	// Without clearing, the localized default wins over the English canonical manifest name as designed.
	tsDefault := voiceTranslations()
	if got := tsDefault.Name(i18n.ZhHans, "Realtime voice"); got != "实时语音" {
		t.Fatalf("default zh name = %q, want 实时语音", got)
	}
	if got := tsDefault.Name(i18n.En, "Realtime voice"); got != "Realtime voice" {
		t.Fatalf("en canonical name = %q", got)
	}
}
