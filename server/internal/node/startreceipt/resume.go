package startreceipt

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Resume reserves a receipt for the existing session before running the
// ordinary resume dispatcher. The key cannot start a new session or inject
// input, and an unresolved reservation never runs the dispatcher again.
func (s *Store) Resume(ctx context.Context, dir string, raw json.RawMessage,
	launch func(json.RawMessage) (any, error),
) (out any, err error) {
	var p struct {
		Key          proto.ResumeIdempotencyKey `json:"resume_key"`
		Session      string                     `json:"resume_session_id"`
		Automatic    bool                       `json:"resume_automatic"`
		SessionID    string                     `json:"session_id"`
		NewSession   string                     `json:"new_session_id"`
		InPane       string                     `json:"in_pane"`
		StartKey     string                     `json:"idempotency_key"`
		OpID         string                     `json:"op_id"`
		Prompt       string                     `json:"prompt"`
		Text         string                     `json:"text"`
		Goal         string                     `json:"goal"`
		Instructions string                     `json:"task_instructions"`
		Attachments  string                     `json:"task_attachments"`
		ClientMsgID  string                     `json:"client_msg_id"`
		Images       []json.RawMessage          `json:"images"`
		Keys         []string                   `json:"keys"`
		PreKeys      []string                   `json:"pre_keys"`
	}
	if json.Unmarshal(raw, &p) != nil || p.Session == "" || !p.Automatic || p.SessionID != "" || p.NewSession != "" ||
		p.InPane != "" || p.StartKey != "" || p.OpID != "" ||
		p.Prompt != "" || p.Text != "" || p.Goal != "" || p.Instructions != "" || p.Attachments != "" ||
		p.ClientMsgID != "" || len(p.Images)+len(p.Keys)+len(p.PreKeys) != 0 {
		return nil, &rpc.Error{Code: "invalid_params", Message: "A keyed resume requires an existing session without input."}
	}
	r, finish, err := s.beginFor(ctx, dir, proto.StartIdempotencyKey(p.Key), p.Session)
	if err != nil {
		return nil, err
	}
	if r != nil {
		if r.Error != nil {
			return nil, r.Error
		}
		return r.Result, nil
	}
	defer func() {
		if finish(out, &err) != nil {
			out, err = nil, UnknownOutcome()
		}
	}()
	return launch(raw)
}

// Finish reports an unknown outcome when the node cannot persist its reply.
func Finish(finish func(any, *error) error, out *any, err *error, logf func(string, ...any)) {
	if saveErr := finish(*out, err); saveErr != nil {
		logf("could not finalize Agent start receipt: %v", saveErr)
		*out, *err = nil, UnknownOutcome()
	}
}
