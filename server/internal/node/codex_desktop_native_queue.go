package node

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

func missingCodexDesktopBus(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}

// Queue capabilities are checked for the selected executable and profile, once per installed build.
var queueBuild struct {
	sync.Mutex
	byHome map[string]codexQueueProbe
}

type codexQueueProbe struct {
	info os.FileInfo
	help string
	err  error
}

var codexDesktopQueueCLI = func(home string) string {
	if home == "" {
		return ""
	}
	cli := codexAppCLIOnDisk()
	if cli == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := codexQueueHelp(ctx, cli, home); err != nil {
		return ""
	}
	return cli
}

func codexQueueHelp(ctx context.Context, cli, home string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	info, err := os.Stat(cli)
	if err != nil {
		return "", err
	}
	queueBuild.Lock()
	defer queueBuild.Unlock()
	key := cli + "\x00" + home
	if last := queueBuild.byHome[key]; last.info != nil && os.SameFile(last.info, info) && last.info.ModTime() == info.ModTime() && last.info.Size() == info.Size() {
		return last.help, last.err
	}
	if queueBuild.byHome == nil {
		queueBuild.byHome = map[string]codexQueueProbe{}
	}
	cmd, err := codexQueueCommand(ctx, cli, home, "queue", "--help")
	if err != nil {
		return "", err
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		failure := fmt.Errorf("codex queue --help failed: %w: %s", err, strings.TrimSpace(string(out)))
		var exited *exec.ExitError
		if errors.As(err, &exited) && exited.ExitCode() == 2 {
			queueBuild.byHome[key] = codexQueueProbe{info: info, err: failure}
		}
		return "", failure
	}
	help := string(out)
	if !codexQueueHasFlag(help, "--resume") && !(codexQueueHasFlag(help, "--thread") && codexQueueHasFlag(help, "--message")) {
		err = errors.New("this Codex CLI does not support queue delivery; update Codex or reopen the desktop app")
	}
	queueBuild.byHome[key] = codexQueueProbe{info: info, help: help, err: err}
	return help, err
}

func codexQueueHasFlag(help, flag string) bool {
	for _, field := range strings.Fields(help) {
		field = strings.Trim(field, "[],")
		if field == flag || strings.HasPrefix(field, flag+"=") {
			return true
		}
	}
	return false
}

func codexQueueCommand(ctx context.Context, cli, home string, args ...string) (*exec.Cmd, error) {
	base := withoutEnv(desktopSeedEnv(os.Environ()), []string{"CODEX_HOME"})
	program, env, err := codexStartProgram(cli, true, append(base, "CODEX_HOME="+home))
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir, cmd.Env = os.TempDir(), env
	if bin := codexAppNodeBin(cli); bin != "" {
		path := withDirsAfter(envValue(env, "PATH"), []string{bin})
		cmd.Env = append(withoutEnv(env, []string{"PATH"}), "PATH="+path)
	}
	killGroupOnCancel(cmd)
	prepareDesktopChild(cmd)
	return cmd, nil
}

func codexQueueApp(cli string) string {
	for dir := filepath.Dir(cli); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if strings.HasSuffix(dir, ".app") {
			return dir
		}
	}
	return ""
}

// Target the same bundle as the sender CLI even when a second app handles codex:// links.
var openCodexQueueThread = func(ctx context.Context, cli string, src codexSource) error {
	app := codexQueueApp(cli)
	if runtime.GOOS != "darwin" || app == "" {
		// A PATH CLI has no known bundle owner. Its queue targets CODEX_HOME directly.
		return nil
	}
	// A loaded thread already has an owner to drain the queue. Only open a window
	// when necessary, so a phone send to another loaded chat leaves the Mac's focus alone.
	lock := filepath.Join(src.home, "thread-writer-locks", src.thread+".lock")
	if _, err := os.Stat(lock); err == nil {
		probe, stop := context.WithTimeout(ctx, 2*time.Second)
		out, _ := exec.CommandContext(probe, "/usr/sbin/lsof", "-nP", "-t", "--", lock).Output()
		stop()
		for _, field := range strings.Fields(string(out)) {
			pid, _ := strconv.Atoi(field)
			for pid > 1 {
				path, err := processExecPath(pid)
				if err != nil {
					break
				}
				if path == filepath.Join(app, "Contents/MacOS/ChatGPT") || path == filepath.Join(app, "Contents/MacOS/Codex") {
					return nil
				}
				parent, err := parentPID(pid)
				if err != nil || parent == pid {
					break
				}
				pid = parent
			}
		}
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	defaultHome := filepath.Join(userHome, ".codex")
	if src.home != defaultHome && src.home != realPath(defaultHome) {
		// A bundle launch cannot select another profile in an already running app. Persist there without
		// opening the default profile's window; the actual owner will drain this home's queue.
		return nil
	}
	return exec.CommandContext(ctx, "/usr/bin/open", "-a", app, "codex://threads/"+src.thread).Run()
}

func (n *Node) enqueueCodexDesktop(ctx context.Context, cli string, src codexSource, input []map[string]any) error {
	ctx, cancel := context.WithTimeout(ctx, codexDesktopTimeout)
	defer cancel()
	if src.home == "" || !filepath.IsAbs(src.home) {
		return refusal("codex_read_only", "The Codex thread's home is unavailable; reopen the thread before sending", nil)
	}
	if !rolloutUUID(src.thread) {
		return refusal("codex_read_only", "Invalid Codex desktop thread ID", nil)
	}
	id, _ := ctx.Value(sendTraceKey{}).(string)
	if id == "" {
		id = newUUID()
		ctx = context.WithValue(ctx, sendTraceKey{}, id)
	}
	s, err := startCodexStdio(ctx, cli, src.home, os.TempDir())
	if err != nil {
		return n.fallbackCodexDesktopQueue(ctx, cli, src, input, err)
	}
	defer s.close()

	// list verifies queue support before opening a window. A retry during a restart may
	// refer to a submission that Codex already persisted but has not yet consumed.
	pending, err := codexSubmissionPending(ctx, s, src.thread, id)
	if err != nil {
		// Listing is read-only: no message was submitted even if its response was lost.
		s.close()
		return n.fallbackCodexDesktopQueue(ctx, cli, src, input, err)
	}
	if err := openCodexQueueThread(ctx, cli, src); err != nil && !pending {
		return refusal("codex_read_only", fmt.Sprintf("Could not open the conversation in the Codex app: %v", err), nil)
	}
	if pending {
		markSendQueued(ctx)
		return nil
	}
	params := map[string]any{"threadId": src.thread, "clientUserMessageId": id, "input": input}
	var ack struct {
		QueuedSubmission struct {
			ID                  string `json:"id"`
			ClientUserMessageID string `json:"clientUserMessageId"`
		} `json:"queuedSubmission"`
	}
	if err := s.call(ctx, "thread/queue/add", params, &ack); err != nil {
		var rejected *codexAppServerError
		if errors.As(err, &rejected) {
			if rejected.Code == -32601 { // Method missing is a confirmed non-delivery, safe to fall back.
				s.close()
				return n.fallbackCodexDesktopQueue(ctx, cli, src, input, err)
			}
			return refusal("codex_read_only", err.Error(), nil)
		}
		return uncertain(err)
	}
	if ack.QueuedSubmission.ID == "" || ack.QueuedSubmission.ClientUserMessageID != id {
		return uncertain(errors.New("Codex returned no matching message receipt"))
	}
	markSendQueued(ctx)
	n.notifyCodex()
	return nil
}

func (n *Node) fallbackCodexDesktopQueue(ctx context.Context, cli string, src codexSource, input []map[string]any, nativeErr error) error {
	err := n.enqueueCodexDesktopCLI(ctx, cli, src, input)
	if err == nil {
		return nil
	}
	message := fmt.Sprintf("Native Codex queue failed: %v; CLI queue fallback failed: %v", nativeErr, err)
	if maybeDelivered(err) {
		return uncertain(errors.New(message))
	}
	return refusal("codex_read_only", message, nil)
}

func (n *Node) enqueueCodexDesktopCLI(ctx context.Context, cli string, src codexSource, input []map[string]any) error {
	help, err := codexQueueHelp(ctx, cli, src.home)
	if err != nil {
		return refusal("codex_read_only", err.Error(), nil)
	}
	args := []string{"queue"}
	if codexQueueHasFlag(help, "--thread") {
		args = append(args, "--thread", src.thread)
		if codexQueueHasFlag(help, "--resume") {
			args = append(args, "--resume") // In this form resume is a switch, not the thread ID option.
		}
	} else {
		args = append(args, "--resume", src.thread)
	}
	var texts []string
	for _, item := range input {
		switch item["type"] {
		case "text":
			text, ok := item["text"].(string)
			if !ok {
				return refusal("codex_read_only", "Invalid Codex queue text input", nil)
			}
			texts = append(texts, text)
		case "localImage":
			path, ok := item["path"].(string)
			if !ok || !codexQueueHasFlag(help, "--image") {
				return refusal("codex_read_only", "This Codex queue CLI cannot deliver these attachments; update Codex", nil)
			}
			args = append(args, "--image", path)
		default:
			return refusal("codex_read_only", "This Codex queue CLI cannot deliver this input type", nil)
		}
	}
	if id, _ := ctx.Value(sendTraceKey{}).(string); id != "" && codexQueueHasFlag(help, "--client-user-message-id") {
		args = append(args, "--client-user-message-id", id)
	}
	text := strings.Join(texts, "\n\n")
	if codexQueueHasFlag(help, "--message") {
		args = append(args, "--message="+text)
	} else {
		args = append(args, "--", text)
	}
	cmd, err := codexQueueCommand(ctx, cli, src.home, args...)
	if err != nil {
		return refusal("codex_read_only", err.Error(), nil)
	}
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		return refusal("codex_read_only", fmt.Sprintf("Could not start codex queue: %v", err), nil)
	}
	err = cmd.Wait()
	diagnostic := strings.TrimSpace(output.String())
	lower := strings.ToLower(diagnostic)
	parserFailure := strings.HasPrefix(lower, "usage:") || strings.HasPrefix(lower, "error: unexpected argument") || strings.HasPrefix(lower, "error: unrecognized subcommand")
	if parserFailure || strings.HasPrefix(lower, "error:") {
		var rejected *exec.ExitError
		if parserFailure && errors.As(err, &rejected) && rejected.ExitCode() == 2 {
			return refusal("codex_read_only", "Codex queue rejected the command: "+diagnostic, nil)
		}
		return uncertain(fmt.Errorf("Codex queue returned an error or help without a delivery receipt: %s", diagnostic))
	}
	if err != nil {
		// Any failure after startup can follow persistence. Exit code alone is not a receipt.
		return uncertain(fmt.Errorf("codex queue delivery failed: %w: %s", err, diagnostic))
	}
	markSendQueued(ctx)
	n.notifyCodex()
	return nil
}

func codexSubmissionPending(ctx context.Context, s *codexStdio, thread, id string) (bool, error) {
	params := map[string]any{"threadId": thread}
	for {
		var page struct {
			Data []struct {
				ClientID string `json:"clientUserMessageId"`
			} `json:"data"`
			Next string `json:"nextCursor"`
		}
		if err := s.call(ctx, "thread/queue/list", params, &page); err != nil {
			return false, err
		}
		for _, message := range page.Data {
			if message.ClientID == id {
				return true, nil
			}
		}
		if page.Next == "" {
			return false, nil
		}
		params["cursor"] = page.Next
	}
}
