package kbcli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbdocadapt/markdown"
)

const markdownUsage = `usage: personad kb markdown (--project <slug>|--topic <slug>|--node-memory-dir <path>) [--archive <path>]
  Read one JSON request from stdin. Use managed-snapshot to obtain the current revision.
  Operations: managed-import, managed-read, managed-commit, managed-handoff, managed-disable, managed-rollback.
  The node memory directory must be the resolved memory directory on this computer.
  For a project or topic, the default archive is this account's Persona data directory.`

func runMarkdown(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("markdown", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, markdownUsage) }
	archive := flags.String("archive", filepath.Join(identity.HomeDir(), "data"), "local knowledge base")
	project := flags.String("project", "", "project slug")
	topic := flags.String("topic", "", "topic slug")
	nodeDir := flags.String("node-memory-dir", "", "resolved local node memory directory")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return exitOK
		}
		return exitUsage
	}
	targets := 0
	for _, target := range []string{*project, *topic, *nodeDir} {
		if target != "" {
			targets++
		}
	}
	if targets != 1 || flags.NArg() != 0 || (*nodeDir != "" && (!filepath.IsAbs(*nodeDir) || filepath.Base(filepath.Clean(*nodeDir)) != "memory")) {
		flags.Usage()
		return exitUsage
	}
	var request markdown.Request
	const requestLimit = 6*kbdoc.MaxMarkdownFileBytes + 4096 // JSON escapes can expand one byte to six.
	data, err := io.ReadAll(io.LimitReader(stdin, requestLimit+1))
	if err == nil && len(data) <= requestLimit {
		err = json.Unmarshal(data, &request)
	}
	if err != nil || len(data) > requestLimit || request.Op == "" {
		fmt.Fprintln(stderr, "personad kb markdown: expected a bounded JSON operation")
		return exitUsage
	}
	var result any
	switch {
	case *nodeDir != "":
		result, err = markdown.NewMarkdownAdapter(filepath.Clean(*nodeDir)).Run(ctx, request)
	case *project != "":
		result, err = kb.RunProjectMarkdownMemory(ctx, *archive, kb.KindProject, *project, request)
	default:
		result, err = kb.RunProjectMarkdownMemory(ctx, *archive, kb.KindTopic, *topic, request)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		if kbdoc.ErrorCodeOf(err) == kbdoc.CodeUnavailable {
			return exitUnavailable
		}
		return exitFailed
	}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		fmt.Fprintln(stderr, err)
		return exitFailed
	}
	return exitOK
}
