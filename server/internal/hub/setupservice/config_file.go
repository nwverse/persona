package setupservice

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// ErrNoHubJSON means the command has no hub.json to read.
var ErrNoHubJSON = errors.New("set this machine up as the hub first: persona-hub setup (or personad hub setup)")

// ErrNoHubToken means hub.json exists but a hub has not started with it yet.
var ErrNoHubToken = errors.New("the hub has not started with this hub.json yet: start it, or set this machine up as " +
	"the hub with persona-hub setup (or personad hub setup)")

var errHubJSONKept = errors.New("hub.json kept as it is")

// RunningConfigDir is the state directory of a hub on this machine. Commands that only talk to it must not create
// it: a directory one of them made would make a later setup take this machine for a hub that has already run.
func RunningConfigDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return identity.DataDir(home), nil
}

// ReadConfigFile reads <dir>/hub.json into cfg. The caller supplies defaults and has already cleared any freshly
// generated token, so a file without one never inherits it. A missing file is ErrNoHubJSON and a file without the
// token key is ErrNoHubToken; LoadConfig turns both into a first-run initialization. A present but empty token is a
// different error and is not filled in automatically.
//
// A file copied in by hand keeps cp's 0644, so every read tightens it to 0600: it holds the master token and the
// database password. On Windows POSIX permission bits do not apply.
func ReadConfigFile[T any](dir string, cfg *T) error {
	path := filepath.Join(dir, "hub.json")
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return fmt.Errorf("no %s: %w", path, ErrNoHubJSON)
	}
	if err != nil {
		return err
	}
	if fi, err := os.Stat(path); err == nil && fi.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(path, 0o600); err != nil {
			return fmt.Errorf("%s is readable by others and cannot be made private: %w", path, err)
		}
	}
	if err := json.Unmarshal(b, cfg); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	raw, err := httpauth.ParseJSONObject(b)
	if err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	if _, ok := raw.Get("token"); !ok {
		return fmt.Errorf("%s has no token: %w", path, ErrNoHubToken)
	}
	// The effective token is checked after the caller's typed decode and environment overrides: Go matches JSON
	// field names case-insensitively, so a later "Token" can empty the value an earlier "token" supplied.
	return nil
}

// InitConfigFile gives <dir>/hub.json what the hub's first run needs through the same editor as every other change:
// under the directory lock, a temporary file renamed over the old one, mode 0600. No file yet gets defaults; one
// without a token (db.sh's, holding the only copy of the database password) gets a token and keeps everything else.
// A token another process wrote in the meantime is kept.
func InitConfigFile[T any](dir string, defaults *T) error {
	err := httpauth.EditHubJSON(dir, func(o *httpauth.JSONObject) error {
		if _, ok := o.Get("token"); ok {
			return errHubJSONKept
		}
		if _, err := os.Stat(filepath.Join(dir, "hub.json")); err == nil {
			return o.Set("token", randomHex(24))
		} else if !os.IsNotExist(err) {
			return err
		}
		out, err := managerconf.MarshalNoEscape(defaults)
		if err != nil {
			return err
		}
		values, err := httpauth.ParseJSONObject(out)
		if err != nil {
			return err
		}
		return FillMissing(o, values)
	})
	if errors.Is(err, errHubJSONKept) {
		return nil
	}
	return err
}

// FillMissing adds what src has and dst does not, into nested objects too; nothing dst has is changed.
func FillMissing(dst, src *httpauth.JSONObject) error {
	for _, key := range src.Keys() {
		want, _ := src.Get(key)
		have, ok := dst.Get(key)
		if !ok {
			dst.SetRaw(key, want)
			continue
		}
		if !jsonObject(want) || !jsonObject(have) {
			continue
		}
		srcNested, srcErr := httpauth.ParseJSONObject(want)
		dstNested, dstErr := httpauth.ParseJSONObject(have)
		if srcErr != nil || dstErr != nil {
			continue
		}
		if err := FillMissing(dstNested, srcNested); err != nil {
			return err
		}
		dst.SetRaw(key, dstNested.Marshal())
	}
	return nil
}

func jsonObject(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '{'
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
