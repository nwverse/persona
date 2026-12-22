package sourceproxy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"strings"

	"github.com/nwverse/persona/server/internal/modelhttp"
)

// ModelSourceEnv is the environment variable carrying JSON-encoded modelhttp.Source across child hops.
const ModelSourceEnv = "PERSONA_MODEL_SOURCE"

// ParseSourceEnv decodes a PERSONA_MODEL_SOURCE JSON value from env.
func ParseSourceEnv(env []string, envName string) (modelhttp.Source, bool) {
	if envName == "" {
		envName = ModelSourceEnv
	}
	raw := strings.TrimSpace(lastEnvValue(env, envName))
	if raw == "" {
		return modelhttp.Source{}, false
	}
	var src modelhttp.Source
	if err := json.Unmarshal([]byte(raw), &src); err != nil || src.Role == "" {
		return modelhttp.Source{}, false
	}
	return src.Safe(), true
}

// RunLaunchChild parses ModelSourceEnv from env and, when the upstream is allowlisted,
// runs exe via an in-process loopback attribution proxy until exe exits (calling os.Exit
// on non-zero child exit codes, matching osproc.Exec).
func RunLaunchChild(exe string, argv, env []string) (bool, error) {
	src, ok := ParseSourceEnv(env, ModelSourceEnv)
	if !ok {
		return false, nil
	}
	code, handled, err := RunChild(context.Background(), exe, argv, env, src)
	if !handled || err != nil {
		return handled, err
	}
	if code != 0 {
		os.Exit(code)
	}
	return true, nil
}

// RunChild starts an in-process loopback attribution proxy and runs exe as a
// direct child with stdio inherited and OS signals forwarded, closing the proxy
// as soon as the child exits. When upstream is not permitted by
// modelhttp.SourceAllowed or source has no role, it does nothing and returns
// handled == false so the caller can exec directly.
func RunChild(ctx context.Context, exe string, argv, env []string, source modelhttp.Source) (exitCode int, handled bool, err error) {
	if source.Role == "" {
		return 0, false, nil
	}
	upstream := strings.TrimSpace(lastEnvValue(env, "GOOGLE_GEMINI_BASE_URL"))
	if upstream == "" || !modelhttp.SourceAllowed(upstream) {
		return 0, false, nil
	}
	p, err := New()
	if err != nil {
		return 0, true, err
	}
	defer func() { _ = p.Close() }()

	proxiedEnv, _, applied := ApplyEnv(p, env, source)
	if !applied {
		return 0, false, nil
	}

	var cmd *exec.Cmd
	if len(argv) > 1 {
		cmd = exec.Command(exe, argv[1:]...)
	} else {
		cmd = exec.Command(exe)
	}
	if len(argv) > 0 {
		cmd.Args = argv
	}
	cmd.Env = proxiedEnv
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Start(); err != nil {
		return 0, true, err
	}

	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, forwardedSignals()...)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case sig := <-sigCh:
				if cmd.Process != nil {
					_ = cmd.Process.Signal(sig)
				}
			case <-ctx.Done():
				if cmd.Process != nil {
					_ = cmd.Process.Signal(os.Interrupt)
				}
				return
			case <-done:
				return
			}
		}
	}()

	waitErr := cmd.Wait()
	signal.Stop(sigCh)
	close(done)

	if waitErr == nil {
		return 0, true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		return exitErr.ExitCode(), true, nil
	}
	return 1, true, waitErr
}
