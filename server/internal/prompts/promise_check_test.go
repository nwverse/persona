package prompts

import (
	"os"
	"testing"
)

func TestPromiseCheckReminderGolden(t *testing.T) {
	for _, language := range []string{"en", "zh-Hans", "ja"} {
		t.Run(language, func(t *testing.T) {
			got := RenderPromiseCheckReminder(language)
			path := "testdata/promise_check." + language + ".golden"
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(path, []byte(got), 0600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Fatalf("reminder changed: %q", got)
			}
		})
	}
}

func TestFollowUpGoldens(t *testing.T) {
	for _, tc := range []struct{ lang, recovery, cadence, wake string }{
		{"en", "Unresolved follow-ups (estimate 1). Check the original promises and records before acting. No new permission.", "A recurring follow-up lacks a matching schedule. Check the frequency and reconcile it within existing permission.", "The summary mentions waiting for the user, but no pending request was found. Recheck and continue within existing permission."},
		{"ja", "未確認の約束（推定1件）。元の約束と記録を照合してください。新たな許可はありません。", "定期フォローに合う予定がありません。頻度を確認し、許可の範囲で対応してください。", "要約にあるユーザー待ちに対応する依頼が見つかりません。再確認し、許可の範囲で続けてください。"},
		{"zh-Hans", "未核销承诺（估计 1 项）。请核对原承诺及记录，不新增授权。", "周期跟进承诺没有匹配的排期。请核对频率，在已有授权范围内处理。", "摘要声称在等用户，未查到对应请求。请复核，在已有授权范围内继续。"},
	} {
		if got := RenderPromiseRecovery(tc.lang, 1, []string{"abc"}, []string{""}); got != tc.recovery+"\n- abc" {
			t.Error(got)
		}
		if got := RenderCadenceCheck(tc.lang); got != tc.cadence {
			t.Error(got)
		}
		if got := RenderWaitCorrection(tc.lang); got != tc.wake {
			t.Error(got)
		}
	}
}
