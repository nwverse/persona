package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const agyProfileToken = "antigravity-oauth-token"

type agyProfileStatus struct {
	agyProfile
	SignedIn bool   `json:"signed_in"`
	Identity string `json:"identity,omitempty"`
}

func writeAgyProfileStatus(home, id string, asJSON bool, out io.Writer, profiles []agyProfile) error {
	status := make([]agyProfileStatus, 0, len(profiles))
	for _, profile := range profiles {
		if id != "" && id != profile.ID {
			continue
		}
		identity, valid, err := readAgyProfileSignIn(home, profile.ID)
		if err != nil {
			return err
		}
		status = append(status, agyProfileStatus{profile, valid, identity})
	}
	if id != "" && len(status) == 0 {
		return errors.New("agy-profile: unknown profile")
	}
	if asJSON {
		return json.NewEncoder(out).Encode(status)
	}
	for _, profile := range status {
		if _, err := fmt.Fprintf(out, "%s\t%s\tenabled=%t\tpriority=%d\tsigned_in=%t\t%s\n",
			agyProfilePrefix+profile.ID, profile.DisplayName, profile.Enabled, profile.Priority, profile.SignedIn, profile.Identity); err != nil {
			return err
		}
	}
	return nil
}

func readAgyProfileSignIn(home, id string) (string, bool, error) {
	root, err := openAgyProfileRegistry(home, false)
	if err != nil {
		return "", false, err
	}
	defer root.Close()
	virtual, err := openAgyVirtualHome(root, id, false)
	if err != nil {
		return "", false, err
	}
	defer virtual.Close()
	data, err := openAgyProfileData(virtual, false)
	if err != nil {
		return "", false, err
	}
	defer data.Close()
	tokenName := agyProfileToken
	if sessionInfo, sessionErr := data.Lstat(agyUnifiedSessionFile); sessionErr == nil {
		if !sessionInfo.Mode().IsRegular() {
			return "", false, errors.New("agy-profile: unable to read private sign-in")
		}
		tokenName = agyUnifiedTokenFile
	} else if !errors.Is(sessionErr, os.ErrNotExist) {
		return "", false, errors.New("agy-profile: unable to read private sign-in")
	}
	info, err := data.Lstat(tokenName)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return "", false, errors.New("agy-profile: unable to read private sign-in")
	}
	file, err := openNoBlockInRoot(data, tokenName)
	if err != nil {
		return "", false, errors.New("agy-profile: unable to read private sign-in")
	}
	defer file.Close()
	if opened, err := file.Stat(); err != nil || !os.SameFile(info, opened) {
		return "", false, errors.New("agy-profile: sign-in file changed during access")
	}
	const maxTokenSize = 1 << 20
	contents, err := io.ReadAll(io.LimitReader(file, maxTokenSize+1))
	if err != nil || len(contents) > maxTokenSize {
		return "", false, errors.New("agy-profile: unable to read private sign-in")
	}
	identity, valid := parseAgyToken(string(contents))
	return identity, valid, nil
}

func agyProfileBinding(identity string, signedIn bool) string {
	if !signedIn {
		return ""
	}
	if parts := strings.Split(identity, ":"); len(parts) == 3 && parts[0] == "account" && parts[1] != agySignInDigest("") {
		return "email:" + parts[1]
	}
	return identity
}

// LoginAgyProfile invokes the installed CLI's OAuth login in the profile HOME.
func LoginAgyProfile(ctx context.Context, home, id string, noBrowser bool, in io.Reader, out io.Writer) error {
	if !validAgyProfileID(id) {
		return errors.New("agy-profile: invalid profile ID")
	}
	root, err := openAgyProfileRegistry(home, false)
	if err != nil {
		return err
	}
	defer root.Close()
	lock, err := lockAgyProfiles(root, id+".login.lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	env, err := enabledAgyProfileEnv(home, id)
	if err != nil {
		return err
	}
	bin := findAgyExecutable()
	if bin == "" {
		return errors.New("agy-profile: Antigravity CLI executable not found")
	}
	args := []string{"login"}
	if noBrowser {
		args = append(args, "--no-browser")
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = env["HOME"]
	cmd.Env = agyProfileProcessEnv(cmd.Environ(), env)
	cmd.Stdin = in
	filter := &agyLoginOutput{out: out}
	cmd.Stdout, cmd.Stderr = filter, filter
	cmd.WaitDelay = 2 * time.Second
	err = cmd.Run()
	filter.flush()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return errors.New("agy-profile: Antigravity CLI login failed")
	}
	if _, valid, err := readAgyProfileSignIn(home, id); err != nil {
		return err
	} else if !valid {
		return errors.New("agy-profile: Antigravity CLI did not write a valid sign-in")
	}
	return nil
}

type agyLoginOutput struct {
	out     io.Writer
	line    []byte
	discard bool
	shown   bool
}

func (w *agyLoginOutput) Write(data []byte) (int, error) {
	size := len(data)
	for len(data) != 0 {
		line, rest, complete := bytes.Cut(data, []byte{'\n'})
		w.discard = w.discard || len(w.line)+len(line) > 16<<10
		if !w.discard {
			w.line = append(w.line, line...)
		}
		if complete {
			w.flush()
		}
		data = rest
	}
	return size, nil
}

var agyLoginURL = lazyre.New(`https://accounts\.google\.com/o/oauth2/(?:v2/)?auth\?[^\s<>"']+`)

func (w *agyLoginOutput) flush() {
	if !w.shown && !w.discard {
		for _, raw := range agyLoginURL.FindAll(w.line, -1) {
			if href := agyOAuthAuthorizationURL(string(raw)); href != "" {
				fmt.Fprintln(w.out, "Open this Google authorization URL. If Google provides a verification code, paste it here.")
				fmt.Fprintln(w.out, href)
				w.shown = true
				break
			}
		}
	}
	w.line = w.line[:0]
	w.discard = false
}

func agyOAuthAuthorizationURL(raw string) string {
	href, err := url.Parse(raw)
	if err != nil || href.Fragment != "" || href.User != nil || href.Host != "accounts.google.com" {
		return ""
	}
	values, err := url.ParseQuery(href.RawQuery)
	if err != nil || values.Get("response_type") != "code" ||
		!strings.HasSuffix(values.Get("client_id"), ".apps.googleusercontent.com") {
		return ""
	}
	for key, value := range values {
		if len(value) != 1 || strings.ContainsAny(value[0], "\r\n\x00") {
			return ""
		}
		switch key {
		case "client_id", "response_type", "redirect_uri", "scope", "state", "code_challenge",
			"code_challenge_method", "access_type", "prompt", "include_granted_scopes":
		default:
			return ""
		}
	}
	href.RawQuery = values.Encode()
	return href.String()
}

// Importing a sign-in an Antigravity CLI already wrote (docs/integrations/runtimes.md "Multiple Antigravity CLI accounts"):
// the file-storage token agy keeps at ~/.gemini/antigravity-cli/antigravity-oauth-token, or a copy of it another tool
// saved in the same format, becomes a profile's own sign-in without a browser. The profile keeps its own copy from
// then on and agy refreshes it there; the source file is only read. A macOS keychain sign-in has no such file and is
// never read: sign that account in with `agy-profile login` instead.

// ImportAgyProfileToken copies the token file at source into profile id's private sign-in. replace allows overwriting
// a sign-in the profile already has; a profile on agy's newer unified sign-in is never overwritten. It returns the
// imported sign-in's identity digest, never its contents.
func ImportAgyProfileToken(home, id, source string, replace bool) (string, error) {
	if !validAgyProfileID(id) {
		return "", errors.New("agy-profile: invalid profile ID")
	}
	contents, err := profile.ReadPrivateFile(source)
	if err != nil {
		return "", err
	}
	identity, valid := parseAgyToken(string(contents))
	if !valid || !strings.HasPrefix(strings.TrimSpace(string(contents)), "{") {
		return "", errors.New("agy-profile: the file is not an Antigravity sign-in token")
	}
	root, err := openAgyProfileRegistry(home, false)
	if errors.Is(err, os.ErrNotExist) {
		return "", profile.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	defer root.Close()
	lock, err := lockAgyProfiles(root, id+".login.lock")
	if err != nil {
		return "", err
	}
	defer lock.Close()
	profiles, err := readAgyProfiles(root)
	if err != nil {
		return "", err
	}
	registered := false
	for _, p := range profiles {
		registered = registered || p.ID == id
	}
	if !registered {
		return "", profile.ErrNotFound
	}
	if err := prepareAgyProfileHome(root, home, id, false); err != nil {
		return "", err
	}
	virtual, err := openAgyVirtualHome(root, id, false)
	if err != nil {
		return "", err
	}
	defer virtual.Close()
	data, err := openAgyProfileData(virtual, false)
	if err != nil {
		return "", err
	}
	defer data.Close()
	for _, name := range []string{agyUnifiedSessionFile, agyUnifiedTokenFile} {
		if _, err := data.Lstat(name); err == nil {
			return "", errors.New("agy-profile: this profile uses Antigravity's newer sign-in; sign it in with agy-profile login")
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	if info, err := data.Lstat(agyProfileToken); err == nil {
		if !info.Mode().IsRegular() {
			return "", errors.New("agy-profile: the profile's sign-in is not a regular file")
		}
		if !replace {
			return "", errors.New("agy-profile: the profile is already signed in; pass --replace to overwrite it")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := profile.ReplaceFile(data, agyProfileToken, contents); err != nil {
		return "", err
	}
	return identity, nil
}
