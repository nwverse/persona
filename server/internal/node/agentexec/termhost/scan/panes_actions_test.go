package scan

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/rpc"
)

func refusalOf(t *testing.T, err error) (string, map[string]any) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("not a refusal: %v", err)
	}
	data := map[string]any{}
	_ = json.Unmarshal(re.Data, &data)
	return re.Code, data
}

func TestHostFailureKeepsWhatTheEngineSaid(t *testing.T) {
	ctx := context.Background()
	cause := host.Mark(errors.New("orca: the selected tab is no longer available"), host.ErrNotDelivered)
	err := HostFailure(ctx, "tab_close_failed", cause)
	code, data := refusalOf(t, err)
	want := i18n.T(i18n.Default, "rpc-errors.tab_close_failed", i18n.Args{"detail": cause.Error()})
	if code != "tab_close_failed" || data["detail"] != cause.Error() || data["delivered"] != nil || err.Error() != want {
		t.Fatalf("HostFailure = %s %v %q", code, data, err)
	}
	if !errors.Is(err, host.ErrNotDelivered) {
		t.Fatalf("HostFailure lost what the engine's error matches: %v", err)
	}
	// A refusal the engine's call already coded says more: it stays as it is.
	refused := sessionexec.Refusal("orca_not_registered", i18n.T(i18n.Default, "rpc-errors.orca_not_registered"), nil)
	got := HostFailure(ctx, "terminal_open_failed", host.Mark(refused, host.ErrNotDelivered))
	if c, _ := refusalOf(t, got); c != "orca_not_registered" {
		t.Fatalf("HostFailure over a coded refusal = %v (%s)", got, c)
	}
	// The words are the request's language when it has one.
	en := HostFailure(i18n.With(ctx, i18n.En), "pane_split_failed", errors.New("orca: no split direction"))
	if en.Error() != "Couldn’t split the pane: orca: no split direction" {
		t.Fatalf("HostFailure in English = %q", en)
	}
}

func TestRenameTabRefusesALabelInTheRequestsLanguage(t *testing.T) {
	n := Browser{}
	err := n.RenameTab(i18n.With(context.Background(), i18n.En), "", "t1", "   ", func() string { return "" })
	code, data := refusalOf(t, err)
	if code != "tab_name_invalid" || data["max"] != float64(MaxLabel) || err.Error() != "A tab name needs 1 to 80 characters." {
		t.Fatalf("renameTab = %s %v %q", code, data, err)
	}
}
