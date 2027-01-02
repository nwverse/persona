package taskfiles

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
)

type panicOnNilHost struct {
	*platformtest.FakeBase
}

func (p *panicOnNilHost) Call(ctx context.Context, device, method string, params, out any) error {
	return p.FakeBase.Call(ctx, device, method, params, out)
}

func (p *panicOnNilHost) Logf(format string, args ...any) {
	p.FakeBase.Logf(format, args...)
}

// TestNilCollaboratorsFailClosed verifies that nil/zero Components, nil *Book, nil/typed-nil Hosts,
// omitted Options, explicit nil Options, and explicit nil callbacks never panic and fail closed across
// routing, machine checks, file transfers, host calls, logging, and turn answer re-fetches.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()

	var typedNilHost *panicOnNilHost

	clippedItems := []proto.Item{
		{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Do it"},
		{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "preview", FullSize: 4000},
	}
	unclippedItems := []proto.Item{
		{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "whole"},
	}

	variants := []struct {
		name    string
		hasHost bool
		build   func(t *testing.T) *Component
	}{
		{
			name:  "nil_component",
			build: func(*testing.T) *Component { return nil },
		},
		{
			name:  "zero_component",
			build: func(*testing.T) *Component { return &Component{} },
		},
		{
			name:  "nil_host_and_nil_book",
			build: func(*testing.T) *Component { return New(nil, nil) },
		},
		{
			name:  "typed_nil_host_and_nil_book",
			build: func(*testing.T) *Component { return New(typedNilHost, nil) },
		},
		{
			name: "typed_nil_host_with_book",
			build: func(*testing.T) *Component {
				return New(typedNilHost, &Book{})
			},
		},
		{
			name:    "omitted_options_with_nil_book",
			hasHost: true,
			build:   func(t *testing.T) *Component { return New(platformtest.NewBase(t), nil) },
		},
		{
			name:    "omitted_options_with_book",
			hasHost: true,
			build:   func(t *testing.T) *Component { return New(platformtest.NewBase(t), &Book{}) },
		},
		{
			name:    "explicit_nil_option",
			hasHost: true,
			build:   func(t *testing.T) *Component { return New(platformtest.NewBase(t), &Book{}, nil) },
		},
		{
			name:    "explicit_nil_callbacks",
			hasHost: true,
			build: func(t *testing.T) *Component {
				return New(platformtest.NewBase(t), &Book{},
					WithRouting(nil, nil),
					WithMachines(nil, nil),
					WithTransfer(nil, nil, nil),
				)
			},
		},
	}

	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.build(t)

			// Direct collaborator defaults.
			if c.reporting(ctx, "conv1") {
				t.Fatal("reporting() = true, want false")
			}
			if got := c.mainConversation(ctx); got != "" {
				t.Fatalf("mainConversation() = %q, want empty", got)
			}
			if c.sameMachine("box", "server") {
				t.Fatal("sameMachine(box, server) = true, want false (fail-closed)")
			}
			if c.sameMachine("box", "box") {
				t.Fatal("sameMachine(box, box) = true, want false (fail-closed)")
			}
			if got := c.machineHome("box"); got != "" {
				t.Fatalf("machineHome() = %q, want empty", got)
			}
			if name, data, err := c.readFile(ctx, "box", "/tmp/a.md"); err == nil || name != "" || data != nil {
				t.Fatalf("readFile() = (%q, %v, %v), want empty + non-nil error", name, data, err)
			}
			if at, err := c.uploadFile(ctx, "server", "a.md", []byte("x"), proto.UploadDestFile); err == nil || at != "" {
				t.Fatalf("uploadFile() = (%q, %v), want empty + non-nil error", at, err)
			}
			if items, ok := c.lastTurnItems(ctx, "box", "s1"); ok || items != nil {
				t.Fatalf("lastTurnItems() = (%v, %v), want (nil, false)", items, ok)
			}
			// logf must never panic even on nil/typed-nil host.
			c.logf("probe %s", "ok")

			// Receiver degrades safely: supervisor wins, otherwise origin (quiet cannot resolve main).
			if got := c.Receiver(ctx, NewTask("t1", "conv1", "sup1", true)); got != "sup1" {
				t.Fatalf("Receiver(supervised) = %q, want sup1", got)
			}
			if got := c.Receiver(ctx, NewTask("t1", "conv1", "", true)); got != "conv1" {
				t.Fatalf("Receiver(quiet, unwired) = %q, want conv1", got)
			}

			// Deliver with no files must not panic on nil Component / nil Book.
			if got := c.Deliver(ctx, NewTask("t1", "conv1", "", false), "box", "server", "nothing here"); got != nil {
				t.Fatalf("Deliver(no files) = %#v, want nil", got)
			}

			// Deliver across distinct machines must NOT skip transfer (SameMachine defaults false)
			// and must honestly record f.Error because ReadFile fails closed.
			got := c.Deliver(ctx, NewTask("t2", "conv1", "", false), "box", "server", "file: /tmp/report.md\n")
			if len(got) != 1 {
				t.Fatalf("Deliver(cross-machine) len = %d, want 1 (%#v)", len(got), got)
			}
			if got[0].Path != "/tmp/report.md" || got[0].Local != "" || got[0].Error == "" {
				t.Fatalf("Deliver(cross-machine)[0] = %#v, want failed entry with non-empty Error and empty Local", got[0])
			}

			// Deliver with empty from or to still treats files as local without calling transfer.
			localFiles := c.Deliver(ctx, NewTask("t3", "conv1", "", false), "", "server", "file: /tmp/local.md\n")
			if len(localFiles) != 1 || localFiles[0].Error != "" || localFiles[0].Local != "" || localFiles[0].Path != "/tmp/local.md" {
				t.Fatalf("Deliver(empty from) = %#v, want local entry without error", localFiles)
			}

			// AnswerWhole on clipped item fails closed (whole=false) when host is nil/typed-nil or Call fails.
			var item proto.Item
			callErr := c.call(ctx, "box", "session.item", map[string]any{"session_id": "s1", "item_id": "a1"}, &item)
			if !tc.hasHost && !errors.Is(callErr, errHostCallUnavailable) {
				t.Fatalf("call() err = %v, want %v", callErr, errHostCallUnavailable)
			}
			ans, whole := c.AnswerWhole(ctx, "box", "s1", clippedItems, "preview")
			if whole || ans != "preview" {
				t.Fatalf("AnswerWhole(clipped) = (%q, %v), want (\"preview\", false)", ans, whole)
			}
			// Unclipped item still reports whole=true without touching host.
			ans, whole = c.AnswerWhole(ctx, "box", "s1", unclippedItems, "whole")
			if !whole || ans != "whole" {
				t.Fatalf("AnswerWhole(unclipped) = (%q, %v), want (\"whole\", true)", ans, whole)
			}

			// LastTurnAnswer safely returns "" when LastTurnItems is unwired.
			if got := c.LastTurnAnswer(ctx, "box", "s1"); got != "" {
				t.Fatalf("LastTurnAnswer() = %q, want empty", got)
			}
		})
	}
}

// TestNilBookDirectMethods verifies that a nil *Book receiver never panics on Now or Keep.
func TestNilBookDirectMethods(t *testing.T) {
	var b *Book
	if got := b.Now("t1"); got != nil {
		t.Fatalf("nil Book.Now = %#v, want nil", got)
	}
	in := []File{{Name: "a.md", Path: "/tmp/a.md"}}
	got := b.Keep("t1", in)
	same(t, "nil Book.Keep", got, in)
	got[0].Name = "mutated"
	if in[0].Name != "a.md" {
		t.Fatal("nil Book.Keep did not copy input slice")
	}
	if got := b.Keep("", in); got != nil {
		t.Fatalf("nil Book.Keep(empty id) = %#v, want nil", got)
	}
}

// TestDeliverFailsClosedWhenOnlyUploadUnwired verifies that if ReadFile is wired but UploadFile is omitted,
// Deliver honestly records an upload error and never fakes a copied Local path.
func TestDeliverFailsClosedWhenOnlyUploadUnwired(t *testing.T) {
	c := New(platformtest.NewBase(t), &Book{},
		WithTransfer(
			func(_ context.Context, _, _ string) (string, []byte, error) {
				return "report.md", []byte("hello"), nil
			},
			nil,
			nil,
		),
	)
	got := c.Deliver(t.Context(), NewTask("t1", "conv1", "", false), "box", "server", "file: /tmp/report.md\n")
	if len(got) != 1 || got[0].Local != "" || got[0].Error != errUploadFileUnavailable.Error() {
		t.Fatalf("Deliver(unwired upload) = %#v, want error %q", got, errUploadFileUnavailable.Error())
	}
}

// TestDeliverWithWiredReadAndNilHostLogsSafely verifies that a successful copy with a nil or typed-nil Host
// completes and skips logging cleanly without panicking.
func TestDeliverWithWiredReadAndNilHostLogsSafely(t *testing.T) {
	var typedNilHost *panicOnNilHost
	for _, tc := range []struct {
		name string
		host Host
	}{
		{"nil_host", nil},
		{"typed_nil_host", typedNilHost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := New(tc.host, &Book{},
				WithTransfer(
					func(_ context.Context, _, _ string) (string, []byte, error) {
						return "a.md", []byte("ok"), nil
					},
					func(_ context.Context, _, name string, _ []byte, dest string) (string, error) {
						return "/up/" + dest + "/" + name, nil
					},
					nil,
				),
			)
			got := c.Deliver(t.Context(), NewTask("t1", "conv1", "", false), "box", "server", "file: /tmp/a.md\n")
			want := []File{{Name: "a.md", Path: "/tmp/a.md", Local: "/up/file/a.md", Size: 2}}
			same(t, "delivered files", got, want)
		})
	}
}

// TestWiredCollaboratorsDelegateDirectly verifies that all 7 option callbacks and platform.Base methods
// delegate directly with exact arguments and return values.
func TestWiredCollaboratorsDelegateDirectly(t *testing.T) {
	ctx := t.Context()
	base := platformtest.NewBase(t)
	base.HandleCalls(func(_ context.Context, target, method string, params any) (any, error) {
		if target != "box" || method != "session.item" {
			t.Fatalf("unexpected Call(%q, %q)", target, method)
		}
		return proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "full text"}, nil
	})

	var (
		gotReportingSID    string
		gotMainCalls       int
		gotSameA, gotSameB string
		gotHomeID          string
		gotReadMachine     string
		gotReadPath        string
		gotUploadMachine   string
		gotUploadName      string
		gotUploadDest      string
		gotTurnMachine     string
		gotTurnSID         string
	)

	book := &Book{}
	c := New(base, book,
		WithRouting(
			func(_ context.Context, sid string) bool {
				gotReportingSID = sid
				return sid == "rep-1"
			},
			func(context.Context) string {
				gotMainCalls++
				return "main-conv"
			},
		),
		WithMachines(
			func(a, b string) bool {
				gotSameA, gotSameB = a, b
				return a == b
			},
			func(id string) string {
				gotHomeID = id
				return "/users/dev"
			},
		),
		WithTransfer(
			func(_ context.Context, machine, p string) (string, []byte, error) {
				gotReadMachine, gotReadPath = machine, p
				return "out.txt", []byte("payload"), nil
			},
			func(_ context.Context, machine, name string, data []byte, dest string) (string, error) {
				gotUploadMachine, gotUploadName, gotUploadDest = machine, name, dest
				return "/dst/" + name, nil
			},
			func(_ context.Context, machine, sid string) ([]proto.Item, bool) {
				gotTurnMachine, gotTurnSID = machine, sid
				return []proto.Item{
					{ID: "u1", Role: "user", Kind: proto.KindText, Text: "hi"},
					{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "cut", FullSize: 5000},
				}, true
			},
		),
	)

	// Routing: reporting conversation.
	if got := c.Receiver(ctx, NewTask("t1", "rep-1", "", true)); got != "rep-1" {
		t.Fatalf("Receiver(reporting) = %q, want rep-1", got)
	}
	if gotReportingSID != "rep-1" || gotMainCalls != 0 {
		t.Fatalf("routing calls = (%q, %d), want (rep-1, 0)", gotReportingSID, gotMainCalls)
	}

	// Routing: quiet non-reporting conversation delegates to mainConversation.
	if got := c.Receiver(ctx, NewTask("t2", "conv-2", "", true)); got != "main-conv" {
		t.Fatalf("Receiver(quiet) = %q, want main-conv", got)
	}
	if gotReportingSID != "conv-2" || gotMainCalls != 1 {
		t.Fatalf("routing calls = (%q, %d), want (conv-2, 1)", gotReportingSID, gotMainCalls)
	}

	// Machines + Transfer + Host.Logf via Deliver.
	files := c.Deliver(ctx, NewTask("t3", "conv-2", "", false), "box", "server", "file: ~/out.txt\n")
	wantFiles := []File{{Name: "out.txt", Path: "~/out.txt", Local: "/dst/out.txt", Size: 7}}
	same(t, "Deliver", files, wantFiles)
	if gotSameA != "box" || gotSameB != "server" || gotHomeID != "box" {
		t.Fatalf("machines calls = (%q, %q, %q), want (box, server, box)", gotSameA, gotSameB, gotHomeID)
	}
	if gotReadMachine != "box" || gotReadPath != "/users/dev/out.txt" {
		t.Fatalf("read call = (%q, %q), want (box, /users/dev/out.txt)", gotReadMachine, gotReadPath)
	}
	if gotUploadMachine != "server" || gotUploadName != "out.txt" || gotUploadDest != proto.UploadDestFile {
		t.Fatalf("upload call = (%q, %q, %q), want (server, out.txt, %q)", gotUploadMachine, gotUploadName, gotUploadDest, proto.UploadDestFile)
	}
	if logs := base.Logs(); len(logs) != 1 {
		t.Fatalf("base.Logs() = %#v, want 1 copy log line", logs)
	}

	// LastTurnItems + Host.Call via LastTurnAnswer.
	if got := c.LastTurnAnswer(ctx, "box", "s1"); got != "full text" {
		t.Fatalf("LastTurnAnswer() = %q, want \"full text\"", got)
	}
	if gotTurnMachine != "box" || gotTurnSID != "s1" {
		t.Fatalf("lastTurnItems call = (%q, %q), want (box, s1)", gotTurnMachine, gotTurnSID)
	}
}
