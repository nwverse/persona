package tuisubmit

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/secretkey"
	"github.com/nwverse/persona/server/internal/wireids"
)

type tuiInputStatus = devicewire.ModelInputState

const (
	tuiInputRead        = devicewire.ModelInputRead
	tuiInputUnconfirmed = devicewire.ModelInputUnconfirmed
	tuiInputCancelled   = devicewire.ModelInputCancelled
)

type tuiPendingInput struct {
	ID        string          `json:"id"`
	Token     string          `json:"token"`
	Line      json.RawMessage `json:"line,omitempty"`
	Sent      time.Time       `json:"sent"`
	Path      string          `json:"path,omitempty"`
	Offset    int64           `json:"offset,omitempty"`
	Anchor    [32]byte        `json:"anchor"`
	PanePID   int             `json:"pane_pid,omitempty"`
	Retried   bool            `json:"retried,omitempty"`
	Status    tuiInputStatus  `json:"status,omitempty"`
	ModelLine string          `json:"model_line,omitempty"`
}

// A bridge holds the session lock for its lifetime. Its child must also be
// gone before a replacement can conclude that the transcript stopped growing.
type InputJournal struct {
	mu     sync.Mutex
	path   string
	lock   *os.File
	inputs []tuiPendingInput
}

func OpenInputJournal(path string) (*InputJournal, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	lock, err := lockTUIInputs(path + ".lock")
	if err != nil {
		return nil, err
	}
	j := &InputJournal{path: path, lock: lock}
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &j.inputs)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = lock.Close()
		return nil, err
	}
	return j, nil
}

func writeTUIInputFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".input-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	return secretkey.SyncDir(dir)
}

func (j *InputJournal) save(inputs []tuiPendingInput) error {
	raw, err := json.Marshal(inputs)
	if err != nil {
		return err
	}
	if err := writeTUIInputFile(j.path, raw); err != nil {
		return err
	}
	j.inputs = inputs
	return nil
}

func (j *InputJournal) stopped(in tuiPendingInput) bool {
	raw, err := os.ReadFile(j.path + ".stop")
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	ns, err := strconv.ParseInt(string(raw), 10, 64)
	return err != nil || !in.Sent.After(time.Unix(0, ns))
}

// stage takes the replay budget durably before the first keystroke. If the
// process dies between this write and the paste, its successor leaves the
// outcome unconfirmed.
func (j *InputJournal) stage(in tuiPendingInput, path string, pid int) (bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.stopped(in) {
		return false, nil
	}
	in.Path, in.PanePID = path, pid
	in.Offset, in.Anchor = tuiTranscriptAnchor(path)
	next := append([]tuiPendingInput(nil), j.inputs...)
	for i, prior := range next {
		if prior.ID != in.ID {
			continue
		}
		if !in.Retried || prior.Retried || prior.Status != "" || prior.Token != in.Token {
			return false, nil
		}
		next[i] = in
		return true, j.save(next)
	}
	next = append(next, in)
	return true, j.save(next)
}

func (j *InputJournal) recover(gone func(int) bool) ([]tuiPendingInput, []tuiPendingInput, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	var retry, outcomes []tuiPendingInput
	next := append([]tuiPendingInput(nil), j.inputs...)
	changed := false
	for i, in := range next {
		if in.Status == "" {
			if j.stopped(in) {
				in.Status = tuiInputCancelled
			} else if in.PanePID > 1 && !gone(in.PanePID) {
				return nil, nil, errors.New("the earlier Claude Code process may still be reading its queue")
			} else {
				read, cancelled, queued := in.inspect()
				switch {
				case read != "":
					in.Status, in.ModelLine = tuiInputRead, read
				case cancelled:
					in.Status = tuiInputCancelled
				case queued && in.PanePID > 1 && !in.Retried:
					in.Retried = true
					retry = append(retry, in)
					continue
				default:
					in.Status = tuiInputUnconfirmed
				}
			}
			in.Line = nil
			next[i], changed = in, true
		}
		outcomes = append(outcomes, in)
	}
	if changed {
		return retry, outcomes, j.save(next)
	}
	return retry, outcomes, nil
}

func tuiTranscriptAnchor(path string) (int64, [32]byte) {
	f, err := os.Open(path)
	if err != nil {
		return -1, [32]byte{}
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return -1, [32]byte{}
	}
	digest, ok := tuiAnchorAt(f, st.Size())
	if !ok {
		return -1, [32]byte{}
	}
	return st.Size(), digest
}

func tuiAnchorAt(f *os.File, end int64) ([32]byte, bool) {
	buf := make([]byte, min(4096, end))
	_, err := f.ReadAt(buf, end-int64(len(buf)))
	return sha256.Sum256(buf), err == nil && (len(buf) == 0 || buf[len(buf)-1] == '\n')
}

func tuiDeliveryMarker(token string) string {
	return "<persona-context>\nPersona delivery reference: " + token + "\n</persona-context>"
}

type tuiDeliveryRow struct {
	Type, Operation, Reason, UUID string
	Sidechain                     bool `json:"isSidechain"`
	Meta                          bool `json:"isMeta"`
	Content                       string
	Message                       struct {
		Content json.RawMessage
	}
	Attachment struct {
		Type, CommandMode string
		Prompt            json.RawMessage
	}
}

func (r tuiDeliveryRow) modelLine(marker string) string {
	if r.Meta || r.Sidechain || r.UUID == "" {
		return ""
	}
	switch {
	case r.Type == "user" && tuiModelTextHasMarker(r.Message.Content, marker):
		return r.UUID
	case r.Type == "attachment" && r.Attachment.Type == "queued_command" &&
		r.Attachment.CommandMode == "prompt" && tuiModelTextHasMarker(r.Attachment.Prompt, marker):
		return r.UUID
	default:
		return ""
	}
}

func tuiModelTextHasMarker(raw json.RawMessage, marker string) bool {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return strings.Contains(text, marker)
	}
	var blocks []tuiBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return false
	}
	for _, block := range blocks {
		if block.Type == "text" && strings.Contains(block.Text, marker) {
			return true
		}
	}
	return false
}

// inspect requires a complete transcript tail from before the paste. Enqueue
// is evidence of waiting only until a queue mutation or a model input takes it.
func (in tuiPendingInput) inspect() (read string, cancelled, queued bool) {
	if in.Offset < 0 {
		return "", false, false
	}
	f, err := os.Open(in.Path)
	if err != nil {
		return "", false, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() < in.Offset || st.Size()-in.Offset > 64<<20 {
		return "", false, false
	}
	if digest, ok := tuiAnchorAt(f, in.Offset); !ok || digest != in.Anchor {
		return "", false, false
	}
	tail := bufio.NewReader(io.NewSectionReader(f, in.Offset, st.Size()-in.Offset))
	marker := "Persona delivery reference: " + in.Token
	ambiguous := false
	for {
		line, err := tail.ReadBytes('\n')
		if errors.Is(err, io.EOF) && len(line) == 0 {
			return "", cancelled, queued && !ambiguous
		}
		if err != nil {
			return "", false, false
		}
		if !bytes.Contains(line, []byte(marker)) && !bytes.Contains(line, []byte("queue-operation")) {
			continue
		}
		var row tuiDeliveryRow
		if json.Unmarshal(line, &row) != nil {
			return "", false, false
		}
		if id := row.modelLine(marker); id != "" {
			return id, false, false
		}
		if row.Type != "queue-operation" {
			if row.Type == "user" || row.Type == "attachment" {
				ambiguous = true
			}
			continue
		}
		switch row.Operation {
		case "enqueue":
			queued = queued || strings.Contains(row.Content, marker)
		case "remove":
			if strings.Contains(row.Content, marker) {
				cancelled, queued = row.Reason != "absorbed_mid_turn", false
				ambiguous = true
			} else if row.Content == "" && queued {
				ambiguous = true
			}
		default:
			// A dequeue can cover multiple messages and carries no IDs. Without
			// their user row it is ambiguous which ones reached the model.
			ambiguous = ambiguous || queued
		}
	}
}

func (j *InputJournal) observe(line []byte) []tuiPendingInput {
	if !bytes.Contains(line, []byte("Persona delivery reference:")) {
		return nil
	}
	var row tuiDeliveryRow
	if json.Unmarshal(line, &row) != nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	next := append([]tuiPendingInput(nil), j.inputs...)
	var outcomes []tuiPendingInput
	for i, in := range next {
		if in.Status == tuiInputRead || in.Status == tuiInputCancelled || j.stopped(in) {
			continue
		}
		if id := row.modelLine("Persona delivery reference: " + in.Token); id != "" {
			in.Status, in.ModelLine, in.Line = tuiInputRead, id, nil
			next[i] = in
			outcomes = append(outcomes, in)
		}
	}
	if len(outcomes) == 0 || j.save(next) != nil {
		return nil // recovery can still verify the durable transcript
	}
	return outcomes
}

func (j *InputJournal) Close() error { return j.lock.Close() }

// StageLine persists the input and then tells the bridge what identity to put
// in the prompt. Messages without an owner delivery ID pass through unchanged.
func (j *InputJournal) StageLine(line []byte, path string, pid int, retry bool) (string, bool, error) {
	var u struct {
		ID   string    `json:"client_msg_id"`
		UUID string    `json:"uuid"`
		Sent time.Time `json:"sent_at"`
	}
	if json.Unmarshal(line, &u) != nil || u.ID == "" || u.UUID == "" || u.Sent.IsZero() {
		return "", true, nil
	}
	in := tuiPendingInput{ID: u.ID, Token: u.UUID, Line: line, Sent: u.Sent, Retried: retry}
	send, err := j.stage(in, path, pid)
	return tuiDeliveryMarker(in.Token), send, err
}

// Recover checks the former pane's process and transcript before the bridge
// starts another Claude. The caller stages each returned line before typing.
func (j *InputJournal) Recover() ([][]byte, []devicewire.ModelInputReport, error) {
	retry, outcomes, err := j.recover(tuiPaneProcessGone)
	lines := make([][]byte, 0, len(retry))
	for _, in := range retry {
		lines = append(lines, in.Line)
	}
	return lines, inputReports(outcomes), err
}

func (j *InputJournal) Observe(line []byte) []devicewire.ModelInputReport {
	return inputReports(j.observe(line))
}

func ReadInputReports(path string) ([]devicewire.ModelInputReport, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var inputs []tuiPendingInput
	if json.Unmarshal(raw, &inputs) != nil {
		return nil, false
	}
	return inputReports(inputs), true
}

func inputReports(inputs []tuiPendingInput) []devicewire.ModelInputReport {
	var out []devicewire.ModelInputReport
	for _, in := range inputs {
		if in.Status != "" {
			out = append(out, devicewire.ModelInputReport{
				ClientMsgID: wireids.ClientMsgID(in.ID), ModelLine: in.ModelLine, State: in.Status,
			})
		}
	}
	return out
}

func StopInputs(path string) error {
	if path == "" {
		return nil
	}
	if _, err := os.Stat(path + ".lock"); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return writeTUIInputFile(path+".stop", []byte(strconv.FormatInt(time.Now().UnixNano(), 10)))
}
