package ext

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

// A hub without host.pressure is L0 with no error, whichever way it says it does not know the method.
func TestHostPressureOlderHubIsL0(t *testing.T) {
	for _, code := range []string{wire.ErrorCodeUnknownMethod, "method_not_found"} {
		h := scriptedHub(t, func(method string, _ json.RawMessage) (any, *Error) {
			return nil, &Error{Code: code, Message: "unknown method " + method}
		})
		p, err := h.HostPressure(context.Background())
		if err != nil || p.Tier != PressureL0 || len(p.Reasons) != 1 || p.Reasons[0] != PressureReasonUnsupported {
			t.Fatalf("%s: %+v, %v", code, p, err)
		}
	}
}

// Another failure is returned, with L0 to act on.
func TestHostPressureOtherErrorsReturnL0AndTheError(t *testing.T) {
	h := scriptedHub(t, func(string, json.RawMessage) (any, *Error) {
		return nil, &Error{Code: "timeout", Message: "slow"}
	})
	p, err := h.HostPressure(context.Background())
	if err == nil || p.Tier != PressureL0 || p.Reasons == nil {
		t.Fatalf("%+v, %v", p, err)
	}
}

func TestHostPressureDecodesTheAnswer(t *testing.T) {
	var asked string
	h := scriptedHub(t, func(method string, _ json.RawMessage) (any, *Error) {
		asked = method
		return json.RawMessage(`{"version":1,"tier":"L2","reasons":["db_fg_wait","io_psi"],"retry_after_ms":15000,
			"sampled_at":"2026-01-02T03:04:05Z","sampled_at_unix":1767323045,"sampled_at_unix_ms":1767323045000,
			"readings":{"db_foreground_waiting":2,"io_full_avg10":20.5,"foreground_known":true},"future_field":true}`), nil
	})
	p, err := h.HostPressure(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if asked != "host.pressure" || p.Tier != PressureL2 || len(p.Reasons) != 2 || p.RetryAfterMS != 15000 ||
		p.SampledAtUnix != 1767323045 || p.Readings.DBForegroundWaiting != 2 || p.Readings.IOFullAvg10 != 20.5 ||
		!p.Readings.ForegroundKnown {
		t.Fatalf("%+v", p)
	}
}

// An empty tier reads as L0; a tier from a newer hub this SDK does not know reads as L2.
func TestHostPressureNormalizesTiers(t *testing.T) {
	for raw, want := range map[string]PressureTier{`{}`: PressureL0, `{"tier":"L1"}`: PressureL1, `{"tier":"L9"}`: PressureL2} {
		h := scriptedHub(t, func(string, json.RawMessage) (any, *Error) { return json.RawMessage(raw), nil })
		p, err := h.HostPressure(context.Background())
		if err != nil || p.Tier != want || p.Reasons == nil {
			t.Fatalf("%s: %+v, %v", raw, p, err)
		}
		if want == PressureL2 && p.Reasons[len(p.Reasons)-1] != PressureReasonUnknownTier {
			t.Fatalf("%s: reasons %v", raw, p.Reasons)
		}
	}
}
