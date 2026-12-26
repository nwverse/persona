package rulebooks

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
)

const localMainRulesFile = "main-rules.md"

// WithLocalMainRules sets the manager's configuration directory as the source of its optional working rules.
func (c *Component) WithLocalMainRules(configFile string) *Component {
	if filepath.IsAbs(configFile) {
		c.mainRulesDir = filepath.Dir(configFile)
	}
	return c
}

// localMainRules reads the dedicated owner file after MainSection has checked the session's scope.
func (c *Component) localMainRules() string {
	if text := c.localWorkingText(); text != "" {
		return prompts.RenderLocalMainRules(text)
	}
	return ""
}

// MainWorkingText exposes the same bounded working rules as the main snapshot,
// without template instructions. Never use this for leader or worker contexts.
func (c *Component) MainWorkingText(ctx context.Context, machine, session string, ownersOnly func(context.Context, string, string) bool) string {
	if ctx.Err() != nil || machine == "" || session == "" || session != c.host.MainConversation(ctx) || !ownersOnly(ctx, machine, session) {
		return ""
	}
	return c.localWorkingText()
}

func (c *Component) localWorkingText() string {
	if c.mainRulesDir == "" {
		return ""
	}
	root, err := os.OpenRoot(c.mainRulesDir)
	if err != nil {
		return ""
	}
	defer root.Close()
	info, err := root.Lstat(localMainRulesFile)
	if err != nil || !validMainRulesFile(info) {
		return ""
	}
	file, err := root.OpenFile(localMainRulesFile, mainRulesReadFlags, 0)
	if err != nil {
		return ""
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !validMainRulesFile(opened) || !os.SameFile(info, opened) {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(file, mainRulebooksMaxBytes+1))
	if err != nil || len(raw) > mainRulebooksMaxBytes || !utf8.Valid(raw) {
		return ""
	}
	markdown := strings.TrimSpace(string(raw))
	if markdown == "" || strings.ContainsRune(markdown, 0) || kb.PrivateProfileLine(markdown) || outboundtext.PrivacySignal(markdown) {
		return ""
	}
	section := prompts.RenderLocalMainRules(markdown)
	if len(section) > mainRulebooksMaxBytes {
		return ""
	}
	return markdown
}

func validMainRulesFile(info os.FileInfo) bool {
	return info.Mode().IsRegular() && info.Mode().Perm()&0o077 == 0 && info.Size() <= mainRulebooksMaxBytes
}
