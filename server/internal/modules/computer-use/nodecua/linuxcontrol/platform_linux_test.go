//go:build linux

package linuxcontrol

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/nwverse/persona/server/internal/proto"
)

func screenRef(name string) dbusAccessibleRef {
	return dbusAccessibleRef{Service: "org.example.App", Path: dbus.ObjectPath("/org/a11y/atspi/accessible/" + name)}
}

func screenRefKey(ref dbusAccessibleRef) string {
	return ref.Service + "|" + string(ref.Path)
}

type fakeATSPIScreenOps struct {
	childrenMap   map[string][]dbusAccessibleRef
	childrenEr    map[string]error
	roles         map[string]string
	roleEr        map[string]error
	states        map[string][]uint32
	stateEr       map[string]error
	names         map[string]string
	nameEr        map[string]error
	descriptions  map[string]string
	attributesMap map[string]map[string]string
	extentsMap    map[string][4]int
	extentsEr     map[string]error
}

func newFakeATSPIScreenOps() *fakeATSPIScreenOps {
	return &fakeATSPIScreenOps{
		childrenMap:   map[string][]dbusAccessibleRef{},
		childrenEr:    map[string]error{},
		roles:         map[string]string{},
		roleEr:        map[string]error{},
		states:        map[string][]uint32{},
		stateEr:       map[string]error{},
		names:         map[string]string{},
		nameEr:        map[string]error{},
		descriptions:  map[string]string{},
		attributesMap: map[string]map[string]string{},
		extentsMap:    map[string][4]int{},
		extentsEr:     map[string]error{},
	}
}

func (f *fakeATSPIScreenOps) children(ctx context.Context, ref dbusAccessibleRef) ([]dbusAccessibleRef, error) {
	_ = ctx
	key := screenRefKey(ref)
	if err := f.childrenEr[key]; err != nil {
		return nil, err
	}
	return f.childrenMap[key], nil
}

func (f *fakeATSPIScreenOps) role(ctx context.Context, ref dbusAccessibleRef) (string, error) {
	_ = ctx
	key := screenRefKey(ref)
	if err := f.roleEr[key]; err != nil {
		return "", err
	}
	if role, ok := f.roles[key]; ok {
		return role, nil
	}
	return "frame", nil
}

func (f *fakeATSPIScreenOps) state(ctx context.Context, ref dbusAccessibleRef) ([]uint32, error) {
	_ = ctx
	key := screenRefKey(ref)
	if err := f.stateEr[key]; err != nil {
		return nil, err
	}
	return f.states[key], nil
}

func (f *fakeATSPIScreenOps) name(ctx context.Context, ref dbusAccessibleRef) (string, error) {
	_ = ctx
	key := screenRefKey(ref)
	if err := f.nameEr[key]; err != nil {
		return "", err
	}
	if name, ok := f.names[key]; ok {
		return name, nil
	}
	return "App", nil
}

func (f *fakeATSPIScreenOps) description(ctx context.Context, ref dbusAccessibleRef) (string, error) {
	_ = ctx
	return f.descriptions[screenRefKey(ref)], nil
}

func (f *fakeATSPIScreenOps) attributes(ctx context.Context, ref dbusAccessibleRef) (map[string]string, error) {
	_ = ctx
	return f.attributesMap[screenRefKey(ref)], nil
}

func (f *fakeATSPIScreenOps) extents(ctx context.Context, ref dbusAccessibleRef) (int, int, int, int, error) {
	_ = ctx
	key := screenRefKey(ref)
	if err := f.extentsEr[key]; err != nil {
		return 0, 0, 0, 0, err
	}
	if ext, ok := f.extentsMap[key]; ok {
		return ext[0], ext[1], ext[2], ext[3], nil
	}
	return 0, 0, 100, 100, nil
}

func successATSPIScreenOps() *fakeATSPIScreenOps {
	root := dbusAccessibleRef{Service: atspiRegistryDest, Path: dbus.ObjectPath(atspiRootPath)}
	app := screenRef("app")
	frame := screenRef("frame")
	ops := newFakeATSPIScreenOps()
	ops.childrenMap[screenRefKey(root)] = []dbusAccessibleRef{app}
	ops.childrenMap[screenRefKey(app)] = []dbusAccessibleRef{frame}
	ops.names[screenRefKey(app)] = "TextEdit"
	ops.names[screenRefKey(frame)] = "Untitled"
	ops.roles[screenRefKey(frame)] = "frame"
	ops.states[screenRefKey(app)] = []uint32{1 << atspiStateActive}
	ops.states[screenRefKey(frame)] = []uint32{1 << atspiStateShowing}
	ops.extentsMap[screenRefKey(frame)] = [4]int{10, 20, 800, 600}
	return ops
}

func TestATSPITreeWindowGeometryUsesTargetFrame(t *testing.T) {
	root := dbusAccessibleRef{Service: atspiRegistryDest, Path: dbus.ObjectPath(atspiRootPath)}
	app := screenRef("app")
	frame1 := screenRef("frame1")
	frame2 := screenRef("frame2")
	button := screenRef("button")
	buildOps := func() *fakeATSPIScreenOps {
		ops := newFakeATSPIScreenOps()
		ops.childrenMap[screenRefKey(root)] = []dbusAccessibleRef{app}
		ops.childrenMap[screenRefKey(app)] = []dbusAccessibleRef{frame1, frame2}
		ops.childrenMap[screenRefKey(frame2)] = []dbusAccessibleRef{button}
		ops.names[screenRefKey(app)] = "MultiWindow"
		ops.names[screenRefKey(frame1)] = "First"
		ops.names[screenRefKey(frame2)] = "Second"
		ops.names[screenRefKey(button)] = "Save"
		ops.roles[screenRefKey(frame1)] = "frame"
		ops.roles[screenRefKey(frame2)] = "frame"
		ops.roles[screenRefKey(button)] = "button"
		ops.states[screenRefKey(frame1)] = []uint32{1 << atspiStateShowing}
		ops.states[screenRefKey(frame2)] = []uint32{1 << atspiStateActive, 1 << atspiStateShowing}
		ops.states[screenRefKey(button)] = []uint32{1 << atspiStateEnabled}
		ops.extentsMap[screenRefKey(app)] = [4]int{0, 0, 1000, 800}
		ops.extentsMap[screenRefKey(frame1)] = [4]int{10, 20, 300, 200}
		ops.extentsMap[screenRefKey(frame2)] = [4]int{400, 50, 500, 300}
		ops.extentsMap[screenRefKey(button)] = [4]int{420, 70, 80, 24}
		return ops
	}
	ctx := context.Background()

	t.Run("explicit window id selects matching frame", func(t *testing.T) {
		ops := buildOps()
		snapshot, err := readATSPITree(ctx, ops, target{App: "MultiWindow", WindowID: 2})
		if err != nil {
			t.Fatalf("readATSPITree: %v", err)
		}
		if snapshot.Window == nil || *snapshot.Window != (proto.PersonaControlWindow{X: 400, Y: 50, Width: 500, Height: 300, Scale: 1}) {
			t.Fatalf("window = %+v, want second frame geometry", snapshot.Window)
		}
	})

	t.Run("accessible window-id attribute selects matching frame", func(t *testing.T) {
		ops := buildOps()
		ops.attributesMap[screenRefKey(frame1)] = map[string]string{"window-id": "77"}
		snapshot, err := readATSPITree(ctx, ops, target{App: "MultiWindow", WindowID: 77})
		if err != nil {
			t.Fatalf("readATSPITree: %v", err)
		}
		if snapshot.Window == nil || *snapshot.Window != (proto.PersonaControlWindow{X: 10, Y: 20, Width: 300, Height: 200, Scale: 1}) {
			t.Fatalf("window = %+v, want first frame geometry", snapshot.Window)
		}
	})

	t.Run("empty window id selects active frame", func(t *testing.T) {
		ops := buildOps()
		snapshot, err := readATSPITree(ctx, ops, target{App: "MultiWindow"})
		if err != nil {
			t.Fatalf("readATSPITree: %v", err)
		}
		if snapshot.Window == nil || *snapshot.Window != (proto.PersonaControlWindow{X: 400, Y: 50, Width: 500, Height: 300, Scale: 1}) {
			t.Fatalf("window = %+v, want active frame geometry", snapshot.Window)
		}
	})

	t.Run("empty window id falls back to first frame when none active", func(t *testing.T) {
		ops := buildOps()
		ops.states[screenRefKey(frame2)] = []uint32{1 << atspiStateShowing}
		snapshot, err := readATSPITree(ctx, ops, target{App: "MultiWindow"})
		if err != nil {
			t.Fatalf("readATSPITree: %v", err)
		}
		if snapshot.Window == nil || *snapshot.Window != (proto.PersonaControlWindow{X: 10, Y: 20, Width: 300, Height: 200, Scale: 1}) {
			t.Fatalf("window = %+v, want first frame geometry", snapshot.Window)
		}
	})

	t.Run("unmatched window id fails closed", func(t *testing.T) {
		ops := buildOps()
		snapshot, err := readATSPITree(ctx, ops, target{App: "MultiWindow", WindowID: 999})
		if err != nil {
			t.Fatalf("readATSPITree: %v", err)
		}
		if snapshot.Window != nil {
			t.Fatalf("unmatched window id returned %+v, want nil", snapshot.Window)
		}
	})

	t.Run("no frame child falls back to root extent", func(t *testing.T) {
		ops := newFakeATSPIScreenOps()
		ops.childrenMap[screenRefKey(root)] = []dbusAccessibleRef{app}
		ops.childrenMap[screenRefKey(app)] = []dbusAccessibleRef{button}
		ops.names[screenRefKey(app)] = "Single"
		ops.names[screenRefKey(button)] = "Save"
		ops.roles[screenRefKey(button)] = "button"
		ops.states[screenRefKey(button)] = []uint32{1 << atspiStateEnabled}
		ops.extentsMap[screenRefKey(app)] = [4]int{5, 6, 700, 500}
		ops.extentsMap[screenRefKey(button)] = [4]int{20, 30, 80, 24}
		snapshot, err := readATSPITree(ctx, ops, target{App: "Single"})
		if err != nil {
			t.Fatalf("readATSPITree: %v", err)
		}
		if snapshot.Window == nil || *snapshot.Window != (proto.PersonaControlWindow{X: 5, Y: 6, Width: 700, Height: 500, Scale: 1}) {
			t.Fatalf("window = %+v, want root extent fallback", snapshot.Window)
		}
	})

	t.Run("unreadable frame child never falls back to app bounding box", func(t *testing.T) {
		ops := buildOps()
		ops.extentsEr[screenRefKey(frame2)] = errors.New("extents failed")
		snapshot, err := readATSPITree(ctx, ops, target{App: "MultiWindow"})
		if err != nil {
			t.Fatalf("readATSPITree: %v", err)
		}
		if snapshot.Window != nil {
			t.Fatalf("window = %+v, want nil rather than app bounding box", snapshot.Window)
		}
	})
}

func TestATSPIStateActiveBitIsOneNotZero(t *testing.T) {
	for name, tc := range map[string]struct{ got, want int }{
		"invalid":  {atspiStateInvalid, 0},
		"active":   {atspiStateActive, 1},
		"armed":    {atspiStateArmed, 2},
		"enabled":  {atspiStateEnabled, 8},
		"focused":  {atspiStateFocused, 12},
		"selected": {atspiStateSelected, 23},
		"showing":  {atspiStateShowing, 25},
		"visible":  {atspiStateVisible, 30},
	} {
		if tc.got != tc.want {
			t.Fatalf("state enum constant %s = %d, want %d", name, tc.got, tc.want)
		}
	}
	if atspiStateBit([]uint32{1 << atspiStateInvalid}, atspiStateActive) {
		t.Fatal("INVALID bit 0 must not mark ACTIVE")
	}
	if !atspiStateBit([]uint32{1 << atspiStateActive}, atspiStateActive) {
		t.Fatal("ACTIVE bit 1 must mark ACTIVE")
	}

	root := dbusAccessibleRef{Service: atspiRegistryDest, Path: dbus.ObjectPath(atspiRootPath)}
	app := screenRef("app")
	frameInvalid := screenRef("frame-invalid")
	frameActive := screenRef("frame-active")
	ops := newFakeATSPIScreenOps()
	ops.childrenMap[screenRefKey(root)] = []dbusAccessibleRef{app}
	ops.childrenMap[screenRefKey(app)] = []dbusAccessibleRef{frameInvalid, frameActive}
	ops.names[screenRefKey(app)] = "StateCheck"
	ops.roles[screenRefKey(frameInvalid)] = "frame"
	ops.roles[screenRefKey(frameActive)] = "frame"
	ops.states[screenRefKey(app)] = []uint32{1 << atspiStateInvalid}
	ops.states[screenRefKey(frameInvalid)] = []uint32{1 << atspiStateInvalid, 1 << atspiStateShowing}
	ops.states[screenRefKey(frameActive)] = []uint32{1 << atspiStateActive, 1 << atspiStateShowing}
	ops.extentsMap[screenRefKey(frameInvalid)] = [4]int{1, 1, 100, 100}
	ops.extentsMap[screenRefKey(frameActive)] = [4]int{200, 200, 300, 200}

	window := resolveATSPIWindow(context.Background(), ops, app, []dbusAccessibleRef{frameInvalid, frameActive}, 0)
	if window == nil || *window != (proto.PersonaControlWindow{X: 200, Y: 200, Width: 300, Height: 200, Scale: 1}) {
		t.Fatalf("active frame selection = %+v, want bit-1 active frame", window)
	}
	snapshot, err := readATSPIScreen(context.Background(), ops)
	if err != nil {
		t.Fatalf("readATSPIScreen: %v", err)
	}
	if len(snapshot.Apps) != 1 || !snapshot.Apps[0].Active {
		t.Fatalf("active app detection = %+v, want active from frame bit 1", snapshot.Apps)
	}
	ops.states[screenRefKey(frameActive)] = []uint32{1 << atspiStateShowing}
	ops.states[screenRefKey(app)] = []uint32{1 << atspiStateInvalid}
	snapshot, err = readATSPIScreen(context.Background(), ops)
	if err != nil {
		t.Fatalf("readATSPIScreen 2: %v", err)
	}
	if len(snapshot.Apps) != 1 || snapshot.Apps[0].Active {
		t.Fatalf("INVALID bit 0 marked app active: %+v", snapshot.Apps)
	}
}

func TestATSPIScreenEnumerationSuccess(t *testing.T) {
	ops := successATSPIScreenOps()
	snapshot, err := readATSPIScreen(context.Background(), ops)
	if err != nil {
		t.Fatalf("readATSPIScreen: %v", err)
	}
	if len(snapshot.Apps) != 1 || snapshot.Apps[0].Name != "TextEdit" || !snapshot.Apps[0].Active {
		t.Fatalf("apps = %+v", snapshot.Apps)
	}
	if len(snapshot.Windows) != 1 || snapshot.Windows[0].Title != "Untitled" || !snapshot.Windows[0].OnScreen {
		t.Fatalf("windows = %+v", snapshot.Windows)
	}
}

func TestATSPIScreenEnumerationPartialFailureFailsClosed(t *testing.T) {
	root := dbusAccessibleRef{Service: atspiRegistryDest, Path: dbus.ObjectPath(atspiRootPath)}
	app := screenRef("app")
	frame := screenRef("frame")
	cases := []struct {
		name   string
		mutate func(*fakeATSPIScreenOps)
	}{
		{"root children failure", func(o *fakeATSPIScreenOps) { o.childrenEr[screenRefKey(root)] = errors.New("bus closed") }},
		{"app name failure", func(o *fakeATSPIScreenOps) { o.nameEr[screenRefKey(app)] = errors.New("name failed") }},
		{"app state failure", func(o *fakeATSPIScreenOps) { o.stateEr[screenRefKey(app)] = errors.New("state failed") }},
		{"app children failure", func(o *fakeATSPIScreenOps) { o.childrenEr[screenRefKey(app)] = errors.New("children failed") }},
		{"window role failure", func(o *fakeATSPIScreenOps) { o.roleEr[screenRefKey(frame)] = errors.New("role failed") }},
		{"window state failure", func(o *fakeATSPIScreenOps) { o.stateEr[screenRefKey(frame)] = errors.New("state failed") }},
		{"window name failure", func(o *fakeATSPIScreenOps) { o.nameEr[screenRefKey(frame)] = errors.New("name failed") }},
		{"window extents failure", func(o *fakeATSPIScreenOps) { o.extentsEr[screenRefKey(frame)] = errors.New("extents failed") }},
		{"empty app name", func(o *fakeATSPIScreenOps) { o.names[screenRefKey(app)] = "" }},
		{"empty window role", func(o *fakeATSPIScreenOps) { o.roles[screenRefKey(frame)] = "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ops := successATSPIScreenOps()
			tc.mutate(ops)
			if snapshot, err := readATSPIScreen(context.Background(), ops); err == nil {
				t.Fatalf("partial failure accepted: %+v", snapshot)
			}
		})
	}
}

func TestATSPIScreenEnumerationTruncationFailsClosed(t *testing.T) {
	root := dbusAccessibleRef{Service: atspiRegistryDest, Path: dbus.ObjectPath(atspiRootPath)}
	t.Run("too many applications", func(t *testing.T) {
		ops := newFakeATSPIScreenOps()
		for i := 0; i <= atspiMaxScreenApps; i++ {
			ops.childrenMap[screenRefKey(root)] = append(ops.childrenMap[screenRefKey(root)], screenRef("app"))
		}
		_, err := readATSPIScreen(context.Background(), ops)
		if err == nil || !strings.Contains(err.Error(), "truncated") {
			t.Fatalf("application truncation = %v", err)
		}
	})
	t.Run("too many windows", func(t *testing.T) {
		ops := newFakeATSPIScreenOps()
		app := screenRef("app")
		ops.childrenMap[screenRefKey(root)] = []dbusAccessibleRef{app}
		ops.names[screenRefKey(app)] = "TextEdit"
		for i := 0; i <= atspiMaxScreenWindows; i++ {
			ops.childrenMap[screenRefKey(app)] = append(ops.childrenMap[screenRefKey(app)], screenRef("frame"))
		}
		_, err := readATSPIScreen(context.Background(), ops)
		if err == nil || !strings.Contains(err.Error(), "truncated") {
			t.Fatalf("window truncation = %v", err)
		}
	})
	t.Run("too many application children", func(t *testing.T) {
		ops := newFakeATSPIScreenOps()
		app := screenRef("app")
		ops.childrenMap[screenRefKey(root)] = []dbusAccessibleRef{app}
		ops.names[screenRefKey(app)] = "TextEdit"
		for i := 0; i <= atspiMaxAppChildren; i++ {
			ops.childrenMap[screenRefKey(app)] = append(ops.childrenMap[screenRefKey(app)], screenRef("frame"))
		}
		_, err := readATSPIScreen(context.Background(), ops)
		if err == nil || !strings.Contains(err.Error(), "truncated") {
			t.Fatalf("children truncation = %v", err)
		}
	})
}

type recordingPropertyObject struct {
	dbus.BusObject
	property string
}

func (r *recordingPropertyObject) GetProperty(name string) (dbus.Variant, error) {
	if !strings.Contains(name, ".") {
		return dbus.Variant{}, errors.New("dbus: invalid property " + name)
	}
	r.property = name
	return dbus.MakeVariant("value"), nil
}

func TestATSPIPropertyReadsUseQualifiedInterfaceNames(t *testing.T) {
	obj := &recordingPropertyObject{}
	got, err := atspiStringProperty(obj, atspiNameProperty)
	if err != nil || got != "value" || obj.property != "org.a11y.atspi.Accessible.Name" {
		t.Fatalf("name property = %q %q err=%v", got, obj.property, err)
	}
	got, err = atspiStringProperty(obj, atspiDescriptionProperty)
	if err != nil || got != "value" || obj.property != "org.a11y.atspi.Accessible.Description" {
		t.Fatalf("description property = %q %q err=%v", got, obj.property, err)
	}
}

func TestATSPIRoleNameMappingUsesRealEnumValues(t *testing.T) {
	cases := map[uint32]string{
		2:  "alert",
		7:  "check box",
		8:  "check menu item",
		11: "combo box",
		16: "dialog",
		19: "file chooser",
		23: "frame",
		29: "label",
		32: "list item",
		33: "menu",
		35: "menu item",
		37: "page tab",
		39: "panel",
		40: "password text",
		43: "button",
		44: "radio button",
		45: "radio menu item",
		48: "scroll bar",
		51: "slider",
		52: "spin button",
		56: "table cell",
		61: "text",
		62: "toggle button",
		69: "window",
		75: "application",
		79: "entry",
		83: "heading",
		88: "link",
		91: "tree item",
	}
	for number, want := range cases {
		if got := atspiRoleName(number); got != want {
			t.Errorf("atspiRoleName(%d) = %q, want %q", number, got, want)
		}
	}
	if got := atspiRoleName(999); got != "" {
		t.Errorf("atspiRoleName(999) = %q, want empty", got)
	}
}

func TestATSPIRoleInteractiveAliases(t *testing.T) {
	for _, role := range []string{
		"button", "push button", "toggle button", "checkbox", "check box", "radio", "radio button",
		"menu item", "menu item checkbox", "menu item radio", "check menu item", "radio menu item",
		"text", "text box", "entry", "input", "search box", "password text", "password", "combo box",
		"tab", "page tab", "switch", "link", "list item", "tree item", "slider", "spin button",
		"scroll bar", "table cell", "cell", "grid cell", "option", "heading",
	} {
		if !atspiRoleInteractive(role) {
			t.Errorf("atspiRoleInteractive(%q) = false, want true", role)
		}
	}
	for _, role := range []string{"", "label", "panel", "frame", "window", "application"} {
		if atspiRoleInteractive(role) {
			t.Errorf("atspiRoleInteractive(%q) = true, want false", role)
		}
	}
}

func hangListener(t *testing.T, listener net.Listener) <-chan net.Conn {
	t.Helper()
	accepted := make(chan net.Conn, 4)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			accepted <- conn
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		for {
			select {
			case conn := <-accepted:
				_ = conn.Close()
			default:
				return
			}
		}
	})
	return accepted
}

func TestDetectLinuxBackendXDGRuntimeBusFallback(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	t.Setenv("XDG_SESSION_TYPE", "wayland")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	t.Setenv("XDG_RUNTIME_DIR", dir)
	busPath := filepath.Join(dir, "bus")
	if err := os.WriteFile(busPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	backend, errMsg := detectLinuxBackend(os.Getenv)
	if backend != "wayland-portal" || errMsg != "" {
		t.Fatalf("detectLinuxBackend = %q %q, want wayland-portal", backend, errMsg)
	}
	caps := newDefaultPlatform().capabilities(context.Background())
	if !caps.Available || caps.DisplayBackend != "wayland-portal" || caps.Consent != "required" {
		t.Fatalf("capabilities = %+v", caps)
	}

	if err := os.Remove(busPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(busPath, 0o700); err != nil {
		t.Fatal(err)
	}
	backend, errMsg = detectLinuxBackend(os.Getenv)
	if backend != "unavailable" || errMsg == "" {
		t.Fatalf("directory bus path = %q %q, want unavailable", backend, errMsg)
	}
}

func TestDetectLinuxBackendXDGFallbackMissingBusFailsClosed(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	t.Setenv("XDG_SESSION_TYPE", "wayland")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	t.Setenv("XDG_RUNTIME_DIR", dir)
	backend, errMsg := detectLinuxBackend(os.Getenv)
	if backend != "unavailable" || errMsg == "" {
		t.Fatalf("detectLinuxBackend = %q %q, want unavailable", backend, errMsg)
	}
	caps := newDefaultPlatform().capabilities(context.Background())
	if caps.Available || caps.DisplayBackend != "unavailable" || caps.Consent != "unavailable" {
		t.Fatalf("capabilities = %+v", caps)
	}
}

func TestDBusBusAddressParsing(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		want    []dbusBusAddress
		wantErr bool
	}{
		{"unix path", "unix:path=/tmp/bus,guid=abc", []dbusBusAddress{{network: "unix", address: "/tmp/bus"}}, false},
		{"unix abstract", "unix:abstract=/tmp/dbus-abc", []dbusBusAddress{{network: "unix", address: "@/tmp/dbus-abc"}}, false},
		{"unix percent path", "unix:path=/tmp/my%20bus%2C1", []dbusBusAddress{{network: "unix", address: "/tmp/my bus,1"}}, false},
		{"unix percent abstract", "unix:abstract=/tmp/a%2Fb", []dbusBusAddress{{network: "unix", address: "@/tmp/a/b"}}, false},
		{"tcp default", "tcp:host=127.0.0.1,port=1234", []dbusBusAddress{{network: "tcp", address: "127.0.0.1:1234"}}, false},
		{"tcp ipv4", "tcp:host=127.0.0.1,port=1234,family=ipv4", []dbusBusAddress{{network: "tcp4", address: "127.0.0.1:1234"}}, false},
		{"tcp ipv6", "tcp:host=::1,port=1234,family=ipv6", []dbusBusAddress{{network: "tcp6", address: "[::1]:1234"}}, false},
		{"multiple ordered", "unix:path=/one;tcp:host=localhost,port=2", []dbusBusAddress{{network: "unix", address: "/one"}, {network: "tcp", address: "localhost:2"}}, false},
		{"skip unsupported entry", "nonce-tcp:host=x,port=1,noncefile=/x;unix:path=/two", []dbusBusAddress{{network: "unix", address: "/two"}}, false},
		{"unix both path and abstract", "unix:path=/a,abstract=/b", nil, true},
		{"unix missing target", "unix:guid=x", nil, true},
		{"tcp missing port", "tcp:host=localhost", nil, true},
		{"tcp bad family", "tcp:host=localhost,port=1,family=ipx", nil, true},
		{"unsupported only", "nonce-tcp:host=x,port=1", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseDBusBusAddresses(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseDBusBusAddresses(%q) = %+v, want error", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseDBusBusAddresses(%q): %v", tc.raw, err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("parseDBusBusAddresses(%q) = %+v, want %+v", tc.raw, got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("candidate %d = %+v, want %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestSessionBusAddressesFallback(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/from/env")
	got, err := sessionBusAddresses()
	if err != nil || len(got) != 1 || got[0].network != "unix" || got[0].address != "/from/env" {
		t.Fatalf("env addresses = %+v err=%v", got, err)
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/42")
	got, err = sessionBusAddresses()
	want := filepath.Join("/run/user/42", "bus")
	if err != nil || len(got) != 1 || got[0].network != "unix" || got[0].address != want {
		t.Fatalf("runtime dir fallback = %+v err=%v, want %q", got, err, want)
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	if _, err := sessionBusAddresses(); !errors.Is(err, errUnavailable) {
		t.Fatalf("missing address error = %v, want unavailable", err)
	}
}

func TestDialSessionBusPersistentFallsBackToSecondAddress(t *testing.T) {
	dir := t.TempDir()
	second := filepath.Join(dir, "bus")
	listener, err := net.Listen("unix", second)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	accepted := hangListener(t, listener)
	first := filepath.Join(dir, "missing-bus")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+first+";unix:path="+second)
	oldTimeout := dialTimeout
	dialTimeout = 200 * time.Millisecond
	t.Cleanup(func() { dialTimeout = oldTimeout })

	start := time.Now()
	conn, err := dialSessionBusPersistent()
	elapsed := time.Since(start)
	if err == nil {
		_ = conn.Close()
		t.Fatal("dial succeeded on hanging fallback bus")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("fallback dial error = %v, want deadline exceeded", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("fallback dial took %s", elapsed)
	}
	select {
	case <-accepted:
	case <-time.After(time.Second):
		t.Fatal("dial did not fall back to the second address")
	}
}

func TestDialSessionBusPersistentTCPAddress(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	accepted := hangListener(t, listener)
	port := listener.Addr().(*net.TCPAddr).Port
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", fmt.Sprintf("tcp:host=127.0.0.1,port=%d,family=ipv4", port))
	oldTimeout := dialTimeout
	dialTimeout = 200 * time.Millisecond
	t.Cleanup(func() { dialTimeout = oldTimeout })

	start := time.Now()
	conn, err := dialSessionBusPersistent()
	elapsed := time.Since(start)
	if err == nil {
		_ = conn.Close()
		t.Fatal("dial succeeded on hanging tcp bus")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("tcp dial error = %v, want deadline exceeded", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("tcp dial took %s", elapsed)
	}
	select {
	case <-accepted:
	case <-time.After(time.Second):
		t.Fatal("dial did not connect to tcp address")
	}
}

func TestDialSessionBusPersistentPercentDecodedPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bus with space")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	accepted := hangListener(t, listener)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+strings.ReplaceAll(path, " ", "%20"))
	oldTimeout := dialTimeout
	dialTimeout = 200 * time.Millisecond
	t.Cleanup(func() { dialTimeout = oldTimeout })

	conn, err := dialSessionBusPersistent()
	if err == nil {
		_ = conn.Close()
		t.Fatal("dial succeeded on hanging percent-encoded bus")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("percent path dial error = %v, want deadline exceeded", err)
	}
	select {
	case <-accepted:
	case <-time.After(time.Second):
		t.Fatal("dial did not decode percent-encoded unix path")
	}
}

func TestDialSessionBusPersistentHangingBusTimesOut(t *testing.T) {
	dir, err := os.MkdirTemp("", "pbus")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "bus")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	accepted := make(chan net.Conn, 4)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			accepted <- conn
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		for {
			select {
			case conn := <-accepted:
				_ = conn.Close()
			default:
				return
			}
		}
	})
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+path)
	oldTimeout := dialTimeout
	dialTimeout = 150 * time.Millisecond
	t.Cleanup(func() { dialTimeout = oldTimeout })

	if parsed, err := parseDBusBusAddresses("unix:path=" + path + ",guid=abc"); err != nil || len(parsed) != 1 || parsed[0].network != "unix" || parsed[0].address != path {
		t.Fatalf("parseDBusBusAddresses = %+v err=%v", parsed, err)
	}

	start := time.Now()
	conn, err := dialSessionBusPersistent()
	elapsed := time.Since(start)
	if err == nil {
		_ = conn.Close()
		t.Fatal("dial succeeded on a hanging bus")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("hanging dial error = %v, want deadline exceeded", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("hanging dial took %s, want bounded by dialTimeout", elapsed)
	}

	platform := &linuxPlatform{backend: "wayland-portal", consent: "required"}
	if _, err := platform.startPortalSession(context.Background()); err == nil {
		t.Fatal("startPortalSession succeeded on a hanging bus")
	}
	caps := platform.capabilities(context.Background())
	if !caps.Available || caps.Consent != "required" || !strings.Contains(caps.LastError, "timed out") {
		t.Fatalf("hanging bus left backend sticky: %+v", caps)
	}
}

func TestPortalStreamIDParsing(t *testing.T) {
	cases := []struct {
		name  string
		value any
		want  uint32
		ok    bool
	}{
		{"first stream", []interface{}{[]interface{}{uint32(42), map[string]dbus.Variant{}}}, 42, true},
		{"second stream", []interface{}{[]interface{}{uint32(0), map[string]dbus.Variant{}}, []interface{}{uint32(7), map[string]dbus.Variant{}}}, 7, true},
		{"int32 stream", []interface{}{[]interface{}{int32(9), map[string]dbus.Variant{}}}, 9, true},
		{"empty streams", []interface{}{}, 0, false},
		{"zero stream", []interface{}{[]interface{}{uint32(0), map[string]dbus.Variant{}}}, 0, false},
		{"malformed", "not-a-stream-list", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := streamIDFromValue(tc.value)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("streamIDFromValue(%s) = %d ok=%v, want %d ok=%v", tc.name, got, ok, tc.want, tc.ok)
			}
		})
	}
	if _, ok := portalStreamID(map[string]dbus.Variant{}); ok {
		t.Fatal("missing streams result reported a stream")
	}
}

func TestProcessNameFromCmdlinePreservesLongProtectedNames(t *testing.T) {
	name := processNameFromCmdline([]byte("/usr/bin/gnome-control-center\x00--overview\x00"))
	if name != "gnome-control-center" {
		t.Fatalf("processNameFromCmdline = %q", name)
	}
	if !isProtectedLinuxApp(name, "") {
		t.Fatalf("long protected app name %q not recognized", name)
	}
	for _, raw := range [][]byte{nil, []byte("\x00"), []byte("/")} {
		if got := processNameFromCmdline(raw); got != "" {
			t.Fatalf("processNameFromCmdline(%q) = %q, want empty", raw, got)
		}
	}
}

func TestPortalConsentTimeoutAndTransientState(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	t.Setenv("XDG_RUNTIME_DIR", "")
	if portalConsentTimeout < 30*time.Second {
		t.Fatalf("portal consent timeout = %s, want at least 30s", portalConsentTimeout)
	}
	if got := portalConsentForError(errConsentDenied); got != "denied" {
		t.Fatalf("denied consent state = %q", got)
	}
	if got := portalConsentForError(context.DeadlineExceeded); got != "required" {
		t.Fatalf("timeout consent state = %q, want retryable required", got)
	}
	if got := portalConsentForError(errors.New("bus error")); got != "required" {
		t.Fatalf("transient portal error consent state = %q, want retryable required", got)
	}
	if reason := portalFailureReason(context.DeadlineExceeded); !strings.Contains(reason, "timed out") {
		t.Fatalf("timeout reason = %q", reason)
	}

	p := &linuxPlatform{backend: "wayland-portal", consent: "required"}
	p.setPortalFailure(context.DeadlineExceeded)
	caps := p.capabilities(context.Background())
	if !caps.Available || caps.Consent != "required" || !strings.Contains(caps.LastError, "timed out") {
		t.Fatalf("timeout capabilities = %+v", caps)
	}
	p.setPortalSuccess()
	caps = p.capabilities(context.Background())
	if !caps.Available || caps.Consent != "granted" || caps.LastError != "" {
		t.Fatalf("granted capabilities = %+v", caps)
	}
	p.setPortalFailure(errConsentDenied)
	caps = p.capabilities(context.Background())
	if caps.Available || caps.Consent != "denied" {
		t.Fatalf("denied capabilities = %+v", caps)
	}
}

func TestPortalKeysymValues(t *testing.T) {
	cases := map[string]int32{
		"ctrl":   0xffe3,
		"return": 0xff0d,
		"f1":     0xffbe,
		"f12":    0xffc9,
		"a":      int32('a'),
		"\u00e9": int32(0x01000000 | 0xe9),
	}
	for name, want := range cases {
		got, ok := keyToKeysym(name)
		if !ok || got != want {
			t.Errorf("keyToKeysym(%q) = %d ok=%v, want %d", name, got, ok, want)
		}
	}
	if _, ok := keyToKeysym("not-a-key"); ok {
		t.Error("unknown key reported valid")
	}
}

func TestEvdevHumanEventClassification(t *testing.T) {
	offset := 2 * strconv.IntSize / 8
	event := func(eventType uint16, value int32) []byte {
		data := make([]byte, offset+8)
		binary.NativeEndian.PutUint16(data[offset:offset+2], eventType)
		binary.NativeEndian.PutUint32(data[offset+4:offset+8], uint32(value))
		return data
	}
	cases := []struct {
		name string
		data []byte
		want bool
	}{
		{"key press", event(1, 1), true},
		{"key release", event(1, 0), false},
		{"key autorepeat", event(1, 2), true},
		{"relative motion", event(2, -1), true},
		{"absolute motion", event(3, 1), true},
		{"sync", event(0, 1), false},
		{"short buffer", []byte{1, 2, 3}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := evdevHumanEvent(tc.data); got != tc.want {
				t.Fatalf("evdevHumanEvent(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestX11ParsingRejectsPartialOrTruncatedWindows(t *testing.T) {
	ids, err := parseWindowIDs("11\n22\n33\n", 3)
	if err != nil || len(ids) != 3 || ids[0] != 11 || ids[2] != 33 {
		t.Fatalf("parseWindowIDs valid = %v err=%v", ids, err)
	}
	if _, err := parseWindowIDs("1\n2\n3\n4\n", 3); err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Fatalf("parseWindowIDs truncation = %v", err)
	}
	if _, err := parseWindowIDs("1\nnot-a-window\n", 10); err == nil {
		t.Fatal("parseWindowIDs accepted invalid id")
	}
	if _, err := parseWindowIDs("0\n", 10); err == nil {
		t.Fatal("parseWindowIDs accepted zero id")
	}

	x, y, width, height, err := parseShellGeometry("WINDOW=1\nX=10\nY=20\nWIDTH=800\nHEIGHT=600\nSCREEN=0\n")
	if err != nil || x != 10 || y != 20 || width != 800 || height != 600 {
		t.Fatalf("parseShellGeometry valid = %d %d %d %d err=%v", x, y, width, height, err)
	}
	for _, bad := range []string{
		"WINDOW=1\nX=10\nY=20\nWIDTH=800\n",
		"WINDOW=1\nX=bad\nY=20\nWIDTH=800\nHEIGHT=600\n",
		"WINDOW=1\nnot-a-line\n",
	} {
		if _, _, _, _, err := parseShellGeometry(bad); err == nil {
			t.Fatalf("parseShellGeometry accepted incomplete input %q", bad)
		}
	}
}

func TestATSPIScreenEnumerationNormalizesWindowRole(t *testing.T) {
	root := dbusAccessibleRef{Service: atspiRegistryDest, Path: dbus.ObjectPath(atspiRootPath)}
	app := screenRef("app")
	frame := screenRef("frame")
	ops := newFakeATSPIScreenOps()
	ops.childrenMap[screenRefKey(root)] = []dbusAccessibleRef{app}
	ops.childrenMap[screenRefKey(app)] = []dbusAccessibleRef{frame}
	ops.names[screenRefKey(app)] = "DialogApp"
	ops.names[screenRefKey(frame)] = "Confirm"
	ops.roles[screenRefKey(frame)] = " Alert Dialog "
	ops.states[screenRefKey(app)] = []uint32{1 << atspiStateActive}
	ops.states[screenRefKey(frame)] = []uint32{1 << atspiStateShowing}
	ops.extentsMap[screenRefKey(frame)] = [4]int{10, 20, 300, 150}

	snapshot, err := readATSPIScreen(context.Background(), ops)
	if err != nil {
		t.Fatalf("readATSPIScreen: %v", err)
	}
	if len(snapshot.Windows) != 1 {
		t.Fatalf("windows = %+v, want one normalized alert dialog window", snapshot.Windows)
	}
	window := snapshot.Windows[0]
	if window.AppName != "DialogApp" || window.Title != "Confirm" || !window.OnScreen {
		t.Fatalf("window = %+v, want normalized alert dialog metadata", window)
	}
	if window.Bounds == nil || *window.Bounds != (proto.PersonaControlScreenRect{X: 10, Y: 20, Width: 300, Height: 150}) {
		t.Fatalf("window bounds = %+v, want extents", window.Bounds)
	}
}
