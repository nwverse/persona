// Package mailtest provides test fixtures for driving the standalone
// extensions/mail binary and simulating mail archive reads in server tests.
//
//persona:layer testkit
package mailtest

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/nwverse/persona/sdk/go/mailwire"
	"github.com/nwverse/persona/sdk/go/textfmt"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/mailhost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/secretkey"
)

const (
	MailID           = "mail"
	ArchivePageSize  = 40
	ArchivePageLimit = 5
)

var (
	binOnce sync.Once
	binPath string
	binErr  error

	toolsOnce sync.Once
	toolsList []proto.Tool
	toolsErr  error
)

func extDir() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		cand := filepath.Join(dir, "extensions", "mail", "persona-extension.json")
		if _, err := os.Stat(cand); err == nil {
			return filepath.Join(dir, "extensions", "mail"), nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("could not locate extensions/mail from %s", dir)
		}
		dir = parent
	}
}

// Binary builds the standalone extensions/mail binary once per test process.
func Binary(t *testing.T) string {
	t.Helper()
	binOnce.Do(func() {
		dir, err := extDir()
		if err != nil {
			binErr = err
			return
		}
		tmp, err := os.MkdirTemp("", "persona-mail-ext-*")
		if err != nil {
			binErr = err
			return
		}
		bin := filepath.Join(tmp, "mail")
		cmd := exec.Command("go", "build", "-o", bin, ".")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			binErr = fmt.Errorf("build extensions/mail: %w: %s", err, out)
			return
		}
		binPath = bin
	})
	if binErr != nil {
		t.Fatal(binErr)
	}
	return binPath
}

// Tools loads the standalone extensions/mail MCP tool catalog once per test process.
func Tools() ([]proto.Tool, error) {
	toolsOnce.Do(func() {
		dir, err := extDir()
		if err != nil {
			toolsErr = err
			return
		}
		raw, err := os.ReadFile(filepath.Join(dir, "internal", "program", "tools.json"))
		if err != nil {
			toolsErr = err
			return
		}
		var tools []proto.Tool
		if err := json.Unmarshal(raw, &tools); err != nil {
			toolsErr = err
			return
		}
		toolsList = tools
	})
	return toolsList, toolsErr
}

// RunStandalone launches bin connected to stdio.
func RunStandalone(ctx context.Context, bin string) error {
	cmd := exec.CommandContext(ctx, bin)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// RunChildIfRequested launches the standalone mail binary when the test binary
// is re-executed with subcommand "mail" and a bin hint env/file is present.
func RunChildIfRequested() {
	if len(os.Args) < 2 || os.Args[1] != MailID {
		return
	}
	bin := os.Getenv("PERSONA_TEST_MAIL_BIN")
	if bin == "" {
		if data, err := os.ReadFile(filepath.Join(os.Getenv("PERSONA_PLUGIN_DATA"), ".mail-bin")); err == nil {
			bin = strings.TrimSpace(string(data))
		}
	}
	if bin == "" {
		return
	}
	if err := RunStandalone(context.Background(), bin); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

// RetiredManifest reads the frozen retired_manifests/mail.json from the repo.
func RetiredManifest(t *testing.T) []byte {
	t.Helper()
	dir, err := extDir()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Dir(dir)), "server", "internal", "modules", "all", "retired_manifests", "mail.json"))
	if err != nil {
		t.Fatalf("read retired mail manifest: %v", err)
	}
	return raw
}

// WriteBinHint records the standalone binary path in the manager's mail data dir
// so clean-env built-in subprocesses can locate it.
func WriteBinHint(t *testing.T, managerDir string) {
	t.Helper()
	bin := os.Getenv("PERSONA_TEST_MAIL_BIN")
	if bin == "" {
		bin = Binary(t)
	}
	dataDir := filepath.Join(managerDir, "extensions", "data", MailID)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, ".mail-bin"), []byte(bin), 0o600); err != nil {
		t.Fatal(err)
	}
}

// RunIsolated re-execs testName in an isolated subprocess when not already inside
// one, returning true if the parent handled the run.
func RunIsolated(t *testing.T, testName string) bool {
	t.Helper()
	if os.Getenv("PERSONA_TEST_MAIL_HANDOFF_HOST") != "" {
		return false
	}
	bin := Binary(t)
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+testName+"$", "-test.v")
	cmd.Env = append(os.Environ(), "PERSONA_TEST_MAIL_HANDOFF_HOST=1", "PERSONA_TEST_MAIL_BIN="+bin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated mail handoff test %s: %v\n%s", testName, err, out)
	}
	t.Logf("%s", out)
	return true
}

// StandardDescriptor builds the synthetic built-in mail descriptor backed by
// the standalone extensions/mail binary for isolated handoff tests.
func StandardDescriptor(t *testing.T) builtinext.StandardExtension {
	t.Helper()
	bin := os.Getenv("PERSONA_TEST_MAIL_BIN")
	if bin == "" {
		bin = Binary(t)
		t.Setenv("PERSONA_TEST_MAIL_BIN", bin)
	}
	return builtinext.StandardExtension{
		Module: MailID, Subcommand: MailID, Summary: "Run the Mail connector",
		Manifest:         RetiredManifest(t),
		Run:              func(ctx context.Context, _ string) error { return RunStandalone(ctx, bin) },
		EnabledByDefault: true, AutoHandoff: true,
	}
}

// StagePackageDir writes a packaged standalone extensions/mail directory with manifest.
func StagePackageDir(t *testing.T, manifest []byte) string {
	t.Helper()
	bin := Binary(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFile), manifest, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	wrapper := fmt.Sprintf("#!/bin/sh\nexec %q\n", bin)
	for _, target := range []string{"linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64"} {
		if err := os.WriteFile(filepath.Join(dir, "bin", "mail-"+target), []byte(wrapper), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// Fixture runs the standalone extensions/mail binary over stdio RPC against a local store.
type Fixture struct {
	*mailhost.Client
	proc   *host.Proc
	closed bool
	mu     sync.Mutex
	tools  []proto.Tool
}

func (f *Fixture) BindRun(ctx context.Context) (context.Context, context.CancelFunc, bool) {
	f.mu.Lock()
	closed := f.closed
	f.mu.Unlock()
	if closed {
		return nil, nil, false
	}
	return f.proc.BindRun(ctx)
}

func (f *Fixture) Close() error {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return nil
	}
	f.closed = true
	f.mu.Unlock()
	f.proc.Stop()
	return nil
}

func (f *Fixture) Tools() []proto.Tool { return f.tools }

func (f *Fixture) CallTool(ctx context.Context, name string, args json.RawMessage) (string, error) {
	var out wire.ConnectorCallResult
	in := sdk.Call{
		ConnectorCallParams: wire.ConnectorCallParams{Contribution: MailID, Name: name, Args: args},
		Language:            string(i18n.From(ctx)),
	}
	if err := f.Client.Invoke(ctx, "tools.call", in, &out); err != nil {
		return "", err
	}
	return out.Text, nil
}

func (f *Fixture) Changes(ctx context.Context, cursor string) (sdk.Changes, error) {
	var out sdk.Changes
	err := f.Client.Invoke(ctx, "archive.changes", wire.ConnectorChangesParams{
		Contribution: MailID,
		Cursor:       cursor,
	}, &out)
	return out, err
}

// Open starts a standalone extensions/mail fixture against dir, rows, and box.
func Open(t *testing.T, dir string, rows mailwire.Store, box *secretkey.Box) *Fixture {
	t.Helper()
	bin := Binary(t)
	tools, err := Tools()
	if err != nil {
		t.Fatal(err)
	}
	proc := host.Start(context.Background(), host.Spec{
		ID:        MailID,
		Name:      "Mail",
		Command:   bin,
		RPC:       true,
		Startup:   true,
		RPCBounds: host.DefaultRPCLimits(MailID, func(string, ...any) {}),
		Init: func(context.Context) (extension.InitializeParams, error) {
			return extension.InitializeParams{
				Extension: extension.ExtensionInfo{ID: MailID, Version: "1.0.0", DataDir: dir},
				Active:    map[string][]string{"connectors": {MailID}},
			}, nil
		},
		Handle: func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			if strings.HasPrefix(method, "mailstore.") {
				return mailhost.StoreCall(ctx, dir, rows, box, sdk.RuntimeConfig{}, method, params)
			}
			return nil, errors.New("unsupported host method: " + method)
		},
	})
	f := &Fixture{proc: proc, tools: tools}
	f.Client = mailhost.NewClient(func(ctx context.Context, method string, in, out any) error {
		f.mu.Lock()
		closed := f.closed
		f.mu.Unlock()
		if closed {
			return mailhost.ErrUnavailable
		}
		return proc.Call(ctx, method, in, out)
	})
	t.Cleanup(func() { _ = f.Close() })
	return f
}

type archiveCursor struct {
	top, validity, epoch, newest, holeFloor, holeTop uint32
}

func (st *archiveCursor) fields() map[string]*uint32 {
	return map[string]*uint32{"": &st.top, "#v": &st.validity, "#e": &st.epoch, "#t": &st.newest, "#f": &st.holeFloor, "#h": &st.holeTop}
}

type mockArchive struct {
	cursors           map[string]json.RawMessage
	list              func(context.Context, mailwire.ListOptions) (*mailwire.ListResult, error)
	now               time.Time
	original          string
	rebuild, advanced bool
}

func newMockArchive(raw string, list func(context.Context, mailwire.ListOptions) (*mailwire.ListResult, error), now time.Time) *mockArchive {
	a := &mockArchive{original: raw, list: list, now: now, cursors: make(map[string]json.RawMessage)}
	if raw != "" && (json.Unmarshal([]byte(raw), &a.cursors) != nil || a.cursors == nil) {
		a.cursors = make(map[string]json.RawMessage)
		a.rebuild = true
	}
	return a
}

func (a *mockArchive) Cursor(complete bool) string {
	if !a.advanced || a.rebuild && !complete {
		return a.original
	}
	raw, _ := json.Marshal(a.cursors)
	return string(raw)
}

func (a *mockArchive) load(key string) (archiveCursor, bool) {
	var st archiveCursor
	invalid := a.rebuild
	for suffix, value := range st.fields() {
		if raw, ok := a.cursors[key+suffix]; ok && json.Unmarshal(raw, value) != nil {
			invalid = true
		}
	}
	if _, ok := a.cursors[key]; !ok && st != (archiveCursor{}) {
		invalid = true
	}
	if st.holeTop == 0 {
		invalid = invalid || st.holeFloor != 0
	} else {
		invalid = invalid || st.holeFloor == 0 || st.holeFloor >= st.holeTop || st.holeTop > st.top
	}
	return st, invalid
}

func (a *mockArchive) store(key string, st archiveCursor) {
	for suffix, v := range st.fields() {
		if suffix != "" && *v == 0 {
			delete(a.cursors, key+suffix)
		} else {
			a.cursors[key+suffix], _ = json.Marshal(*v)
		}
	}
}

func pageReaches(page *mailwire.ListResult, floor uint32) bool {
	return !page.HasMore || page.NextBeforeUID <= floor+1
}

func (a *mockArchive) readFolder(ctx context.Context, account mailwire.MailAccountID, box string) (mailwire.ArchivePage, error) {
	var result mailwire.ArchivePage
	if err := ctx.Err(); err != nil {
		return result, err
	}
	key := assistantwire.MailFolderKey(account.String(), box)
	st, invalid := a.load(key)
	before := st
	if st.epoch != 0 && st.validity == 0 {
		return result, errors.New("mail archive identity epoch has no known validity")
	}
	list := func(before uint32) (*mailwire.ListResult, error) {
		page, err := a.list(ctx, mailwire.ListOptions{AccountID: account, Mailbox: box, Limit: ArchivePageSize, BeforeUID: before})
		if err == nil && page.HasMore && (page.NextBeforeUID == 0 || before != 0 && page.NextBeforeUID >= before) {
			return nil, errors.New("mail: invalid page boundary")
		}
		return page, err
	}
	res, err := list(0)
	if canceled := ctx.Err(); canceled != nil {
		return result, canceled
	}
	if err != nil {
		result.FirstErr = err
		return result, nil
	}
	invalid = invalid || res.UIDNext != 0 && st.top >= res.UIDNext
	changed := st.validity != 0 && res.UIDValidity != 0 && st.validity != res.UIDValidity
	seed := (invalid || changed) && st.newest == 0
	var after time.Time
	if changed {
		if st.epoch == ^uint32(0) {
			return result, errors.New("mail archive identity epoch exhausted")
		}
		st.epoch++
	}
	if changed || invalid {
		if st.newest != 0 {
			after = time.Unix(int64(st.newest), 0)
		}
		st.top, st.holeFloor, st.holeTop = 0, 0, 0
	}
	if res.UIDValidity != 0 {
		st.validity = res.UIDValidity
	}
	take := func(m mailwire.MailSummary) {
		at, _ := time.Parse(time.RFC3339, m.Date)
		if !after.IsZero() && !at.After(after) {
			return
		}
		if t := min(at.Unix(), a.now.Unix()); t > 0 && uint32(t) > st.newest {
			st.newest = uint32(t)
		}
		if seed {
			return
		}
		id := fmt.Sprint(m.UID)
		if st.epoch != 0 {
			id = fmt.Sprintf("v%d-e%d:%d", st.validity, st.epoch, m.UID)
		}
		if key != account.String() {
			id = key + ":" + id
		}
		result.Messages = append(result.Messages, sdk.ArchiveMessage{Summary: m, Receipt: id})
	}
	pages := 1
	fill := func() {
		for ; st.holeTop != 0 && pages < ArchivePageLimit; pages++ {
			if ctx.Err() != nil {
				return
			}
			page, err := list(st.holeTop)
			if err != nil || page.UIDValidity != 0 && page.UIDValidity != st.validity {
				result.GapErr = err
				if result.GapErr == nil {
					result.GapErr = errors.New("mail: inconsistent archive page")
				}
				pages = ArchivePageLimit
				return
			}
			for _, m := range page.Messages {
				if m.UID > st.holeFloor && m.UID < st.holeTop {
					take(m)
				}
			}
			if pageReaches(page, st.holeFloor) {
				st.holeFloor, st.holeTop = 0, 0
			} else {
				st.holeTop = page.NextBeforeUID
			}
		}
	}
	fill()
	if reached := pageReaches(res, st.top); st.holeTop == 0 || reached {
		top := st.top
		for _, m := range res.Messages {
			if m.UID > st.top {
				take(m)
				top = max(top, m.UID)
			}
		}
		if st.top > 0 && !reached {
			st.holeFloor, st.holeTop = st.top, res.NextBeforeUID
			top = max(top, res.NextBeforeUID)
		}
		st.top = top
	}
	fill()
	if err := ctx.Err(); err != nil {
		return mailwire.ArchivePage{}, err
	}
	slices.SortFunc(result.Messages, func(a, b sdk.ArchiveMessage) int { return cmp.Compare(a.Summary.UID, b.Summary.UID) })
	result.More = st.holeTop != 0
	if _, exists := a.cursors[key]; invalid || !exists || st != before {
		a.advanced = true
		a.store(key, st)
	}
	return result, nil
}

func readCode(err error) string {
	var ne net.Error
	switch {
	case err == nil:
		return ""
	case errors.Is(err, mailwire.ErrLoginRefused):
		return "login_refused"
	case errors.Is(err, mailwire.ErrTimedOut) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	}
	return "failed"
}

func preferCode(current, next string) string {
	if current == "" || next == "login_refused" {
		return next
	}
	return current
}

// CollectMockArchive simulates the mail extension's archive collector against an
// in-memory mailwire.Service for tests that inject per-account or per-folder faults.
func CollectMockArchive(ctx context.Context, m mailwire.Service, cursor string) (sdk.Changes, error) {
	var out sdk.Changes
	out.Next = cursor
	accounts, err := m.ListAccounts()
	note := func(stage string, id mailwire.MailAccountID, code string) {
		out.Notes = append(out.Notes, sdk.SyncNote{Stage: "archive_" + stage, Account: id, Code: code})
	}
	note("accounts", "", readCode(err))
	if err != nil {
		out.Failure = readCode(err)
		return out, ctx.Err()
	}
	archive := newMockArchive(cursor, m.ListMessages, time.Now())
	for _, a := range accounts {
		out.Accounts = append(out.Accounts, a.ID)
	}
	type folderJob struct {
		account mailwire.MailAccount
		box     string
	}
	type acctState struct {
		account               mailwire.MailAccount
		code, summaries, gaps string
		discovered, more      bool
		skip                  bool
	}
	var states []*acctState
	var jobs []folderJob
	for _, a := range accounts {
		boxes, err := m.IntakeMailboxes(ctx, a.ID.String())
		st := &acctState{account: a, code: readCode(err), discovered: err == nil}
		states = append(states, st)
		note("folders", a.ID, st.code)
		if st.code == "login_refused" || st.code == "timeout" {
			continue
		}
		if err != nil {
			boxes = []string{"INBOX"}
		}
		for _, box := range boxes {
			jobs = append(jobs, folderJob{account: a, box: box})
		}
	}
	stateByID := map[mailwire.MailAccountID]*acctState{}
	for _, st := range states {
		stateByID[st.account.ID] = st
	}
	for _, job := range jobs {
		st := stateByID[job.account.ID]
		if st.skip {
			continue
		}
		page, err := archive.readFolder(ctx, job.account.ID, job.box)
		if err != nil {
			if readCode(err) != "timeout" && !errors.Is(err, mailwire.ErrLoginRefused) {
				return sdk.Changes{}, err
			}
			page.FirstErr = err
		}
		first, gap := readCode(page.FirstErr), readCode(page.GapErr)
		st.summaries = preferCode(st.summaries, first)
		st.gaps = preferCode(st.gaps, gap)
		st.more = st.more || page.More
		out.More = out.More || page.More
		st.skip = first == "timeout" || gap == "timeout" || first == "login_refused" || gap == "login_refused"
		for _, item := range page.Messages {
			msg := item.Summary
			text := msg.Snippet
			if len(out.Batches) < 10 && !st.skip && st.code != "login_refused" {
				full, err := m.GetMessage(ctx, job.account.ID.String(), msg.UID, job.box)
				if full != nil && strings.TrimSpace(full.Text) != "" {
					text = full.Text
				}
				if errors.Is(err, mailwire.ErrLoginRefused) {
					st.code = "login_refused"
				}
				code := ""
				if err != nil || full == nil || full.BodyDegraded {
					code = "body_unavailable"
				}
				note("body", job.account.ID, code)
			}
			at, _ := time.Parse(time.RFC3339, msg.Date)
			addr, name := strings.ToLower(msg.From.Email), msg.From.Name
			if name == "" {
				name = addr
			}
			out.Batches = append(out.Batches, wire.ConnectorChatBatch{
				Chat: &wire.ConnectorArchiveChat{ID: job.account.ID.String() + "-" + addr, Name: name + " · 邮件", Kind: "mail"},
				Messages: []wire.ConnectorArchiveMessage{{
					ID:            item.Receipt,
					SenderID:      addr,
					SenderName:    name,
					At:            at,
					Type:          "TEXT",
					SenderHandles: []wire.KBHandle{{Kind: "email", Value: addr}},
					Mine:          strings.EqualFold(addr, job.account.Email),
					Text:          "【" + msg.Subject + "】" + textfmt.Clip(strings.TrimSpace(text), 4000),
				}},
			})
		}
	}
	for _, st := range states {
		code := preferCode(preferCode(st.code, st.summaries), st.gaps)
		complete := st.discovered && code == "" && !st.more
		if st.summaries != "" || complete {
			note("summaries", st.account.ID, st.summaries)
		}
		if st.gaps != "" || complete {
			note("gap", st.account.ID, st.gaps)
		}
		if code != "" || complete {
			note("account", st.account.ID, code)
		}
		out.Failure = preferCode(out.Failure, code)
	}
	out.Next = archive.Cursor(out.Failure == "")
	return out, ctx.Err()
}
