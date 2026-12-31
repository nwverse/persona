package secrets

import (
	"bytes"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
)

// The secret.stage {fill} half of the hand-offs: the browser and the Cua driver fill paths both have their values staged
// here, and only the matching program's call takes them. The fill automation lives in the computer-use module
// (internal/modules/computer-use/nodebrowser, nodecua), which reads a ticket through the narrow computerport fill-taker
// seam (TakeFill) rather than importing the node.

// stageFill keeps a browser call's values sealed to stage key p.KeyID, for a ticket only TakeFill takes. They are
// hidden in that call's browser results and its conversation's later ones (the module's fill memory), not in
// everything the process sends: a short value (a one-time code, a user name) would garble ordinary output.
func (s *Stage) stageFill(p proto.SecretStageParams, now time.Time) (any, error) {
	s.mu.Lock()
	k, ok := s.keys[p.KeyID]
	delete(s.keys, p.KeyID) // one use, opened or not
	s.mu.Unlock()
	if !ok || now.After(k.expires) {
		return nil, errors.New("secret.stage: the key is unknown, used or expired: ask for a new one")
	}
	values, err := proto.OpenSecretFill(k.priv, p.KeyID, p.Sealed)
	clear(p.Sealed)
	if err != nil {
		return nil, errors.New("secret.stage: " + err.Error())
	}
	if err := checkFillValues(values); err != nil {
		clearValues(values)
		return nil, err
	}
	ticket, err := randomHex(32)
	if err != nil {
		clearValues(values)
		return nil, err
	}
	expires := now.Add(proto.SecretStageKeep)
	s.mu.Lock()
	s.dropExpired(now)
	if len(s.staged) >= stageMost {
		s.mu.Unlock()
		clearValues(values)
		return nil, errors.New("secret.stage: too many hand-offs at once")
	}
	s.staged[ticket] = stagedSecrets{fill: true, values: values, expires: expires}
	s.mu.Unlock()
	time.AfterFunc(proto.SecretStageKeep, func() { s.take(ticket, false) }) // not used in time: gone
	return proto.SecretStageResult{Ticket: ticket, ExpiresAt: expires.UTC()}, nil
}

// TakeFill removes a browser call's values staged under ticket and returns them (the caller zeroes them); nil when it
// is unknown, used, expired or an Agent start's (which stays for its start).
func (s *Stage) TakeFill(ticket string) [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.staged[ticket]
	if !ok || !st.fill {
		return nil
	}
	delete(s.staged, ticket)
	if time.Now().After(st.expires) {
		clearValues(st.values)
		return nil
	}
	return st.values
}

func checkFillValues(values [][]byte) error {
	if len(values) == 0 || len(values) > proto.SecretFillMost {
		return fmt.Errorf("secret.stage: 1 to %d values", proto.SecretFillMost)
	}
	for i, v := range values {
		if len(v) == 0 || len(v) > proto.SecretFillValueMost || bytes.IndexByte(v, 0) >= 0 || !utf8.Valid(v) {
			return fmt.Errorf("secret.stage: value %d: text of 1 byte to 16 KB without NUL", i+1)
		}
	}
	return nil
}

func clearValues(values [][]byte) {
	for _, v := range values {
		clear(v)
	}
}
